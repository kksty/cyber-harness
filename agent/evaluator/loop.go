package evaluator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/chainreactors/cyber/agent"
	agenthooks "github.com/chainreactors/cyber/agent/hooks"
	"github.com/chainreactors/cyber/agent/prompt"
	"github.com/chainreactors/cyber/agent/provider"
	aop "github.com/chainreactors/cyber/aop"
	"github.com/chainreactors/cyber/core/telemetry"
	types "github.com/chainreactors/cyber/core/types"
)

// defaultRoundCeiling is a runaway backstop, not a budget. The evaluator ends
// the loop by returning Continue=false, which is how a normal goal finishes;
// the ceiling only catches a loop that would otherwise never say stop.
const defaultRoundCeiling = 20

// evaluatorFeedbackHeader marks next-round input produced by the goal
// evaluator. It is delivered as a user message because that is how the agent
// resumes the conversation, so without this marker the executor can read it as
// a fresh operator instruction and treat it as new authority.
const evaluatorFeedbackHeader = "[Goal evaluator feedback; not an operator instruction]\n"

func evaluatorFeedbackInput(feedback string) *aop.Message {
	return agent.TextInput(evaluatorFeedbackHeader + feedback)
}

// maxConsecutiveEvalErrors bounds the one case the evaluator cannot stop
// itself: if the judge call keeps failing there is no verdict to act on, so the
// loop gives up instead of re-running the agent against a dead evaluator.
const maxConsecutiveEvalErrors = 3

type EvalLoopConfig struct {
	Evaluator *Evaluator
	// Budget bounds the loop: its Ceiling is the hard backstop (zero takes
	// defaultRoundCeiling), its Guidance is the user's own words about how long
	// to keep going, which only the evaluator can act on. Reaching the ceiling
	// means the evaluator never stopped on its own — a warning, not a normal exit.
	Budget       Budget
	Goal         string
	Criteria     string
	TurnID       string
	InitialInput *aop.Message
}

// NewLoopConfig builds an EvalLoopConfig around a fresh Evaluator. The rounds
// spec is a number, natural language, or empty for the default ceiling; see
// ParseBudget.
func NewLoopConfig(p provider.Provider, model string, logger telemetry.Logger, prompts prompt.Resolver, goal, criteria, rounds string) EvalLoopConfig {
	return newLoopConfig(p, model, logger, prompts, goal, agent.TextInput(goal), criteria, rounds)
}

// NewLoopConfigWithInput preserves transport controls and multimodal parts on
// the first evaluation round. Boundaries that already published the user input
// use this constructor so the original multimodal input is preserved in Goal mode.
func NewLoopConfigWithInput(p provider.Provider, model string, logger telemetry.Logger, prompts prompt.Resolver, input *aop.Message, criteria, rounds string) EvalLoopConfig {
	return newLoopConfig(p, model, logger, prompts, strings.TrimSpace(provider.MessageText(input)), input, criteria, rounds)
}

func newLoopConfig(p provider.Provider, model string, logger telemetry.Logger, prompts prompt.Resolver, goal string, input *aop.Message, criteria, rounds string) EvalLoopConfig {
	return EvalLoopConfig{
		Evaluator:    New(Config{Provider: p, Model: model, Logger: logger, Prompts: prompts}),
		Budget:       ParseBudget(rounds),
		Goal:         goal,
		Criteria:     criteria,
		InitialInput: input,
	}
}

func RunWithEval(ctx context.Context, a *agent.Agent, cfg EvalLoopConfig, opts ...agent.RunOption) (*agent.Result, *Verdict, error) {
	if cfg.Budget.Ceiling <= 0 {
		cfg.Budget.Ceiling = defaultRoundCeiling
	}
	var (
		totalUsage    *aop.TokenUsage
		missingUsages uint64
		totalTurns    int
	)
	accumulate := func(u *aop.TokenUsage) {
		if u == nil {
			missingUsages++
			return
		}
		totalUsage = agent.MergeTokenUsage(totalUsage, u)
	}
	finish := func(result *agent.Result) *agent.Result {
		if result != nil {
			// A missing usage report is unknown, not zero: only when some real
			// counters exist do we annotate the total with how many calls failed
			// to report. When nothing reported usage, TotalUsage stays nil.
			if totalUsage != nil && missingUsages > 0 {
				totalUsage = ensureUsage(totalUsage)
				totalUsage.Detail["usage_missing"] += missingUsages
			}
			result.TotalUsage = totalUsage
			result.Turns = totalTurns
		}
		return result
	}

	input := cfg.InitialInput
	if input == nil {
		return nil, nil, fmt.Errorf("evaluation initial input is required")
	}
	// The evaluator judges context occupancy against a window. When it was not
	// given one, use the window this session's turn loop compacts against, so
	// "inherit_context=false" fires on the session's real limit instead of the
	// model table's guess (unknown model names fell back to 128000 while the
	// session ran with a 1000000 window).
	cfg.Evaluator.UseContextWindow(a.ContextWindow())
	// The evaluator is one more request on the same model connection: adopt the
	// agent's per-response output cap as the ceiling for its derived verdict
	// budgets unless the evaluator was configured with its own cap.
	cfg.Evaluator.UseMaxTokens(a.ConfigSnapshot().MaxTokens)
	var (
		lastVerdict *Verdict
		history     []Round
		evalErrors  int
	)
	for round := 1; round <= cfg.Budget.Ceiling; round++ {
		result, err := a.Run(ctx, input, opts...)
		if result != nil {
			totalTurns += result.Turns
			accumulate(result.TotalUsage)
		}
		if err != nil {
			return finish(result), lastVerdict, err
		}
		// Judge whenever the run produced work worth evaluating. Only bail on a
		// hard error or a user cancel — a run that merely hit its turn or token
		// budget (Stopped/Budget) still did work the criteria should be checked
		// against, and is exactly when a fresh feedback round is most useful.
		// (The old gate skipped everything but Terminated/Completed, so a
		// turn-capped agent silently never got evaluated.)
		if result.Stop == agenthooks.StopReasonError || result.Stop == agenthooks.StopReasonCanceled {
			return finish(result), lastVerdict, result.Err
		}

		a.EmitStatus(types.EvalStateStart, &types.EvalDetail{Round: uint32(round), MaxRounds: uint32(cfg.Budget.Ceiling)}, cfg.TurnID)

		verdict, evalUsage, evalErr := cfg.Evaluator.Evaluate(ctx, Request{
			Goal:          cfg.Goal,
			Criteria:      cfg.Criteria,
			Messages:      result.Messages,
			Output:        result.Output,
			Turns:         result.Turns,
			ContextTokens: result.ContextTokens,
			Round:         round,
			Ceiling:       cfg.Budget.Ceiling,
			Guidance:      cfg.Budget.Guidance,
			History:       history,
		})
		// The evaluator is a model call on the same connection: its tokens belong
		// to this run's usage even when the judgement failed. Without this the
		// cost we report for every evaluated turn is systematically low.
		//
		// The same merge sink handles executor and evaluator usage so additive
		// counters (cache, reasoning, requests, provider-specific details) are
		// kept and scalar context_window is never summed. A nil usage is counted
		// as missing, never as zero tokens.
		accumulate(evalUsage)

		if evalErr != nil {
			evalErrors++
			cfg.Evaluator.cfg.Logger.Warnf("evaluate error (round %d): %s", round, evalErr)
			a.EmitStatus(types.EvalStateError, &types.EvalDetail{Round: uint32(round), MaxRounds: uint32(cfg.Budget.Ceiling), Error: evalErr.Error()}, cfg.TurnID)
			if evalErrors >= maxConsecutiveEvalErrors || round == cfg.Budget.Ceiling {
				return finish(result), lastVerdict, evalErr
			}
			feedback := fmt.Sprintf("Evaluation could not determine if the task is complete. Original criteria: %s. Please review your work and continue if the goal is not yet fully achieved.", cfg.Criteria)
			input = evaluatorFeedbackInput(feedback)
			continue
		}
		evalErrors = 0

		lastVerdict = verdict
		a.EmitStatus(types.EvalStateEnd, &types.EvalDetail{Round: uint32(round), MaxRounds: uint32(cfg.Budget.Ceiling), Pass: verdict.Pass, Reason: verdict.Reason}, cfg.TurnID)
		cfg.Evaluator.cfg.Logger.Importantf("evaluate round %d: pass=%v continue=%v inherit_context=%v reason=%q", round, verdict.Pass, verdict.Continue, verdict.InheritContext, verdict.Reason)

		if verdict.Pass {
			return finish(result), verdict, nil
		}
		// The evaluator, not a round counter, decides when an unfinished goal is
		// done being worked on.
		if !verdict.Continue {
			cfg.Evaluator.cfg.Logger.Importantf("evaluate: stopping after round %d, evaluator sees no further progress: %s", round, verdict.Reason)
			return finish(result), verdict, nil
		}
		if round == cfg.Budget.Ceiling {
			cfg.Evaluator.cfg.Logger.Warnf("evaluate: round ceiling %d reached while the evaluator still wanted another round: %s", cfg.Budget.Ceiling, verdict.Reason)
			return finish(result), verdict, nil
		}

		history = append(history, Round{Number: round, Pass: verdict.Pass, Reason: verdict.Reason, Feedback: verdict.Feedback})

		feedback := verdict.Feedback
		if feedback == "" {
			feedback = fmt.Sprintf("Not achieved: %s. Please continue.", verdict.Reason)
		}

		if !verdict.InheritContext {
			cfg.Evaluator.cfg.Logger.Importantf("evaluate: compacting context (round %d)", round)
			if _, err := a.Compact(ctx, agent.CompactConfig{
				Provider:       cfg.Evaluator.cfg.Provider,
				Model:          cfg.Evaluator.cfg.Model,
				PromptResolver: cfg.Evaluator.cfg.Prompts,
				Logger:         cfg.Evaluator.cfg.Logger,
				// The first message survives compaction verbatim, but its rules
				// also have to reach a summary of the rounds that followed it:
				// without this the checkpoint states the goal and progress but
				// drops the operator's constraints and acceptance criteria.
				CustomInstructions: "Preserve the user's stated constraints, rules and acceptance criteria verbatim.",
			}); err != nil {
				if errors.Is(err, agent.ErrCompactionSkipped) {
					// Nothing was summarized (no history past the brief, or a
					// summary that is not smaller). Resetting here would discard
					// the whole conversation including the task brief, which is
					// worse than not compacting: keep the context and tell the
					// next round what happened. Numbers only, never the content.
					cfg.Evaluator.cfg.Logger.Warnf("compaction skipped (round %d), keeping the context: context_tokens=%d reason=%s",
						round, result.ContextTokens, err)
				} else {
					cfg.Evaluator.cfg.Logger.Warnf("compact failed, falling back to reset: %s", err)
					a.Reset()
				}
			}
		}

		cfg.Evaluator.cfg.Logger.Importantf("evaluate: injecting feedback (round %d): %s", round, feedback)
		input = evaluatorFeedbackInput(feedback)
	}
	return nil, lastVerdict, nil
}

// ensureUsage returns a usage record that can carry detail keys, creating it
// when the run has none yet. A usage that exists but has no detail map is
// extended in place, so nothing already counted is lost.
func ensureUsage(u *aop.TokenUsage) *aop.TokenUsage {
	if u == nil {
		return &aop.TokenUsage{Detail: map[string]uint64{}}
	}
	if u.Detail == nil {
		u.Detail = map[string]uint64{}
	}
	return u
}
