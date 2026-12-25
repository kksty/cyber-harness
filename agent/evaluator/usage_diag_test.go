package evaluator

import (
	"context"
	"strings"
	"testing"

	"github.com/chainreactors/cyber/agent"
	provider "github.com/chainreactors/cyber/agent/provider"
	aop "github.com/chainreactors/cyber/aop"
)

// seqProvider answers from a queue so the executor call and the judgement call
// can report different usage, which is the whole point of these cases.
type seqProvider struct {
	responses []*provider.ChatCompletionResponse
	calls     int
}

func (p *seqProvider) Name() string { return "seq" }

func (p *seqProvider) ChatCompletion(_ context.Context, _ *provider.ChatCompletionRequest) (*provider.ChatCompletionResponse, error) {
	if p.calls >= len(p.responses) {
		p.calls++
		return p.responses[len(p.responses)-1], nil
	}
	response := p.responses[p.calls]
	p.calls++
	return response, nil
}

func verdictReply(usage *aop.TokenUsage, model string) *provider.ChatCompletionResponse {
	args := `{"pass":true,"continue":false,"reason":"met","feedback":"","inherit_context":true}`
	return &provider.ChatCompletionResponse{
		Model: model,
		Choices: []provider.Choice{{Message: &aop.Message{
			Role: "assistant",
			Content: []*aop.Content{{Value: &aop.Content_ToolCall{ToolCall: &aop.ToolCall{
				Id: "verdict-1", Name: "verdict", Kind: "function",
				Arguments: &aop.EncodedValue{Data: []byte(args), MediaType: aop.JSONMediaType},
			}}}},
		}}},
		Usage: usage,
	}
}

func executorReply(usage *aop.TokenUsage) *provider.ChatCompletionResponse {
	return &provider.ChatCompletionResponse{
		Choices: []provider.Choice{{Message: provider.TextMessage("assistant", "done")}},
		Usage:   usage,
	}
}

func runDiagTurn(t *testing.T, judge *provider.ChatCompletionResponse) *agent.Result {
	t.Helper()
	seq := &seqProvider{responses: []*provider.ChatCompletionResponse{
		executorReply(&aop.TokenUsage{InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100, Detail: map[string]uint64{"cache_read": 200, "reasoning": 50}}),
		judge,
	}}
	ag := agent.NewAgent(agent.Config{Loop: agent.StandardLoop{}, Provider: seq, Model: "test"})
	result, _, err := RunWithEval(context.Background(), ag,
		NewLoopConfig(seq, "test", nil, evaluatorTestPrompts{}, "finish the task", "finish the task", "1"))
	if err != nil {
		t.Fatalf("RunWithEval() error = %v", err)
	}
	if result == nil || result.TotalUsage == nil {
		t.Fatalf("run carried no usage: %+v", result)
	}
	if seq.calls != 2 {
		t.Fatalf("provider calls = %d, want one executor run and one judgement", seq.calls)
	}
	return result
}

// A judgement can come back without a usage field. The turn must then report
// the executor's tokens only, and say so: "the fix ran but had nothing to count"
// must not look like "the fix never ran". No model-name hash is smuggled into
// the numeric detail map; the routed model stays a diagnostic log field.
func TestRunWithEvalMarksMissingEvaluatorUsage(t *testing.T) {
	result := runDiagTurn(t, verdictReply(nil, "route/quiet"))
	usage := result.TotalUsage
	if usage.InputTokens != 1000 || usage.OutputTokens != 100 || usage.TotalTokens != 1100 {
		t.Fatalf("counters = %d/%d/%d, want only the executor's 1000/100/1100", usage.InputTokens, usage.OutputTokens, usage.TotalTokens)
	}
	if got := usage.Detail["usage_missing"]; got != 1 {
		t.Fatalf("usage_missing = %d, want 1", got)
	}
	if got := usage.Detail["context_window"]; got != 128000 {
		t.Fatalf("context_window = %d, want the resolved 128000 window", got)
	}
	if _, ok := usage.Detail["eval_model_hash"]; ok {
		t.Fatal("a model-name hash was written into usage.Detail")
	}
}

// When the judgement reports usage, it is counted exactly once and every detail
// counter is merged, including provider-specific keys and the scalar
// context_window the executor reported. Evaluator accounting must neither drop
// unknown counters nor sum the window twice.
func TestRunWithEvalRecordsEvaluatorUsageAndKeepsAllCounters(t *testing.T) {
	result := runDiagTurn(t, verdictReply(
		&aop.TokenUsage{InputTokens: 50, OutputTokens: 10, TotalTokens: 60, Detail: map[string]uint64{"cache_read": 15, "cache_write": 4, "custom_counter": 7}},
		"route/loud",
	))
	usage := result.TotalUsage
	if usage.InputTokens != 1050 || usage.OutputTokens != 110 || usage.TotalTokens != 1160 {
		t.Fatalf("counters = %d/%d/%d, want 1050/110/1160 (executor + evaluator once)", usage.InputTokens, usage.OutputTokens, usage.TotalTokens)
	}
	for key, want := range map[string]uint64{
		"cache_read":     215,
		"cache_write":    4,
		"reasoning":      50,
		"custom_counter": 7,
		"usage_missing":  0,
		"context_window": 128000,
	} {
		if got := usage.Detail[key]; got != want {
			t.Fatalf("detail[%q] = %d, want %d (all=%v)", key, got, want, usage.Detail)
		}
	}
	if _, ok := usage.Detail["context_tokens"]; ok {
		t.Fatalf("context_tokens leaked into the additive detail: %v", usage.Detail)
	}
	if _, ok := usage.Detail["eval_model_hash"]; ok {
		t.Fatal("a model-name hash was written into usage.Detail")
	}
}

// Every evaluator attempt that reached the provider consumed tokens. The retry
// usage is merged once into the run total: neither attempt is lost and the
// truncated attempt is not counted again at finish.
func TestRunWithEvalCountsEvaluatorRetryUsageExactlyOnce(t *testing.T) {
	fastVerdictRetries(t)
	executor := &fixedProvider{response: executorReply(&aop.TokenUsage{InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100, Detail: map[string]uint64{"cache_read": 200}})}
	judge := &sequenceProvider{responses: []*provider.ChatCompletionResponse{
		{
			Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte(`{"pass":`)), FinishReason: "length"}},
			Usage:   &aop.TokenUsage{OutputTokens: 2048, TotalTokens: 2048, Detail: map[string]uint64{"reasoning": 100}},
		},
		{
			Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte(`{"pass":true,"continue":false,"reason":"done","feedback":"","inherit_context":true}`)), FinishReason: "tool_calls"}},
			Usage:   &aop.TokenUsage{InputTokens: 50, OutputTokens: 10, TotalTokens: 60, Detail: map[string]uint64{"cache_read": 5}},
		},
	}}
	ag := agent.NewAgent(agent.Config{Loop: agent.StandardLoop{}, Provider: executor, Model: "test"})
	result, verdict, err := RunWithEval(context.Background(), ag,
		NewLoopConfig(judge, "test", nil, evaluatorTestPrompts{}, "finish the task", "finish the task", "1"))
	if err != nil {
		t.Fatalf("RunWithEval() error = %v", err)
	}
	if verdict == nil || !verdict.Pass || judge.calls != 2 {
		t.Fatalf("verdict=%+v calls=%d, want a pass after two evaluator attempts", verdict, judge.calls)
	}
	usage := result.TotalUsage
	if usage.InputTokens != 1050 || usage.OutputTokens != 2158 || usage.TotalTokens != 3208 {
		t.Fatalf("counters = %d/%d/%d, want 1050/2158/3208 (executor 1100 + failed 2048 + success 60, each once)", usage.InputTokens, usage.OutputTokens, usage.TotalTokens)
	}
	if usage.Detail["reasoning"] != 100 || usage.Detail["cache_read"] != 205 || usage.Detail["context_window"] != 128000 {
		t.Fatalf("details = %v, want reasoning=100 cache_read=205 context_window=128000", usage.Detail)
	}
	if _, ok := usage.Detail["context_tokens"]; ok {
		t.Fatalf("context_tokens leaked into the additive detail: %v", usage.Detail)
	}
}

// A judgement that never produces a usable verdict is still billed. The failed
// attempt's usage must land in the run total, and a missing usage stays missing
// (one usage_missing marker, no fabricated zero tokens).
func TestRunWithEvalFailedVerdictStillCountsUsage(t *testing.T) {
	for _, test := range []struct {
		name        string
		judgeUsage  *aop.TokenUsage
		wantTotal   uint64
		wantMissing uint64
	}{
		{
			name:       "usage_reported",
			judgeUsage: &aop.TokenUsage{InputTokens: 20, OutputTokens: 10, TotalTokens: 30},
			wantTotal:  1130,
		},
		{
			name:        "usage_missing_unknown",
			judgeUsage:  nil,
			wantTotal:   1100,
			wantMissing: 1,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			executor := &fixedProvider{response: executorReply(&aop.TokenUsage{InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100, Detail: map[string]uint64{"cache_read": 200}})}
			judge := &fixedProvider{response: &provider.ChatCompletionResponse{
				Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte(`{"pass":`)), FinishReason: "stop"}},
				Usage:   test.judgeUsage,
			}}
			ag := agent.NewAgent(agent.Config{Loop: agent.StandardLoop{}, Provider: executor, Model: "test"})
			cfg := NewLoopConfig(judge, "test", nil, evaluatorTestPrompts{}, "finish the task", "finish the task", "1")
			cfg.Evaluator = New(Config{Provider: judge, Model: "test", MaxRetries: 1, Prompts: evaluatorTestPrompts{}})
			result, verdict, err := RunWithEval(context.Background(), ag, cfg)
			if err == nil || verdict != nil {
				t.Fatalf("RunWithEval() verdict=%+v err=%v, want a failed judgement", verdict, err)
			}
			if result == nil || result.TotalUsage == nil {
				t.Fatalf("run carried no usage: %+v", result)
			}
			usage := result.TotalUsage
			if usage.TotalTokens != test.wantTotal {
				t.Fatalf("total tokens = %d, want %d (executor + failed evaluator attempt once)", usage.TotalTokens, test.wantTotal)
			}
			if got := usage.Detail["usage_missing"]; got != test.wantMissing {
				t.Fatalf("usage_missing = %d, want %d", got, test.wantMissing)
			}
			if got := usage.Detail["cache_read"]; got != 200 {
				t.Fatalf("cache_read = %d, want the executor's 200 preserved", got)
			}
			if got := usage.Detail["context_window"]; got != 128000 {
				t.Fatalf("context_window = %d, want 128000", got)
			}
			if _, ok := usage.Detail["eval_model_hash"]; ok {
				t.Fatal("a model-name hash was written into usage.Detail")
			}
		})
	}
}

// compactionUsageJudge answers verdicts for two rounds and a compaction summary
// in between. The first verdict asks for inherit_context=false so RunWithEval
// compacts before round two.
type compactionUsageJudge struct {
	verdicts int
	requests []*provider.ChatCompletionRequest
}

func (p *compactionUsageJudge) Name() string { return "compaction-usage-judge" }

func (p *compactionUsageJudge) ChatCompletion(_ context.Context, request *provider.ChatCompletionRequest) (*provider.ChatCompletionResponse, error) {
	p.requests = append(p.requests, request)
	if hasTool(request, "verdict") {
		p.verdicts++
		if p.verdicts == 1 {
			response := verdictWithInherit(false, true, "not yet", false)
			response.Usage = &aop.TokenUsage{InputTokens: 15, OutputTokens: 5, TotalTokens: 20, Detail: map[string]uint64{"cache_read": 3}}
			return response, nil
		}
		response := verdictWithInherit(true, false, "met", true)
		response.Usage = &aop.TokenUsage{InputTokens: 25, OutputTokens: 5, TotalTokens: 30, Detail: map[string]uint64{"cache_read": 4}}
		return response, nil
	}
	return &provider.ChatCompletionResponse{
		Choices: []provider.Choice{{Message: provider.TextMessage("assistant", "summary")}},
		Usage:   &aop.TokenUsage{InputTokens: 999, OutputTokens: 99, TotalTokens: 1098},
	}, nil
}

// Usage survives a compaction round: both executor turns and both verdicts are
// summed once, additive details are kept, and context_window stays the scalar
// resolved window instead of being added per round.
func TestRunWithEvalKeepsUsageAcrossCompactionRound(t *testing.T) {
	long := strings.Repeat("x", 25000)
	executor := &fixedProvider{response: executorReply(&aop.TokenUsage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110, Detail: map[string]uint64{"cache_read": 20}})}
	judge := &compactionUsageJudge{}
	ag := agent.NewAgent(agent.Config{
		Loop:           agent.StandardLoop{},
		Provider:       executor,
		Model:          "test",
		PromptResolver: evalCompactionPrompts{},
		Compaction:     agent.CompactionSettings{KeepRecentTokens: 20, ReserveTokens: 40},
	})
	ag.LoadMessages([]*aop.Message{
		provider.TextMessage("user", long),
		provider.TextMessage("assistant", long),
		provider.TextMessage("user", long),
		provider.TextMessage("assistant", long),
	})

	result, verdict, err := RunWithEval(context.Background(), ag,
		NewLoopConfig(judge, "test", nil, evalCompactionPrompts{}, "finish the task", "finish the task", "2"))
	if err != nil {
		t.Fatalf("RunWithEval() error = %v", err)
	}
	if verdict == nil || !verdict.Pass || judge.verdicts != 2 {
		t.Fatalf("verdict=%+v judgements=%d, want a pass after two evaluated rounds", verdict, judge.verdicts)
	}
	compactions := 0
	for _, request := range judge.requests {
		if !hasTool(request, "verdict") {
			compactions++
		}
	}
	if compactions == 0 {
		t.Fatal("the inherit_context=false verdict did not trigger a compaction round")
	}
	usage := result.TotalUsage
	// Executor: two rounds of 100/10/110; evaluator: 15/5/20 then 25/5/30.
	if usage.InputTokens != 240 || usage.OutputTokens != 30 || usage.TotalTokens != 270 {
		t.Fatalf("counters = %d/%d/%d, want 240/30/270", usage.InputTokens, usage.OutputTokens, usage.TotalTokens)
	}
	if usage.Detail["cache_read"] != 47 {
		t.Fatalf("cache_read = %d, want 47 (40 executor + 7 evaluator)", usage.Detail["cache_read"])
	}
	if usage.Detail["context_window"] != 128000 {
		t.Fatalf("context_window = %d, want the scalar 128000 window, not a sum", usage.Detail["context_window"])
	}
	if _, ok := usage.Detail["context_tokens"]; ok {
		t.Fatalf("context_tokens leaked into the additive detail: %v", usage.Detail)
	}
}
