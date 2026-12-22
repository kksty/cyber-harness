package agent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	provider "github.com/chainreactors/cyber/agent/provider"
)

// Verbatim from the huya.com project journals (2026-12-22, gateway magpie's
// opencode-go upstream): the gateway answers HTTP 200 and then reports the
// broken upstream link as an in-stream error chunk. The provider therefore
// builds a typed *APIError with StatusCode 0 and Type "api_error".
const inStreamConnectionLostMessage = "OpenCode Go: connection lost mid-reply (read tcp 192.168.121.97:3613->104.18.11.66:443: wsarecv: A connection attempt failed because the connected party did not properly respond after a period of time, or established connection failed because connected host has failed to respond.)"

// An error carried inside a 200 response has no HTTP status to classify; its
// text is the only signal. Before the fix isRetryableError returned
// APIError.IsRetryable() directly, which only knows HTTP status codes, so this
// transient link loss was treated as permanent: the run ended after the first
// attempt with "LLM stream failed at turn N: API error [api_error]: ..." and
// saker recorded stop_reason=error, even though the same text as an untyped
// error was already retried.
func TestIsRetryableInStreamAPIError(t *testing.T) {
	typed := &provider.APIError{Type: "api_error", Message: inStreamConnectionLostMessage}
	if got := typed.Error(); got != "API error [api_error]: "+inStreamConnectionLostMessage {
		t.Fatalf("typed error text = %q, want the journal's API error [api_error] form", got)
	}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"typed in-stream error, production journal text", typed, true},
		{"wrapped the way the stream loop wraps it", fmt.Errorf("LLM stream failed at turn 34: %w", typed), true},
		{"same text as plain error", fmt.Errorf("API error [api_error]: %s", inStreamConnectionLostMessage), true},
		{"in-stream http2 connection lost", &provider.APIError{Type: "api_error", Message: "OpenCode Go: connection lost mid-reply (http2: client connection lost)"}, true},
		// Boundary: a real HTTP status stays authoritative; a retryable-sounding
		// body cannot turn a 4xx rejection into a retry.
		{"typed error with HTTP 400", &provider.APIError{StatusCode: 400, Type: "api_error", Message: inStreamConnectionLostMessage}, false},
		// Boundary: transient-looking transport alone is not enough; permanent
		// in-stream verdicts still must not be retried.
		{"in-stream quota exhausted", &provider.APIError{Type: "api_error", Message: "insufficient quota: balance exhausted"}, false},
		{"in-stream invalid request", &provider.APIError{Type: "api_error", Message: "invalid request: model not found"}, false},
		{"typed error with empty message", &provider.APIError{Type: "api_error"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRetryableError(tc.err); got != tc.want {
				t.Fatalf("isRetryableError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// End-to-end reproduction over the real OpenAI-compatible streaming provider:
// the first request ends the SSE stream with an error chunk after HTTP 200,
// the second succeeds. The agent must spend a retry and recover instead of
// ending the run with stop_reason=error.
func TestStreamInStreamAPIErrorIsRetried(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q, want /v1/chat/completions", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			// The journal records this chunk as API error [api_error]: ...
			fmt.Fprintf(w, "data: {\"error\":{\"type\":\"api_error\",\"message\":%q}}\n\n", inStreamConnectionLostMessage)
			return
		}
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer server.Close()

	p, err := provider.NewOpenAIProvider(&provider.ProviderConfig{
		Provider: "openai",
		BaseURL:  server.URL + "/v1",
		APIKey:   "test-key",
		Model:    "test",
		Timeout:  5,
	})
	if err != nil {
		t.Fatalf("NewOpenAIProvider() error = %v", err)
	}
	result, err := (NewAgent(Config{
		Loop:       StandardLoop{},
		Provider:   p,
		Model:      "test",
		Stream:     true,
		MaxRetries: 1,
	})).Run(context.Background(), TextInput("hello"))
	if err != nil {
		t.Fatalf("Run() error = %v, want success after retrying the in-stream API error", err)
	}
	if result.Output != "recovered" {
		t.Fatalf("result = %q, want recovered", result.Output)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("provider calls = %d, want 2 (first failed in-stream, second recovered)", got)
	}
}
