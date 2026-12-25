package agent

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/chainreactors/cyber/agent/hooks"
	"github.com/chainreactors/cyber/agent/inbox"
	"github.com/chainreactors/cyber/agent/provider"
	aop "github.com/chainreactors/cyber/aop"
	"github.com/chainreactors/cyber/core/telemetry"
	types "github.com/chainreactors/cyber/core/types"
)

// Windows socket errnos the retry decision has to recognize by number.
//
// net.Error.Timeout() does not cover them: the platform reports WSAETIMEDOUT
// (10060) for a dial whose SYN was dropped, and Errno.Timeout() on Windows accepts
// only EAGAIN/EWOULDBLOCK/ETIMEDOUT (ETIMEDOUT is 536871033 there), so a genuinely
// timed-out dial answers Timeout()==false and looks permanent. Measured
// 2026-11-23 against the TSecBench 2026-11-22 journals: 11 of 20 failed runs ended
// on `dial tcp …: connectex: A connection attempt failed because the connected
// party did not properly respond…` and 4 more on `wsasend: An existing connection
// was forcibly closed by the remote host`, none of which matched a retry pattern,
// so those runs died on the first attempt. Literal numbers keep this file building
// on Linux and macOS, where they are never produced.
const (
	wsaeTimedout = syscall.Errno(10060) // WSAETIMEDOUT: connect got no answer
	wsaeRefused  = syscall.Errno(10061) // WSAECONNREFUSED: listener gone (gateway restarting)
	wsaeReset    = syscall.Errno(10054) // WSAECONNRESET: peer closed mid-stream
)

// isConnErrnoRetryable answers for the socket numbers above. A refusal is
// included on purpose: at this layer the peer is the model gateway next door,
// which restarts in seconds, so "nobody listening" is usually the tail of a
// restart — unlike a target host that is really gone.
func isConnErrnoRetryable(err error) bool {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case wsaeTimedout, wsaeRefused, wsaeReset:
			return true
		}
		return false
	}
	// Some paths wrap the errno in os.SyscallError without keeping the chain.
	var pathErr *os.SyscallError
	if errors.As(err, &pathErr) && pathErr.Err != nil {
		return isConnErrnoRetryable(pathErr.Err)
	}
	return false
}

type imageDisabler interface {
	DisableImages()
}

var (
	errEmptyResponse          = errors.New("empty response from LLM")
	errContextWindowExhausted = errors.New("context window exhausted")
)

const (
	baseRetryDelay    = 500 * time.Millisecond
	maxRetryDelay     = 32 * time.Second
	retryJitterFactor = 0.25
)

func isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	if isContextOverflowError(err) {
		return false
	}
	if errors.Is(err, provider.ErrCallTimeout) || errors.Is(err, provider.ErrStreamStalled) ||
		errors.Is(err, provider.ErrStreamIncomplete) || errors.Is(err, errEmptyResponse) {
		return true
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	// The socket-number check has to run after the net.Error branch and before the
	// message fallback: on Windows the numbers above are the reliable signal, and a
	// wrapper that kept only the text is covered by the patterns below.
	if isConnErrnoRetryable(err) {
		return true
	}
	var apiErr *provider.APIError
	if errors.As(err, &apiErr) {
		// A response with an HTTP status is classified by that status alone.
		// StatusCode 0 means the gateway delivered the error inside an HTTP 200
		// body (an SSE error chunk or a JSON error object), as magpie's
		// opencode-go upstream does for a dropped stream:
		// `API error [api_error]: OpenCode Go: connection lost mid-reply (...)`
		// (huya.com journals, 2026-12-22). There is no status to classify, and
		// IsRetryable() answers false for 0, so fall through to the same text
		// verdict an untyped error gets: permanent in-stream verdicts (quota,
		// invalid request) still fail fast, transient link loss retries.
		if apiErr.StatusCode != 0 {
			return apiErr.IsRetryable()
		}
	}
	return isRetryableByMessage(err)
}

func isRetryableByMessage(err error) bool {
	msg := strings.ToLower(err.Error())
	// A plain error (a gateway wrapper that lost the *APIError type) still must
	// not be retried when its text says the account is out of quota: waiting
	// cannot refill a balance.
	if provider.QuotaExhaustedMessage(msg) {
		return false
	}
	for _, pattern := range []string{
		"stream stalled",
		"connection reset",
		"connection refused",
		"connection closed",
		// Gateway wording for the same dropped upstream stream, including the
		// HTTP/2 variant ("client connection lost", "connection lost mid-reply").
		"connection lost",
		// Windows socket text, seen in the TSecBench 2026-11-22 journals. The
		// numbers are checked above; these cover wrappers that dropped the errno.
		"did not properly respond",
		"was forcibly closed",
		"actively refused",
		// A truncated stream chunk is the same transient class: the request can be
		// made again.
		"unexpected end of json input",
		"eof",
		"temporary failure",
		"network is unreachable",
		"no such host",
		"api error (429)",
		"api error (500)",
		"api error (502)",
		"api error (503)",
		"api error (529)",
		"rate limit",
		"rate_limit",
		"overloaded",
		"server_error",
		"service unavailable",
		"internal server error",
		"bad gateway",
	} {
		if strings.Contains(msg, pattern) {
			return true
		}
	}
	return false
}

// RetryDelay returns the canonical backoff duration for the given attempt
// index (0-based): 1s·2^attempt, capped at 10s.
func RetryDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	// Clamp before shifting. A large attempt previously overflowed the duration
	// shift to zero, turning a persistent authentication failure into a tight
	// reconnect loop that could saturate the control plane.
	if attempt >= 4 {
		return 10 * time.Second
	}
	return time.Second << uint(attempt)
}

// retryDelayFor computes the backoff for an LLM call retry. It honors a
// Retry-After header when the error carries one (server directive wins and
// bypasses both the backoff formula and the cap); otherwise it falls back to
// exponential backoff with additive jitter: min(base·2^attempt, maxDelay) + jitter.
func retryDelayFor(attempt int, err error) time.Duration {
	if after := retryAfterFromError(err); after > 0 {
		return after
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	jitter := float64(binary.LittleEndian.Uint64(b[:])>>11) / (1 << 53)
	return computeRetryDelay(attempt, jitter)
}

// retryAfterFromError parses a Retry-After header (integer seconds form) from
// an APIError, if present. Returns 0 when absent or unparseable.
func retryAfterFromError(err error) time.Duration {
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) {
		return 0
	}
	if apiErr.Header == nil {
		return 0
	}
	val := strings.TrimSpace(apiErr.Header.Get("Retry-After"))
	if val == "" {
		return 0
	}
	secs, perr := strconv.Atoi(val)
	if perr != nil || secs < 0 {
		return 0
	}
	return time.Duration(secs) * time.Second
}

// computeRetryDelay is the exponential backoff + additive jitter core used by
// the LLM retry loop. Formula: min(baseRetryDelay·2^attempt, maxRetryDelay),
// then add random jitter in [0, retryJitterFactor·delay).
func computeRetryDelay(attempt int, jitterFrac float64) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	// baseDelay·2^attempt, capped at maxDelay
	delay := baseRetryDelay << uint(attempt)
	if delay > maxRetryDelay || delay <= 0 {
		delay = maxRetryDelay
	}
	if jitterFrac > 0 {
		// additive jitter: delay += random·[0, jitterFactor·delay)
		delay += time.Duration(jitterFrac * retryJitterFactor * float64(delay))
	}
	return delay
}

// Only model work receives this short-lived cancellation scope. Tools and the
// task lifetime keep their original context, so interruption cannot kill work.
func requestWithInboxInterrupt(ctx context.Context, cfg Config, em *aopEmitter, messages []*aop.Message, tools []*aop.ToolDefinition, turn int) (*assistantTurn, *aop.TokenUsage, error) {
	if cfg.Inbox == nil {
		return requestWithRetry(ctx, cfg, em, messages, tools, turn)
	}
	signal := cfg.Inbox.InterruptSignal()
	select {
	case <-signal:
		return nil, nil, inbox.ErrInterrupted
	default:
	}
	requestCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-signal:
			cancel(inbox.ErrInterrupted)
		case <-finished:
		case <-requestCtx.Done():
		}
	}()
	assistant, usage, err := requestWithRetry(requestCtx, cfg, em, messages, tools, turn)
	if ctx.Err() != nil {
		return nil, usage, ctx.Err()
	}
	// Check the signal as well as the context: delivery can race a completed
	// response before the cancellation goroutine runs.
	select {
	case <-signal:
		return nil, usage, inbox.ErrInterrupted
	default:
	}
	return assistant, usage, err
}

func requestWithRetry(ctx context.Context, cfg Config, em *aopEmitter, messages []*aop.Message, tools []*aop.ToolDefinition, turn int) (*assistantTurn, *aop.TokenUsage, error) {
	var lastErr error
	total := &aop.TokenUsage{Detail: map[string]uint64{}}
	record := func(usage *aop.TokenUsage) {
		total.Detail["requests"]++
		// The resolved window travels with the usage so a control plane can
		// measure context pressure without duplicating ModelContextWindow.
		if cfg.ContextWindow > 0 {
			total.Detail["context_window"] = uint64(cfg.ContextWindow)
		}
		if usage == nil {
			total.Detail["usage_missing"]++
			return
		}
		MergeTokenUsage(total, usage)
		// The resolved window is authoritative for this session; a provider
		// detail must not replace it.
		if cfg.ContextWindow > 0 {
			total.Detail["context_window"] = uint64(cfg.ContextWindow)
		}
		// Billing includes failed attempts; context size describes only the last.
		total.Detail["context_tokens"] = uint64(provider.UsageTotalTokens(usage))
	}
	maxAttempts := cfg.MaxRetries + 1
	if cfg.MaxRetries < 0 {
		maxAttempts = 1
	}
	// The message id is allocated once per logical assistant message so that
	// retries (including the image-downgrade retry) reuse it — consumers merge
	// deltas and the final message by id.
	messageID := em.allocMessageID()
	discard := false
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			delay := retryDelayFor(attempt-1, lastErr)
			cfg.Logger.Warnf("retrying LLM call (attempt %d/%d) after %s: %v", attempt+1, maxAttempts, delay, lastErr)
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return nil, total, ctx.Err()
			}
			if discard {
				em.messageWithID(messageID, "assistant", nil)
			}
		}

		assistant, usage, streamed, err := requestAssistantMessageWithUsage(ctx, cfg, em, messages, tools, turn, messageID)
		record(usage)
		if err == nil {
			return assistant, total, nil
		}
		lastErr = err
		discard = streamed

		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, total, ctxErr
		}

		if provider.IsImageUnsupportedError(err) {
			cfg.Logger.Warnf("provider does not support images, disabling and retrying")
			if d, ok := cfg.Provider.(imageDisabler); ok {
				d.DisableImages()
			}
			if streamed {
				em.messageWithID(messageID, "assistant", nil)
			}
			assistant, usage, _, retryErr := requestAssistantMessageWithUsage(ctx, cfg, em, messages, tools, turn, messageID)
			record(usage)
			if retryErr == nil {
				return assistant, total, nil
			}
			return nil, total, retryErr
		}

		if !isRetryableError(err) {
			return nil, total, err
		}
	}
	return nil, total, lastErr
}

func requestAssistantMessageWithUsage(ctx context.Context, cfg Config, em *aopEmitter, messages []*aop.Message, tools []*aop.ToolDefinition, turn int, messageID string) (*assistantTurn, *aop.TokenUsage, bool, error) {
	policy, policyErr := hooks.ModelRequestPolicy.Emit(ctx, cfg.Hooks, hooks.ModelRequestEvent{ContextEvent: hooks.ContextEvent{SessionID: cfg.SessionID, TurnID: cfg.TurnID, Turn: turn, Messages: cloneModelMessages(messages)}, Purpose: "execution"})
	if policyErr != nil {
		return nil, nil, false, fmt.Errorf("model request policy: %w", policyErr)
	}
	if policy.Deny != nil {
		return nil, nil, false, policy.Deny
	}
	if policy.DisableTools {
		tools = nil
	}
	req := &provider.ChatCompletionRequest{
		Purpose:        policy.Purpose,
		Model:          cfg.Model,
		Messages:       messages,
		Tools:          tools,
		MaxTokens:      cfg.MaxTokens,
		Temperature:    cfg.Temperature,
		CacheRetention: cfg.CacheRetention,
		SessionID:      cfg.SessionID,
	}
	if cfg.ModelSessionID != "" {
		req.ConversationID = cfg.ModelSessionID
	}
	if req.Purpose == "" {
		req.Purpose = "execution"
	}
	estimatedInputTokens := estimateRequestTokens(messages, tools)
	maxTokens, err := clampMaxTokens(cfg.MaxTokens, cfg.ContextWindow, estimatedInputTokens)
	if err != nil {
		return nil, nil, false, fmt.Errorf("cannot create LLM request at turn %d: %w", turn, err)
	}
	req.MaxTokens = maxTokens
	em.status(statusLLMRequest, &types.LLMRequestDetail{
		Model: req.Model, Messages: uint32(len(req.Messages)), MaxTokens: uint32(max(req.MaxTokens, 0)), Stream: cfg.Stream,
	})
	if cfg.Stream {
		if streaming, ok := cfg.Provider.(provider.StreamingProvider); ok {
			assistant, usage, streamed, err := streamAssistantMessageWithUsage(ctx, streaming, req, em, cfg.Logger, turn, messageID)
			if err == nil && policy.DisableTools && len(provider.MessageToolCalls(assistant.message)) > 0 {
				return nil, usage, streamed, fmt.Errorf("model request policy forbids tool calls for %s", req.Purpose)
			}
			return assistant, usage, streamed, err
		}
	}

	resp, err := cfg.Provider.ChatCompletion(ctx, req)
	var usage *aop.TokenUsage
	if resp != nil {
		usage = resp.Usage
	}
	if err != nil {
		return nil, usage, false, fmt.Errorf("LLM call failed at turn %d: %w", turn, err)
	}
	if resp == nil || len(resp.Choices) == 0 {
		return nil, usage, false, fmt.Errorf("%w at turn %d", errEmptyResponse, turn)
	}
	choice := resp.Choices[0]
	msg := choice.Message
	if msg == nil {
		return nil, usage, false, fmt.Errorf("LLM protocol error at turn %d: choice 0 has no message", turn)
	}
	if policy.DisableTools && len(provider.MessageToolCalls(msg)) > 0 {
		return nil, usage, false, fmt.Errorf("model request policy forbids tool calls for %s", req.Purpose)
	}
	if provider.MessageText(msg) == "" && len(provider.MessageToolCalls(msg)) == 0 {
		return nil, usage, false, fmt.Errorf("LLM protocol error at turn %d: response message has no final text or tool call", turn)
	}
	msg.Id = messageID
	if len(msg.Content) > 0 {
		em.messageProto(msg)
	}
	logUsage(cfg.Logger, resp.Usage)
	return &assistantTurn{message: msg, finishReason: choice.FinishReason}, resp.Usage, false, nil
}

func clampMaxTokens(configured, contextWindow, contextTokens int) (int, error) {
	if configured <= 0 {
		configured = DefaultMaxTokens
	}
	if contextWindow <= 0 {
		return configured, nil
	}
	available := contextWindow - contextTokens - ContextSafetyTokens
	if available < 1 {
		return 0, fmt.Errorf(
			"%w: context_window=%d, estimated_input_tokens=%d, safety_reserve=%d; increase context_window or reduce the conversation history",
			errContextWindowExhausted, contextWindow, contextTokens, ContextSafetyTokens,
		)
	}
	if configured > available {
		return available, nil
	}
	return configured, nil
}

func estimateRequestTokens(messages []*aop.Message, tools []*aop.ToolDefinition) int {
	total := estimateAllTokens(messages)
	if len(tools) == 0 {
		return total
	}
	if encoded, err := json.Marshal(tools); err == nil {
		total += (len(encoded) + 3) / 4
	}
	return total
}

func streamAssistantMessageWithUsage(ctx context.Context, p provider.StreamingProvider, req *provider.ChatCompletionRequest, em *aopEmitter, logger telemetry.Logger, turn int, messageID string) (*assistantTurn, *aop.TokenUsage, bool, error) {
	events, err := p.ChatCompletionStream(ctx, req)
	if err != nil {
		return nil, nil, false, fmt.Errorf("LLM stream failed at turn %d: %w", turn, err)
	}

	builder := newMessageBuilder()
	streamed := false
	seenReasoning := false
	finishReason := ""
	var usage *aop.TokenUsage
	for {
		select {
		case <-ctx.Done():
			return nil, usage, streamed, ctx.Err()
		case event, ok := <-events:
			if !ok {
				goto streamDone
			}
			if event.Err != nil {
				return nil, usage, streamed, fmt.Errorf("LLM stream failed at turn %d: %w", turn, event.Err)
			}
			if event.Usage != nil {
				usage = event.Usage
			}
			if event.FinishReason != "" {
				finishReason = event.FinishReason
			}
			if event.Done {
				goto streamDone
			}
			builder.Apply(event)
			if delta := event.MessageDelta; delta != nil {
				if _, ok := delta.Value.(*aop.MessageDelta_Reasoning); ok {
					seenReasoning = true
				}
				if reasoning := delta.GetReasoning(); reasoning != "" {
					streamed = true
					em.messageDelta(messageID, 0, partReasoning, reasoning)
				}
				if text := delta.GetText(); text != "" {
					streamed = true
					textIndex := 0
					if seenReasoning {
						textIndex = 1
					}
					em.messageDelta(messageID, textIndex, partText, text)
				}
			}
		}
	}
streamDone:
	if err := ctx.Err(); err != nil {
		return nil, usage, streamed, err
	}

	msg := builder.Message()
	msg.Id = messageID
	if len(msg.Content) > 0 {
		em.messageProto(msg)
	}
	logUsage(logger, usage)
	return &assistantTurn{message: msg, finishReason: finishReason}, usage, streamed, nil
}
