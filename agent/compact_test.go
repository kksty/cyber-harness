package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/chainreactors/cyber/agent/prompt"
	"github.com/chainreactors/cyber/agent/provider"
	aop "github.com/chainreactors/cyber/aop"
)

type compactionTestPrompts struct{}

func (compactionTestPrompts) Build(_ context.Context, input prompt.Context) prompt.Result {
	switch input.Target {
	case prompt.CompactSystem:
		return prompt.Result{Prompt: "summarize the conversation"}
	case prompt.CompactPrefix:
		return prompt.Result{Prompt: "summarize the retained turn prefix"}
	case prompt.CompactRequest:
		return prompt.Result{Prompt: "create a context checkpoint " + input.Compaction.CustomInstructions}
	default:
		return prompt.Result{}
	}
}

func msg(role, content string) *aop.Message {
	return textMessage(role, content)
}

func toolResult(id, content string) *aop.Message {
	return toolResultMessage(id, content)
}

func TestEstimateMessageTokens(t *testing.T) {
	tests := []struct {
		name string
		msg  *aop.Message
		want int
	}{
		{"empty", &aop.Message{Role: "user"}, 0},
		{"short text", msg("user", "hello"), 2},                                // 5 chars → ceil(5/4) = 2
		{"exact boundary", msg("user", "abcd"), 1},                             // 4 chars → 1
		{"longer text", msg("user", "hello world, this is a test message"), 9}, // 35 chars → ceil(35/4) = 9
		{"image", imageMessage("user", aop.Image("image/png", []byte("data"))), 1200},
		{"with tool calls", &aop.Message{
			Role:    "assistant",
			Content: []*aop.Content{toolCallContent("", "bash", `{"command":"ls -la"}`)},
		}, 6}, // (4+19+3)/4 = 6
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := estimateMessageTokens(tt.msg)
			if got != tt.want {
				t.Errorf("estimateMessageTokens() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestEstimateAllTokens(t *testing.T) {
	msgs := []*aop.Message{
		msg("user", "hello"),       // 2
		msg("assistant", "world"),  // 2
		msg("user", "how are you"), // 3
	}
	got := estimateAllTokens(msgs)
	want := 7
	if got != want {
		t.Errorf("estimateAllTokens() = %d, want %d", got, want)
	}
}

func TestFindCutPoint(t *testing.T) {
	longContent := make([]byte, 100000)
	for i := range longContent {
		longContent[i] = 'a'
	}
	longStr := string(longContent)

	tests := []struct {
		name       string
		msgs       []*aop.Message
		keepTokens int
		wantIdx    int
	}{
		{
			"all fit within budget",
			[]*aop.Message{msg("user", "hi"), msg("assistant", "hello")},
			20000,
			0,
		},
		{
			"split a single oversized turn",
			[]*aop.Message{msg("user", longStr), msg("assistant", "recent")},
			20000,
			1,
		},
		{
			"split at assistant boundary to honor recent budget",
			[]*aop.Message{
				msg("user", longStr),      // ~25000 tokens — old
				msg("assistant", longStr), // ~25000 tokens — old
				msg("user", "recent"),     // kept
				msg("assistant", "reply"), // kept
			},
			20000,
			1, // Pi-style split turn keeps from the nearest valid assistant boundary
		},
		{
			"assistant boundary before old tool result",
			[]*aop.Message{
				msg("user", longStr),
				msg("assistant", longStr),
				toolResult("tc1", "result"),
				msg("user", "recent"),
				msg("assistant", "reply"),
			},
			20000,
			1, // assistant is valid; a tool result itself is never a cut point
		},
		{
			"split an oversized tool turn at an assistant boundary",
			[]*aop.Message{
				msg("user", longStr),
				msg("assistant", "calling a tool"),
				toolResult("tc1", longStr),
				msg("assistant", "tool follow-up"),
			},
			20000,
			3, // never retain from the tool result; summarize the turn prefix
		},
		{
			"empty messages",
			[]*aop.Message{},
			20000,
			0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findCompactionCut(tt.msgs, tt.keepTokens).FirstKept
			if got != tt.wantIdx {
				t.Errorf("findCompactionCut().FirstKept = %d, want %d", got, tt.wantIdx)
			}
		})
	}
}

func TestCompactHistorySummarizesOversizedTurnPrefix(t *testing.T) {
	long := strings.Repeat("x", 100000)
	llm := &scriptedProvider{responses: []*provider.ChatCompletionResponse{
		chatResponse(NewTextMessage("assistant", "prefix checkpoint")),
	}}
	toolCall := ChatMessage{Role: "assistant", ToolCalls: []ToolCall{{
		ID: "tc1", Type: "function", Function: FunctionCall{Name: "bash", Arguments: `{"command":"scan"}`},
	}}}.toAOP()
	messages := []*aop.Message{
		msg("user", long),
		toolCall,
		toolResult("tc1", long),
		msg("assistant", "recent suffix"),
	}

	compacted, result, err := compactHistory(context.Background(), CompactConfig{
		Provider: llm, Model: "custom", KeepRecentTokens: 20000,
		ReserveTokens: 16384, MaxTokens: 16384, PromptResolver: compactionTestPrompts{},
	}, messages)
	if err != nil {
		t.Fatal(err)
	}
	if len(llm.requestsSnapshot()) != 1 {
		t.Fatalf("summary requests = %d, want one turn-prefix request", len(llm.requestsSnapshot()))
	}
	// The first message is preserved verbatim; the split turn's remainder is
	// summarized into the message that follows it.
	if len(compacted) != 3 || compacted[0] != messages[0] ||
		compacted[2].Role != "assistant" || messageContent(compacted[2]) != "recent suffix" {
		t.Fatalf("compacted messages = %#v", compacted)
	}
	if !strings.Contains(messageContent(compacted[1]), "Turn Context (split turn)") ||
		!strings.Contains(messageContent(compacted[1]), "prefix checkpoint") {
		t.Fatalf("split-turn summary = %q", messageContent(compacted[1]))
	}
	if !strings.Contains(messageContent(compacted[1]), "This summary is lossy") ||
		!strings.Contains(messageContent(compacted[1]), "re-read any notes") {
		t.Fatalf("compacted summary lost the reminder to re-read durable sources: %q", messageContent(compacted[1]))
	}
	if result.KeptMessages != 2 {
		t.Fatalf("compact result = %+v", result)
	}
}

func TestSerializeMessages(t *testing.T) {
	msgs := []*aop.Message{
		msg("user", "search for bugs"),
		msg("assistant", "I'll search now"),
	}
	result := serializeMessages(msgs)
	if result == "" {
		t.Fatal("serializeMessages returned empty string")
	}
	if !contains(result, "[User]: search for bugs") {
		t.Errorf("missing user message in serialized output")
	}
	if !contains(result, "[Assistant]: I'll search now") {
		t.Errorf("missing assistant message in serialized output")
	}
}

func TestSerializeMessagesKeepsBoundedNestedToolTextOutOfUserRole(t *testing.T) {
	for _, role := range []string{"tool", "user"} {
		m := toolResult("tc1", "sample text")
		m.Role = role
		if got := serializeMessages([]*aop.Message{m}); got != "[Tool Result]: sample text\n\n" {
			t.Fatalf("%s result: %q", role, got)
		}
		m = toolResult("tc2", strings.Repeat("样本", 500)+"hidden suffix")
		m.Role = role
		got := serializeMessages([]*aop.Message{m})
		if !strings.HasPrefix(got, "[Tool Result]: 样本") || !strings.HasSuffix(got, "...\n\n") || !utf8.ValidString(got) || len(got) > len("[Tool Result]: \n\n")+500 {
			t.Fatalf("%s unbounded or missing result: %q", role, got)
		}
	}
}

func TestShouldCompactContextUsesReserveThreshold(t *testing.T) {
	settings := CompactionSettings{ReserveTokens: 16384}
	if shouldCompactContext(983616, 1000000, settings) {
		t.Fatal("equal-to threshold should not compact")
	}
	if !shouldCompactContext(983617, 1000000, settings) {
		t.Fatal("usage above context_window-reserve_tokens should compact")
	}
}

func TestEffectiveCompactionLimitsFitSmallContext(t *testing.T) {
	reserve, keepRecent := effectiveCompactionLimits(8192, CompactionSettings{})
	if reserve != 2048 || keepRecent != 4096 {
		t.Fatalf("limits = %d/%d, want 2048/4096", reserve, keepRecent)
	}
}

func TestRunAutomaticallyCompactsBeforeThresholdRequest(t *testing.T) {
	long := strings.Repeat("x", 9000)
	llm := &scriptedProvider{responses: []*provider.ChatCompletionResponse{
		chatResponse(NewTextMessage("assistant", "history checkpoint")),
		chatResponse(NewTextMessage("assistant", "turn-prefix checkpoint")),
		chatResponse(NewTextMessage("assistant", "final answer")),
	}}
	agent := NewAgent(Config{Loop: StandardLoop{},
		Provider:       llm,
		PromptResolver: compactionTestPrompts{},
		Tools:          newTestTools(t),
		Model:          "custom",
		MaxTokens:      64,
		ContextWindow:  8192,
		Compaction: CompactionSettings{
			ReserveTokens:    40,
			KeepRecentTokens: 20,
		},
	})
	// The first message stays in context, so it must fit the small test window
	// beside the retained tail; the old history after it is what overflows.
	loaded := []*aop.Message{
		msg("user", "task brief"), msg("assistant", long),
		msg("user", long), msg("assistant", long),
		msg("user", long), msg("assistant", long),
	}
	agent.LoadMessages(loaded)

	result, err := agent.Run(context.Background(), TextInput("continue"))
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Output != "final answer" {
		t.Fatalf("output = %q, want final answer", result.Output)
	}
	requests := llm.requestsSnapshot()
	if len(requests) != 3 {
		t.Fatalf("provider requests = %d, want history summary + turn-prefix summary + normal request", len(requests))
	}
	if got, want := requests[0].MaxTokens, 32; got != want {
		t.Fatalf("summary max_tokens = %d, want %d", got, want)
	}
	if got, want := requests[1].MaxTokens, 20; got != want {
		t.Fatalf("turn-prefix max_tokens = %d, want %d", got, want)
	}
	// The session's first message survives; the checkpoint follows it.
	if len(result.Messages) < 3 || result.Messages[0] != loaded[0] {
		t.Fatalf("compacted messages = %#v", result.Messages)
	}
	summaryContent := provider.MessageText(result.Messages[1])
	if !strings.Contains(summaryContent, "history checkpoint") ||
		!strings.Contains(summaryContent, "turn-prefix checkpoint") {
		t.Fatalf("compacted messages = %#v", result.Messages)
	}
	if len(result.NewMessages) != 2 {
		t.Fatalf("new messages = %d, want run-scoped user/assistant pair: %#v", len(result.NewMessages), result.NewMessages)
	}
}

func TestRunRecoversFromContextOverflowOnce(t *testing.T) {
	long := strings.Repeat("x", 240)
	calls := 0
	llm := &callbackProvider{fn: func(_ context.Context, _ *provider.ChatCompletionRequest) (*provider.ChatCompletionResponse, error) {
		calls++
		switch calls {
		case 1:
			return nil, fmt.Errorf("prompt is too long: request exceeds maximum")
		case 2, 3:
			return chatResponse(NewTextMessage("assistant", "overflow checkpoint")), nil
		default:
			return chatResponse(NewTextMessage("assistant", "recovered")), nil
		}
	}}
	agent := NewAgent(Config{Loop: StandardLoop{},
		Provider:       llm,
		PromptResolver: compactionTestPrompts{},
		Tools:          newTestTools(t),
		Model:          "custom",
		MaxTokens:      64,
		ContextWindow:  1000000,
		MaxRetries:     -1,
		Compaction: CompactionSettings{
			ReserveTokens:    40,
			KeepRecentTokens: 20,
		},
	})
	agent.LoadMessages([]*aop.Message{
		msg("user", long), msg("assistant", long),
		msg("user", long), msg("assistant", long),
	})

	result, err := agent.Run(context.Background(), TextInput("continue"))
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Output != "recovered" || calls != 4 {
		t.Fatalf("output=%q calls=%d, want recovered/4", result.Output, calls)
	}
}

func TestCompactHistoryRejectsTruncatedSummary(t *testing.T) {
	long := strings.Repeat("x", 240)
	llm := &scriptedProvider{responses: []*provider.ChatCompletionResponse{{
		Choices: []provider.Choice{{
			Message:      NewTextMessage("assistant", "incomplete checkpoint").toAOP(),
			FinishReason: "max_tokens",
		}},
	}}}
	// One extra historical message after the preserved first message, or the cut
	// would leave only the first message to summarize and report nothing to
	// compact before any request is made.
	messages := []*aop.Message{
		msg("user", long), msg("assistant", long), msg("assistant", long),
		msg("user", "recent"), msg("assistant", "reply"),
	}

	compacted, _, err := compactHistory(context.Background(), CompactConfig{
		Provider: llm, Model: "test", KeepRecentTokens: 20,
		ReserveTokens: 40, MaxTokens: 64, PromptResolver: compactionTestPrompts{},
	}, messages)
	if err == nil || !strings.Contains(err.Error(), "summary output truncated") {
		t.Fatalf("compactHistory() error = %v, want truncated summary error", err)
	}
	if compacted != nil {
		t.Fatalf("truncated summary replaced history: %#v", compacted)
	}
}

func TestContextOverflowDetectionExcludesRateLimits(t *testing.T) {
	if !isContextOverflowError(fmt.Errorf("input exceeds the context window")) {
		t.Fatal("expected context overflow detection")
	}
	if isContextOverflowError(fmt.Errorf("rate limit: too many tokens, retry later")) {
		t.Fatal("rate limit must not be treated as context overflow")
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && searchString(s, substr)
}

func searchString(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// The first message holds the session's brief: the task, the built-in
// constraints and the acceptance criteria live only there. Compaction used to
// summarize it into the checkpoint along with everything else, so the executor
// resumed with a paraphrase of its own rules. It must survive byte-for-byte,
// with the summary covering only what follows it.
func TestCompactHistoryKeepsTheFirstMessageVerbatim(t *testing.T) {
	long := strings.Repeat("x", 100000)
	llm := &scriptedProvider{responses: []*provider.ChatCompletionResponse{
		chatResponse(NewTextMessage("assistant", "history checkpoint")),
	}}
	brief := msg("user", "stay inside the built-in constraints; acceptance = evidence attached")
	messages := []*aop.Message{
		brief,
		msg("assistant", long),
		msg("user", long),
		msg("assistant", "recent suffix"),
	}

	compacted, result, err := compactHistory(context.Background(), CompactConfig{
		Provider: llm, Model: "custom", KeepRecentTokens: 20000,
		ReserveTokens: 16384, MaxTokens: 16384, PromptResolver: compactionTestPrompts{},
	}, messages)
	if err != nil {
		t.Fatal(err)
	}
	if len(compacted) != 4 {
		t.Fatalf("compacted messages = %d, want first message + summary + 2 retained: %#v", len(compacted), compacted)
	}
	if compacted[0] != messages[0] || messageContent(compacted[0]) != messageContent(brief) {
		t.Fatalf("first message changed under compaction: %q", messageContent(compacted[0]))
	}
	if !strings.Contains(messageContent(compacted[1]), "history checkpoint") ||
		!strings.Contains(messageContent(compacted[1]), "compacted into the following summary") {
		t.Fatalf("second message is not the summary: %q", messageContent(compacted[1]))
	}
	if compacted[2] != messages[2] || compacted[3] != messages[3] {
		t.Fatalf("retained tail changed: %#v", compacted[2:])
	}
	if result.KeptMessages != 3 {
		t.Fatalf("compact result = %+v, want the first message counted as kept", result)
	}
}

// When the cut leaves only the preserved first message on the summarized side
// there is nothing to summarize. This used to summarize that single message
// (including a session brief) instead of reporting "nothing to compact".
func TestCompactHistoryReportsNothingWhenOnlyTheFirstMessagePrecedesTheCut(t *testing.T) {
	long := strings.Repeat("x", 100000)
	llm := &scriptedProvider{responses: []*provider.ChatCompletionResponse{
		chatResponse(NewTextMessage("assistant", "should not be requested")),
	}}
	messages := []*aop.Message{
		msg("user", long),
		msg("assistant", "recent suffix"),
	}

	compacted, _, err := compactHistory(context.Background(), CompactConfig{
		Provider: llm, Model: "custom", KeepRecentTokens: 20000,
		ReserveTokens: 16384, MaxTokens: 16384, PromptResolver: compactionTestPrompts{},
	}, messages)
	if err == nil || !strings.Contains(err.Error(), "nothing to compact") {
		t.Fatalf("compactHistory() error = %v, want nothing-to-compact", err)
	}
	if compacted != nil {
		t.Fatalf("compacted messages = %#v, want none", compacted)
	}
	if requests := llm.requestsSnapshot(); len(requests) != 0 {
		t.Fatalf("summary requests = %d, want none", len(requests))
	}
}
