package evaluator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	agentpkg "github.com/chainreactors/cyber/agent"
	"github.com/chainreactors/cyber/agent/prompt"
	"github.com/chainreactors/cyber/agent/provider"
	aop "github.com/chainreactors/cyber/aop"
	"github.com/chainreactors/cyber/core/telemetry"
	"github.com/chainreactors/cyber/core/truncate"
)

const (
	defaultMaxRetries = 3
	maxResultPreview  = 200
	maxOutputPreview  = 3000
	maxTraceSize      = 16000
)

// verdictCompactRetryInstruction is appended to the user prompt for the one
// retry after a failed verdict attempt. It asks for the same judgement in the
// smallest shape the tool accepts; the schema and the judgement are unchanged.
const verdictCompactRetryInstruction = "\n\nIMPORTANT: a previous attempt to obtain this verdict did not complete (the answer was empty or cut off by the output limit before the verdict tool call finished). Submit the verdict tool call now and keep `reason` and `feedback` to one short sentence each; do not restate the trace."

// errVerdictTruncated marks an answer the endpoint cut at its output-token
// budget. It is not transient: retrying it unchanged pays for the same input
// again and truncates again, so Evaluate escalates the budget once and then
// reports the failure instead of spending every retry on it.
var errVerdictTruncated = errors.New("verdict answer truncated by the output limit")

type Config struct {
	Provider      provider.Provider
	Model         string
	MaxRetries    int
	ContextWindow int
	// MaxTokens is the per-response output cap of the model serving evaluator
	// requests. Zero adopts the owning agent's configured cap (or
	// agent.DefaultMaxTokens when the evaluator is used standalone).
	MaxTokens int
	Logger    telemetry.Logger
	Prompts   prompt.Resolver
}

// Verdict is the evaluator's answer for one round. Pass ends the loop as a
// success; when Pass is false, Continue is the evaluator's own call on whether
// another round is still worth running. There is no fixed round budget the
// verdict has to fit into — the loop keeps going while the evaluator asks for
// it, so Continue=false is the ordinary way an unfinished goal stops.
type Verdict struct {
	Pass           bool   `json:"pass"`
	Continue       bool   `json:"continue"`
	Reason         string `json:"reason"`
	Feedback       string `json:"feedback"`
	InheritContext bool   `json:"inherit_context"`
}

// Round records a verdict the evaluator already returned. The loop feeds the
// previous rounds back in so the evaluator can see whether its own feedback
// moved anything, which is what makes an open-ended loop safe to run.
type Round struct {
	Number   int
	Pass     bool
	Reason   string
	Feedback string
}

// Request is one evaluation: the goal, the trace of the round that just ran,
// and the rounds that came before it.
type Request struct {
	Goal          string
	Criteria      string
	Messages      []*aop.Message
	Output        string
	Turns         int
	ContextTokens int
	Round         int
	Ceiling       int
	Guidance      string
	History       []Round
}

type Evaluator struct {
	cfg Config
	// windowExplicit records that Config carried a context window of its own.
	// The default resolved from the model name is a guess; a session that knows
	// its configured window can replace that guess, and must not replace one the
	// caller picked deliberately.
	windowExplicit bool
	// maxTokensExplicit records that Config carried its own per-response output
	// cap; UseMaxTokens then leaves it alone.
	maxTokensExplicit bool
}

func New(cfg Config) *Evaluator {
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = defaultMaxRetries
	}
	windowExplicit := cfg.ContextWindow > 0
	if cfg.ContextWindow <= 0 {
		cfg.ContextWindow = agentpkg.ModelContextWindow(cfg.Model)
	}
	maxTokensExplicit := cfg.MaxTokens > 0
	if cfg.Logger == nil {
		cfg.Logger = telemetry.NopLogger()
	}
	return &Evaluator{cfg: cfg, windowExplicit: windowExplicit, maxTokensExplicit: maxTokensExplicit}
}

// UseContextWindow adopts window when the evaluator was not given one. The
// evaluator's own window wins: a caller that configured it made a deliberate
// choice, and an evaluator that only has the model-table guess should use the
// window the owning session actually runs with.
func (e *Evaluator) UseContextWindow(window int) {
	if e == nil || e.windowExplicit || window <= 0 {
		return
	}
	e.cfg.ContextWindow = window
}

// UseMaxTokens adopts the owning agent's per-response output cap when the
// evaluator was not given one. An explicit evaluator cap wins.
func (e *Evaluator) UseMaxTokens(tokens int) {
	if e == nil || e.maxTokensExplicit || tokens <= 0 {
		return
	}
	e.cfg.MaxTokens = tokens
}

// verdictBudgets derives the first and the one-time escalated output budgets
// from the model's configured per-response cap and the resolved context window
// instead of hard-coding an empirical pair. The first verdict request spends
// half of what the model may emit for one response; a truncation retry may spend
// the full cap. A response is not allowed to use more than a quarter of the
// context window, so a small window cannot ask for an answer larger than the
// prompt it must read.
func (e *Evaluator) verdictBudgets() (first, escalated int) {
	escalated = e.cfg.MaxTokens
	if escalated <= 0 {
		escalated = agentpkg.DefaultMaxTokens
	}
	if window := e.cfg.ContextWindow; window > 0 {
		if limit := window / 4; limit > 0 && escalated > limit {
			escalated = limit
		}
	}
	if escalated < 1 {
		escalated = 1
	}
	first = escalated / 2
	if first < 1 {
		first = 1
	}
	return first, escalated
}

// Evaluate judges one round and returns the tokens that judgement cost. The
// usage is returned rather than logged away: an evaluator call is a model call
// on the same connection, so leaving it out of the run's usage makes every
// reported cost systematically low. A nil usage stays nil — an unknown figure
// must read as unknown, not as a fabricated zero.
func (e *Evaluator) Evaluate(ctx context.Context, req Request) (*Verdict, *aop.TokenUsage, error) {
	// The occupancy figure is the input to the inherit_context rule, so record
	// the numbers the judgement used: a window that is too small makes the
	// evaluator discard a context that actually fits. Numbers only — the trace
	// may carry target data.
	occupancy := 0.0
	if e.cfg.ContextWindow > 0 {
		occupancy = float64(req.ContextTokens) / float64(e.cfg.ContextWindow) * 100
	}
	e.cfg.Logger.Importantf("evaluator context: round=%d context_tokens=%d context_window=%d usage_pct=%.0f%%",
		req.Round, req.ContextTokens, e.cfg.ContextWindow, occupancy)

	trace := buildTrace(req.Messages, req.Output, req.Turns, req.ContextTokens, e.cfg.ContextWindow)
	if e.cfg.Prompts == nil {
		return nil, nil, fmt.Errorf("evaluator prompt resolver is nil")
	}
	input := prompt.Context{Evaluation: prompt.EvaluationContext{
		Goal: req.Goal, Criteria: req.Criteria, Progress: buildProgress(req), Trace: trace,
	}}
	input.Target = prompt.EvaluatorSystem
	systemResult := e.cfg.Prompts.Build(ctx, input)
	input.Target = prompt.EvaluatorRequest
	requestResult := e.cfg.Prompts.Build(ctx, input)
	for _, diagnostic := range append(systemResult.Diagnostics, requestResult.Diagnostics...) {
		e.cfg.Logger.Warnf("prompt contribution=%q section=%q: %s", diagnostic.Contribution, diagnostic.Section, diagnostic.Message)
	}
	requestPrompt := requestResult.Prompt

	var lastErr error
	var usage *aop.TokenUsage
	firstBudget, escalatedBudget := e.verdictBudgets()
	maxTokens := firstBudget
	escalated := false
	retryPrompt := requestPrompt
	attempts := 0
	for attempt := 0; attempt < e.cfg.MaxRetries; attempt++ {
		attempts = attempt + 1
		v, attemptUsage, err := e.call(ctx, systemResult.Prompt, retryPrompt, maxTokens)
		// Every attempt that reached the provider consumed tokens, including the
		// failed ones: a retry is not free.
		usage = agentpkg.MergeTokenUsage(usage, attemptUsage)
		if err == nil {
			return v, usage, nil
		}
		lastErr = err
		e.cfg.Logger.Warnf("evaluate attempt %d failed: %s", attempts, err)
		if ctx.Err() != nil {
			return nil, usage, ctx.Err()
		}
		// Only an answer the endpoint itself marked as cut by its output limit
		// gets the one-time larger budget and the compact-answer instruction.
		// Every other failure keeps the typed retry budget below.
		if errors.Is(err, errVerdictTruncated) {
			if escalated {
				return nil, usage, fmt.Errorf("evaluate failed after %d attempts: %w", attempts, err)
			}
			if attempt >= e.cfg.MaxRetries-1 {
				break
			}
			escalated = true
			maxTokens = escalatedBudget
			retryPrompt = requestPrompt + verdictCompactRetryInstruction
			e.cfg.Logger.Warnf("evaluator verdict truncated at max_tokens=%d; retrying once with max_tokens=%d and a compact verdict instruction", firstBudget, maxTokens)
			if waitErr := waitVerdictRetry(ctx, attempt); waitErr != nil {
				return nil, usage, waitErr
			}
			continue
		}
		// Once the larger request was spent, any failure ends evaluation: the one
		// escalation is not a fresh retry budget.
		if escalated {
			return nil, usage, fmt.Errorf("evaluate failed after %d attempts: %w", attempts, err)
		}
		if !retryableVerdictError(err) || attempt >= e.cfg.MaxRetries-1 {
			break
		}
		if waitErr := waitVerdictRetry(ctx, attempt); waitErr != nil {
			return nil, usage, waitErr
		}
	}
	return nil, usage, fmt.Errorf("evaluate failed after %d attempts: %w", attempts, lastErr)
}

// verdictRetryDelay is the backoff before another verdict attempt. It is a
// package variable so tests can exercise the retry budget without wall-clock
// waits; production uses the increasing backoff.
var verdictRetryDelay = func(attempt int) time.Duration {
	return time.Duration(attempt+1) * time.Second
}

// waitVerdictRetry is the backoff before another verdict attempt.
func waitVerdictRetry(ctx context.Context, attempt int) error {
	timer := time.NewTimer(verdictRetryDelay(attempt))
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// retryableVerdictError applies the provider's typed error contract to an
// ordinary failed verdict attempt. HTTP status is authoritative for
// *provider.APIError, so a 4xx refusal is not retried because its message looks
// transient. An error object delivered inside an HTTP 200 response has
// StatusCode 0; it is classified by its structured type/code and never by
// message text: permanent vendor refusals fail fast, transport-class errors
// retry. Untyped failures (network, decode) keep the historical retry budget.
func retryableVerdictError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, provider.ErrCallTimeout) || errors.Is(err, provider.ErrStreamStalled) || errors.Is(err, provider.ErrStreamIncomplete) {
		return true
	}
	var apiErr *provider.APIError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode != 0 {
			return apiErr.IsRetryable()
		}
		return inStreamVerdictErrorRetryable(apiErr)
	}
	return true
}

// inStreamVerdictErrorRetryable classifies a status-less API error by its
// structured vendor error type/code. Unknown types are treated as transport
// failures (the response was already an HTTP 200 that only carried an error
// object), while known refusal categories stay permanent.
func inStreamVerdictErrorRetryable(apiErr *provider.APIError) bool {
	for _, field := range []string{apiErr.Type, apiErr.Code} {
		switch strings.ToLower(strings.TrimSpace(field)) {
		case "insufficient_quota", "quota_exceeded", "invalid_request_error", "invalid_request",
			"authentication_error", "permission_error", "not_found_error", "billing_error",
			"payment_required", "request_too_large", "content_policy_violation":
			return false
		}
	}
	return true
}

var verdictRequired = []string{"pass", "continue", "reason", "feedback", "inherit_context"}

// decodeVerdict rejects absent or null values before the struct decode; Go
// scalar fields alone cannot distinguish those from explicit zero values.
//
// The tool schema lists all five fields, but the evaluator prompt only requires
// continue/reason when the verdict is not a pass (and feedback only when it asks
// for another round). A complete pass verdict without continue/feedback is
// therefore valid: rejecting it cost three identical calls and could fail an
// otherwise finished run.
//
// Keys are matched case-insensitively like encoding/json does, and a duplicate
// after case folding is refused instead of silently taking the last value: a
// document with both "pass" and "Pass" cannot have one unambiguously decoded
// judgment.
func decodeVerdict(args []byte, v *Verdict) error {
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(args, &rawFields); err != nil {
		return err
	}
	fields := make(map[string]json.RawMessage, len(rawFields))
	for key, raw := range rawFields {
		folded := strings.ToLower(key)
		if _, duplicate := fields[folded]; duplicate {
			return fmt.Errorf("duplicate verdict field %q (case-insensitive)", folded)
		}
		fields[folded] = raw
	}
	required := func(name string) error {
		raw, ok := fields[name]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			return fmt.Errorf("missing or null verdict field %s", name)
		}
		return nil
	}
	if err := required("pass"); err != nil {
		return err
	}
	var pass bool
	if err := json.Unmarshal(fields["pass"], &pass); err != nil {
		return fmt.Errorf("verdict field pass: %w", err)
	}
	if err := required("inherit_context"); err != nil {
		return err
	}
	if !pass {
		for _, name := range []string{"continue", "reason"} {
			if err := required(name); err != nil {
				return err
			}
		}
		var again bool
		if err := json.Unmarshal(fields["continue"], &again); err != nil {
			return fmt.Errorf("verdict field continue: %w", err)
		}
		if again {
			if err := required("feedback"); err != nil {
				return err
			}
		}
	}
	return json.Unmarshal(args, v)
}

var verdictTool = func() *aop.ToolDefinition {
	schema, _ := aop.JSONValue(map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"pass":            map[string]interface{}{"type": "boolean", "description": "task fully achieved"},
			"continue":        map[string]interface{}{"type": "boolean", "description": "when pass=false, whether another round can still make progress"},
			"reason":          map[string]interface{}{"type": "string", "description": "one-sentence summary"},
			"feedback":        map[string]interface{}{"type": "string", "description": "next step if not pass; self-contained when inherit_context=false"},
			"inherit_context": map[string]interface{}{"type": "boolean", "description": "false to discard conversation history for next round"},
		},
		"required": verdictRequired,
	})
	return &aop.ToolDefinition{
		Type:        "function",
		Name:        "verdict",
		Description: "Submit evaluation verdict",
		InputSchema: schema,
	}
}()

func (e *Evaluator) call(ctx context.Context, systemPrompt, userPrompt string, maxTokens int) (*Verdict, *aop.TokenUsage, error) {
	temp := float64(0)
	resp, err := e.cfg.Provider.ChatCompletion(ctx, &provider.ChatCompletionRequest{
		Model: e.cfg.Model,
		Messages: []*aop.Message{
			provider.TextMessage("system", systemPrompt),
			provider.TextMessage("user", userPrompt),
		},
		Tools:       []*aop.ToolDefinition{verdictTool},
		MaxTokens:   maxTokens,
		Temperature: &temp,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("LLM call: %w", err)
	}
	if len(resp.Choices) == 0 {
		return nil, resp.Usage, fmt.Errorf("no choices returned")
	}
	finish := resp.Choices[0].FinishReason

	calls := provider.MessageToolCalls(resp.Choices[0].Message)
	for _, call := range calls {
		if call.Name == "verdict" {
			var v Verdict
			args := call.GetArguments().GetData()
			if err := decodeVerdict(args, &v); err != nil {
				e.warnUnusableResponse(resp, len(args), "unmarshal verdict: "+err.Error())
				if provider.OutputLimitFinishReason(finish) {
					return nil, resp.Usage, fmt.Errorf("%w: unmarshal verdict: %v (finish_reason=%s, tool_args_bytes=%d)", errVerdictTruncated, err, finish, len(args))
				}
				return nil, resp.Usage, fmt.Errorf("unmarshal verdict: %w", err)
			}
			return &v, resp.Usage, nil
		}
	}
	e.warnUnusableResponse(resp, toolArgumentBytes(calls), "model did not call verdict tool")
	if provider.OutputLimitFinishReason(finish) {
		return nil, resp.Usage, fmt.Errorf("%w: model did not call verdict tool (finish_reason=%s)", errVerdictTruncated, finish)
	}
	return nil, resp.Usage, fmt.Errorf("model did not call verdict tool")
}

// warnUnusableResponse records why a verdict could not be read without printing
// the response body: the trace may contain target data. The finish reason, the
// tool-argument byte count and the output token count are what separate a
// truncated answer (finish_reason=length) from prose or a malformed tool call.
// Recovery belongs to Evaluate (one budget escalation); this helper only records
// the shape and never prints the answer.
func (e *Evaluator) warnUnusableResponse(resp *provider.ChatCompletionResponse, argsBytes int, problem string) {
	model := resp.Model
	if model == "" {
		model = e.cfg.Model
	}
	finish := "unknown"
	if len(resp.Choices) > 0 && resp.Choices[0].FinishReason != "" {
		finish = resp.Choices[0].FinishReason
	}
	outputTokens := "unknown"
	if resp.Usage != nil {
		outputTokens = strconv.FormatUint(resp.Usage.OutputTokens, 10)
	}
	e.cfg.Logger.Warnf("evaluator response unusable (%s): finish_reason=%s tool_args_bytes=%d output_tokens=%s model=%s",
		problem, finish, argsBytes, outputTokens, model)
}

// toolArgumentBytes counts the argument payload of every tool call in the
// answer. For a missing verdict call this is the whole tool traffic (0 when the
// model answered in prose), which is still useful evidence.
func toolArgumentBytes(calls []*aop.ToolCall) int {
	total := 0
	for _, call := range calls {
		total += len(call.GetArguments().GetData())
	}
	return total
}

// buildProgress shows the evaluator what its earlier rounds asked for and what
// came back, so "no progress" is a judgement it can actually make.
func buildProgress(req Request) string {
	if req.Round <= 0 {
		return ""
	}
	var sb strings.Builder
	if req.Guidance != "" {
		fmt.Fprintf(&sb, "User guidance on how long to keep going: %s\n", truncate.Clip(req.Guidance, maxResultPreview))
	}
	if req.Ceiling > 0 {
		fmt.Fprintf(&sb, "Round %d (hard ceiling %d, reached only if you never stop the loop)\n", req.Round, req.Ceiling)
	} else {
		fmt.Fprintf(&sb, "Round %d\n", req.Round)
	}
	for _, past := range req.History {
		fmt.Fprintf(&sb, "  [round %d] pass=%v reason=%s\n", past.Number, past.Pass, truncate.Clip(past.Reason, maxResultPreview))
		if past.Feedback != "" {
			fmt.Fprintf(&sb, "    you asked for: %s\n", truncate.Clip(past.Feedback, maxResultPreview))
		}
	}
	return sb.String()
}

func buildTrace(messages []*aop.Message, output string, turns, contextTokens, contextWindow int) string {
	var sb strings.Builder
	usagePct := float64(contextTokens) / float64(contextWindow) * 100
	fmt.Fprintf(&sb, "Turns: %d | Messages: %d | Context tokens: %d/%d (%.0f%%)\n", turns, len(messages), contextTokens, contextWindow, usagePct)

	toolCallCount := 0
	for _, msg := range messages {
		toolCallCount += len(provider.MessageToolCalls(msg))
	}
	fmt.Fprintf(&sb, "Tool calls: %d\n", toolCallCount)

	sb.WriteString("\nTool call sequence:\n")
	seq := 0
	for _, msg := range messages {
		for _, call := range provider.MessageToolCalls(msg) {
			seq++
			fmt.Fprintf(&sb, "  [%d] %s\n", seq, call.Name)
		}
	}

	sb.WriteString("\nAssistant summaries:\n")
	for _, msg := range messages {
		if msg.Role == "assistant" {
			if text := provider.MessageText(msg); text != "" {
				fmt.Fprintf(&sb, "- %s\n", truncate.Clip(text, maxResultPreview))
			}
		}
	}

	if output = strings.TrimSpace(output); output != "" {
		fmt.Fprintf(&sb, "\nFinal output:\n%s\n", truncate.Clip(output, maxOutputPreview))
	}
	return truncate.Clip(sb.String(), maxTraceSize)
}
