package evaluator

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chainreactors/cyber/agent"
	"github.com/chainreactors/cyber/agent/provider"
	aop "github.com/chainreactors/cyber/aop"
	"github.com/chainreactors/cyber/core/telemetry"
)

// countingProvider answers every call with the same response, so a test can
// assert how many attempts a failure costs and which request each attempt sent.
type countingProvider struct {
	response *provider.ChatCompletionResponse
	calls    int
	requests []*provider.ChatCompletionRequest
}

// fastVerdictRetries removes the backoff wait for tests that exercise the retry
// budget and the one-time truncation escalation.
func fastVerdictRetries(t *testing.T) {
	t.Helper()
	previous := verdictRetryDelay
	verdictRetryDelay = func(int) time.Duration { return 0 }
	t.Cleanup(func() { verdictRetryDelay = previous })
}

// errorProvider always fails with the same typed error, so a test can count how
// many attempts a failure costs and which budget each attempt requested.
type errorProvider struct {
	err      error
	calls    int
	requests []*provider.ChatCompletionRequest
}

func (p *errorProvider) Name() string { return "error" }

func (p *errorProvider) ChatCompletion(_ context.Context, request *provider.ChatCompletionRequest) (*provider.ChatCompletionResponse, error) {
	p.calls++
	p.requests = append(p.requests, request)
	return nil, p.err
}

func (p *countingProvider) Name() string { return "counting" }

func (p *countingProvider) ChatCompletion(_ context.Context, request *provider.ChatCompletionRequest) (*provider.ChatCompletionResponse, error) {
	p.calls++
	p.requests = append(p.requests, request)
	return p.response, nil
}

// sequenceProvider answers with one scripted response per call, for the
// recovery path where the first verdict is truncated and the escalated retry
// succeeds.
type sequenceProvider struct {
	responses []*provider.ChatCompletionResponse
	requests  []*provider.ChatCompletionRequest
	calls     int
}

func (p *sequenceProvider) Name() string { return "sequence" }

func (p *sequenceProvider) ChatCompletion(_ context.Context, request *provider.ChatCompletionRequest) (*provider.ChatCompletionResponse, error) {
	p.calls++
	p.requests = append(p.requests, request)
	if p.calls > len(p.responses) {
		return p.responses[len(p.responses)-1], nil
	}
	return p.responses[p.calls-1], nil
}

// failingThenVerdictProvider returns the scripted error for the first call and
// the verdict for the second, so the recovery path for an endpoint that reports
// an empty reply as an API error (rather than as a truncated response) is
// pinned.
type failingThenVerdictProvider struct {
	fail     error
	response *provider.ChatCompletionResponse
	requests []*provider.ChatCompletionRequest
	calls    int
}

func (p *failingThenVerdictProvider) Name() string { return "failing-then-verdict" }

func (p *failingThenVerdictProvider) ChatCompletion(_ context.Context, request *provider.ChatCompletionRequest) (*provider.ChatCompletionResponse, error) {
	p.calls++
	p.requests = append(p.requests, request)
	if p.calls == 1 {
		return nil, p.fail
	}
	return p.response, nil
}

func toolCallMessage(name string, args []byte) *aop.Message {
	return &aop.Message{
		Role: "assistant",
		Content: []*aop.Content{{Value: &aop.Content_ToolCall{ToolCall: &aop.ToolCall{
			Id: name + "-1", Name: name, Kind: "function",
			Arguments: &aop.EncodedValue{Data: args, MediaType: aop.JSONMediaType},
		}}}},
	}
}

// Production saw runs end as "evaluate failed after 3 attempts: unmarshal
// verdict: unexpected end of JSON", with the executor's work already in the
// ledger and 1.5M-6.2M tokens spent per run. A 2048-token MaxTokens was cutting
// reasoning-heavy answers mid-arguments; retrying the identical request three
// times reproduced the truncation and paid for the whole context each time.
// The warning still names finish_reason, the argument bytes, the output tokens
// and the answering model without dumping the body (the trace can contain
// target data), and the truncation now costs one budget escalation, not three
// identical attempts.
func TestTruncatedVerdictWarningNamesTheResponseShape(t *testing.T) {
	fastVerdictRetries(t)
	var buf bytes.Buffer
	args := []byte(`{"pass":`) // truncated JSON: the historical error
	p := &countingProvider{response: &provider.ChatCompletionResponse{
		Model:   "routed-model",
		Choices: []provider.Choice{{Message: toolCallMessage("verdict", args), FinishReason: "length"}},
		Usage:   &aop.TokenUsage{OutputTokens: 2048},
	}}
	e := New(Config{
		Provider: p, Model: "asked-model", MaxRetries: 3,
		Logger:  telemetry.NewLogger(telemetry.LogConfig{Output: &buf}),
		Prompts: evaluatorTestPrompts{},
	})
	firstBudget, escalatedBudget := e.verdictBudgets()

	_, _, err := e.Evaluate(context.Background(), Request{Goal: "finish the task"})
	if err == nil || !strings.Contains(err.Error(), "evaluate failed after 2 attempts: verdict answer truncated by the output limit") ||
		!strings.Contains(err.Error(), "unmarshal verdict: unexpected end of JSON") {
		t.Fatalf("evaluation error = %v", err)
	}
	if p.calls != 2 {
		t.Fatalf("provider calls = %d, want 2 (one normal, one escalated)", p.calls)
	}
	if p.requests[0].MaxTokens != firstBudget || p.requests[1].MaxTokens != escalatedBudget {
		t.Fatalf("output budgets = %d, %d; want %d then %d", p.requests[0].MaxTokens, p.requests[1].MaxTokens, firstBudget, escalatedBudget)
	}
	if !strings.Contains(provider.MessageText(p.requests[1].Messages[len(p.requests[1].Messages)-1]), "keep `reason` and `feedback` to one short sentence") {
		t.Fatalf("escalated retry did not ask for a compact verdict: %+v", p.requests[1].Messages)
	}
	got := buf.String()
	for _, want := range []string{
		"finish_reason=length",
		"tool_args_bytes=8",
		"output_tokens=2048",
		"model=routed-model",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("warning lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, `{"pass":`) {
		t.Fatalf("warning printed the response body:\n%s", got)
	}
}

// A truncated verdict is recoverable when the escalation succeeds: the run keeps
// its verdict and pays for two calls, not three.
func TestTruncatedVerdictSucceedsAfterTheEscalatedRetry(t *testing.T) {
	fastVerdictRetries(t)
	var buf bytes.Buffer
	p := &sequenceProvider{responses: []*provider.ChatCompletionResponse{
		{
			Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte(`{"pass":`)), FinishReason: "length"}},
			Usage:   &aop.TokenUsage{OutputTokens: 2048, TotalTokens: 2048},
		},
		{
			Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte(`{"pass":true,"continue":false,"reason":"done","feedback":"","inherit_context":false}`)), FinishReason: "tool_calls"}},
			Usage:   &aop.TokenUsage{OutputTokens: 64, TotalTokens: 64},
		},
	}}
	e := New(Config{
		Provider: p, Model: "asked-model", MaxRetries: 3,
		Logger:  telemetry.NewLogger(telemetry.LogConfig{Output: &buf}),
		Prompts: evaluatorTestPrompts{},
	})
	firstBudget, escalatedBudget := e.verdictBudgets()

	verdict, usage, err := e.Evaluate(context.Background(), Request{Goal: "finish the task"})
	if err != nil {
		t.Fatalf("evaluation error = %v", err)
	}
	if verdict == nil || !verdict.Pass || verdict.Reason != "done" {
		t.Fatalf("verdict = %+v", verdict)
	}
	if p.calls != 2 || p.requests[0].MaxTokens != firstBudget || p.requests[1].MaxTokens != escalatedBudget {
		t.Fatalf("calls = %d, budgets = %d/%d; want %d/%d", p.calls, p.requests[0].MaxTokens, p.requests[1].MaxTokens, firstBudget, escalatedBudget)
	}
	if usage == nil || usage.OutputTokens != 2048+64 || usage.TotalTokens != 2048+64 {
		t.Fatalf("usage = %+v, want both attempts counted", usage)
	}
}

// An answer with no verdict call is diagnosed too: the byte count covers the
// tool calls it did make, and a provider that reports no usage stays "unknown"
// rather than a fabricated zero.
func TestMissingVerdictWarningCountsToolArguments(t *testing.T) {
	var buf bytes.Buffer
	otherArgs := []byte(`{"q":"x"}`) // 9 bytes
	p := &countingProvider{response: &provider.ChatCompletionResponse{
		Choices: []provider.Choice{{Message: toolCallMessage("search", otherArgs), FinishReason: "tool_calls"}},
	}}
	e := New(Config{
		Provider: p, Model: "asked-model", MaxRetries: 1,
		Logger:  telemetry.NewLogger(telemetry.LogConfig{Output: &buf}),
		Prompts: evaluatorTestPrompts{},
	})

	_, _, err := e.Evaluate(context.Background(), Request{Goal: "finish the task"})
	if err == nil || !strings.Contains(err.Error(), "evaluate failed after 1 attempts: model did not call verdict tool") {
		t.Fatalf("evaluation error = %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		"finish_reason=tool_calls",
		"tool_args_bytes=9",
		"output_tokens=unknown",
		"model=asked-model",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("warning lacks %q:\n%s", want, got)
		}
	}
}

// A syntactically valid fragment can silently decode into Go zero values.
func TestVerdictRequiredFields(t *testing.T) {
	for _, raw := range []string{"null", "{}", `{"pass":true}`, `{"pass":false,"continue":null,"reason":"","feedback":"","inherit_context":false}`} {
		p := &countingProvider{response: &provider.ChatCompletionResponse{Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte(raw)), FinishReason: "tool_calls"}}}}
		e := New(Config{Provider: p, Model: "test", MaxRetries: 1, Prompts: evaluatorTestPrompts{}})
		if v, _, err := e.Evaluate(context.Background(), Request{Goal: "check"}); err == nil || v != nil {
			t.Errorf("accepted incomplete verdict %s: %+v", raw, v)
		}
	}
}

// The evaluator prompt only requires continue/reason for a failed verdict and
// feedback only when it asks for another round. A pass verdict that omits those
// fields is complete and must not be retried three times and recorded as an
// eval failure. Case variants are accepted like encoding/json accepts them, but
// a duplicate after case folding is ambiguous and must be refused.
func TestVerdictPassOmitsRoundFieldsAndRejectsCaseDuplicates(t *testing.T) {
	accept := []string{
		`{"pass":true,"reason":"done","inherit_context":true}`,
		`{"Pass":true,"Reason":"done","Inherit_Context":true}`,
	}
	for _, raw := range accept {
		p := &countingProvider{response: &provider.ChatCompletionResponse{Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte(raw)), FinishReason: "tool_calls"}}}}
		e := New(Config{Provider: p, Model: "test", MaxRetries: 1, Prompts: evaluatorTestPrompts{}})
		v, _, err := e.Evaluate(context.Background(), Request{Goal: "check"})
		if err != nil || v == nil || !v.Pass {
			t.Errorf("pass verdict %s rejected: %+v, %v", raw, v, err)
		}
	}
	reject := []string{
		`{"pass":true,"Pass":false,"reason":"done","inherit_context":true}`,
		`{"pass":false,"continue":true,"reason":"more","feedback":"next","inherit_context":true,"Feedback":"other"}`,
	}
	for _, raw := range reject {
		p := &countingProvider{response: &provider.ChatCompletionResponse{Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte(raw)), FinishReason: "tool_calls"}}}}
		e := New(Config{Provider: p, Model: "test", MaxRetries: 1, Prompts: evaluatorTestPrompts{}})
		if v, _, err := e.Evaluate(context.Background(), Request{Goal: "check"}); err == nil || v != nil {
			t.Errorf("ambiguous verdict %s accepted: %+v", raw, v)
		}
	}
}

// A different error on the escalated request must not spend another large request.
func TestVerdictMixedFailureStopsAfterEscalation(t *testing.T) {
	fastVerdictRetries(t)
	p := &sequenceProvider{responses: []*provider.ChatCompletionResponse{
		{Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte("{}")), FinishReason: "length"}}, Usage: &aop.TokenUsage{TotalTokens: 10}},
		{Choices: []provider.Choice{{Message: toolCallMessage("other", []byte("{}")), FinishReason: "stop"}}, Usage: &aop.TokenUsage{TotalTokens: 20}},
	}}
	e := New(Config{Provider: p, Model: "test", MaxRetries: 3, Prompts: evaluatorTestPrompts{}})
	firstBudget, escalatedBudget := e.verdictBudgets()
	v, u, err := e.Evaluate(context.Background(), Request{Goal: "check"})
	if err == nil || v != nil || p.calls != 2 || p.requests[0].MaxTokens != firstBudget || p.requests[1].MaxTokens != escalatedBudget || u.GetTotalTokens() != 30 {
		t.Fatalf("calls=%d verdict=%v usage=%v err=%v", p.calls, v, u, err)
	}
}

// An ordinary transient API error (here a 502) follows the normal retry
// budget: the retry keeps the first budget and the unchanged prompt. Only a
// typed output-limit truncation may spend the larger one-time budget.
func TestTransientAPIErrorRetriesAtTheSameBudget(t *testing.T) {
	fastVerdictRetries(t)
	p := &failingThenVerdictProvider{
		fail: &provider.APIError{
			StatusCode: 502,
			Message:    "gateway upstream unavailable",
		},
		response: &provider.ChatCompletionResponse{
			Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte(`{"pass":true,"continue":false,"reason":"done","feedback":"","inherit_context":false}`)), FinishReason: "tool_calls"}},
			Usage:   &aop.TokenUsage{OutputTokens: 64, TotalTokens: 64},
		},
	}
	e := New(Config{
		Provider: p, Model: "asked-model", MaxRetries: 3,
		Prompts: evaluatorTestPrompts{},
	})
	firstBudget, _ := e.verdictBudgets()

	verdict, usage, err := e.Evaluate(context.Background(), Request{Goal: "finish the task"})
	if err != nil {
		t.Fatalf("evaluation error = %v", err)
	}
	if verdict == nil || !verdict.Pass || verdict.Reason != "done" {
		t.Fatalf("verdict = %+v", verdict)
	}
	if p.calls != 2 {
		t.Fatalf("provider calls = %d, want 2 (one failed, one ordinary retry)", p.calls)
	}
	for i, request := range p.requests {
		if request.MaxTokens != firstBudget {
			t.Fatalf("request %d budget = %d, want the unchanged first budget %d for an ordinary error", i+1, request.MaxTokens, firstBudget)
		}
	}
	last := p.requests[1].Messages[len(p.requests[1].Messages)-1]
	if strings.Contains(provider.MessageText(last), "keep `reason` and `feedback` to one short sentence") {
		t.Fatal("ordinary transient retry used the truncation compact-verdict instruction")
	}
	if usage == nil || usage.TotalTokens != 64 {
		t.Fatalf("usage = %+v, want the successful attempt counted", usage)
	}
}

// Plain 429 and 500 failures must keep the documented MaxRetries budget instead
// of stopping after the second attempt; each attempt stays at the first output
// budget, and a retryable status plus a transient-looking body is not allowed to
// turn a non-retryable 4xx into a retry.
func TestTransientVerdictErrorsKeepMaxRetries(t *testing.T) {
	fastVerdictRetries(t)
	for _, test := range []struct {
		name        string
		err         error
		wantCalls   int
		wantAttempt string
	}{
		{
			name:        "429_rate_limit",
			err:         &provider.APIError{StatusCode: 429, Message: "rate limit exceeded"},
			wantCalls:   3,
			wantAttempt: "after 3 attempts",
		},
		{
			name:        "500_server_error",
			err:         &provider.APIError{StatusCode: 500, Message: "internal server error"},
			wantCalls:   3,
			wantAttempt: "after 3 attempts",
		},
		{
			name:        "400_rejected_request_fails_fast",
			err:         &provider.APIError{StatusCode: 400, Message: "connection reset by peer"},
			wantCalls:   1,
			wantAttempt: "after 1 attempts",
		},
		{
			name:        "in_stream_quota_is_permanent",
			err:         &provider.APIError{Type: "insufficient_quota", Message: "no credit"},
			wantCalls:   1,
			wantAttempt: "after 1 attempts",
		},
		{
			name:        "in_stream_api_error_is_transport",
			err:         &provider.APIError{Type: "api_error", Message: "gateway link dropped"},
			wantCalls:   3,
			wantAttempt: "after 3 attempts",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := &errorProvider{err: test.err}
			e := New(Config{Provider: p, Model: "test", MaxRetries: 3, Prompts: evaluatorTestPrompts{}})
			firstBudget, _ := e.verdictBudgets()
			_, usage, err := e.Evaluate(context.Background(), Request{Goal: "check"})
			if err == nil || !strings.Contains(err.Error(), test.wantAttempt) {
				t.Fatalf("error = %v, want %q", err, test.wantAttempt)
			}
			if usage != nil {
				t.Fatalf("usage = %+v, want nil when no attempt reported tokens", usage)
			}
			if p.calls != test.wantCalls {
				t.Fatalf("calls = %d, want %d", p.calls, test.wantCalls)
			}
			for i, request := range p.requests {
				if request.MaxTokens != firstBudget {
					t.Fatalf("request %d budget = %d, want %d", i+1, request.MaxTokens, firstBudget)
				}
			}
		})
	}
}

// The verdict output budget is derived from the model's configured output cap
// and resolved context window, not from fixed verdict constants. A small window
// bounds the request so its output can coexist with its prompt.
func TestVerdictBudgetsDeriveFromModelCapAndContextWindow(t *testing.T) {
	for _, test := range []struct {
		name      string
		config    Config
		wantFirst int
		wantMax   int
	}{
		{name: "default_harness_cap", config: Config{Model: "unknown-model"}, wantFirst: 8192, wantMax: 16384},
		{name: "configured_output_cap", config: Config{Model: "asked-model", MaxTokens: 32768, ContextWindow: 1_000_000}, wantFirst: 16384, wantMax: 32768},
		{name: "small_configured_cap", config: Config{Model: "asked-model", MaxTokens: 4096, ContextWindow: 128000}, wantFirst: 2048, wantMax: 4096},
		{name: "small_context_window_bounds_cap", config: Config{Model: "asked-model", MaxTokens: 16384, ContextWindow: 8192}, wantFirst: 1024, wantMax: 2048},
	} {
		t.Run(test.name, func(t *testing.T) {
			e := New(test.config)
			first, escalated := e.verdictBudgets()
			if first != test.wantFirst || escalated != test.wantMax {
				t.Fatalf("budgets = %d/%d, want %d/%d", first, escalated, test.wantFirst, test.wantMax)
			}
		})
	}

	// UseMaxTokens adopts the owning agent's cap but never overrides an explicit
	// evaluator configuration.
	e := New(Config{Model: "asked-model", ContextWindow: 1_000_000})
	e.UseMaxTokens(32768)
	if first, escalated := e.verdictBudgets(); first != 16384 || escalated != 32768 {
		t.Fatalf("adopted budgets = %d/%d, want 16384/32768", first, escalated)
	}
	explicit := New(Config{Model: "asked-model", ContextWindow: 1_000_000, MaxTokens: 4096})
	explicit.UseMaxTokens(32768)
	if first, escalated := explicit.verdictBudgets(); first != 2048 || escalated != 4096 {
		t.Fatalf("explicit budgets were overwritten: %d/%d, want 2048/4096", first, escalated)
	}
}

// The agent's own MaxTokens reaches the verdict budget through RunWithEval: a
// model configured for 32768 output tokens must not silently clamp the verdict
// to the harness default.
func TestRunWithEvalAdoptsAgentMaxTokensForTruncationEscalation(t *testing.T) {
	fastVerdictRetries(t)
	executor := &fixedProvider{response: executorReply(&aop.TokenUsage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15})}
	judge := &sequenceProvider{responses: []*provider.ChatCompletionResponse{
		{Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte(`{"pass":`)), FinishReason: "length"}}},
		{Choices: []provider.Choice{{Message: toolCallMessage("verdict", []byte(`{"pass":true,"continue":false,"reason":"done","feedback":"","inherit_context":true}`)), FinishReason: "tool_calls"}}},
	}}
	ag := agent.NewAgent(agent.Config{Loop: agent.StandardLoop{}, Provider: executor, Model: "asked-model", MaxTokens: 32768, ContextWindow: 1_000_000})
	_, verdict, err := RunWithEval(context.Background(), ag,
		NewLoopConfig(judge, "asked-model", nil, evaluatorTestPrompts{}, "finish the task", "finish it", "1"))
	if err != nil {
		t.Fatalf("RunWithEval() error = %v", err)
	}
	if verdict == nil || !verdict.Pass {
		t.Fatalf("verdict = %+v", verdict)
	}
	if judge.calls != 2 || judge.requests[0].MaxTokens != 16384 || judge.requests[1].MaxTokens != 32768 {
		t.Fatalf("calls=%d budgets=%d/%d, want 2 calls at 16384 then 32768", judge.calls, judge.requests[0].MaxTokens, judge.requests[1].MaxTokens)
	}
}
