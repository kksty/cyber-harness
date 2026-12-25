package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ioaclient "github.com/chainreactors/ioa/client"
	"github.com/chainreactors/ioa/protocols"
)

func TestServerConstructionIsInertAndHandlerIsGated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ioa.sqlite")
	resource := New(Config{Database: path})
	handler := resource.Server.Handler()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("constructor opened store: %v", err)
	}
	check := func(want int) {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("GET", "/health", nil))
		if response.Code != want {
			t.Fatalf("status = %d, want %d", response.Code, want)
		}
	}
	check(503)
	if err := resource.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(200)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("GET", "/mcp", nil))
	if response.Code != 404 {
		t.Fatalf("unselected MCP route = %d", response.Code)
	}
	if err := resource.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(503)
	if _, err := resource.store.ListSpaces(); err == nil {
		t.Fatal("store remained open")
	}
	if err := resource.Start(t.Context()); err == nil {
		t.Fatal("closed server restarted")
	}
	if err := resource.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCloseCancelsAndJoinsRequestsBeforeClosingStore(t *testing.T) {
	resource := New(Config{})
	if err := resource.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	entered, canceled, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	resource.Server.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(canceled)
		<-release
	})
	go func() {
		defer close(returned)
		resource.Server.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/blocked", nil))
	}()
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := resource.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("close = %v", err)
	}
	<-canceled
	if _, err := resource.store.ListSpaces(); err != nil {
		t.Fatalf("store closed before request returned: %v", err)
	}
	close(release)
	<-returned
	if err := resource.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := resource.store.ListSpaces(); err == nil {
		t.Fatal("retry did not release store")
	}
}

func TestServerClosesSSEAndPreservesMCP(t *testing.T) {
	resource := New(Config{AccessKey: "test-key", MCP: true})
	if err := resource.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer resource.Close(context.Background())
	server := httptest.NewServer(resource.Server.Handler())
	defer server.Close()
	client, err := ioaclient.NewClient(strings.Replace(server.URL, "http://", "http://test-key@", 1), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureRegistered(t.Context(), "receiver", "", nil); err != nil {
		t.Fatal(err)
	}
	space, err := client.Space(t.Context(), "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	_, streamErrors, stop, err := client.Subscribe(t.Context(), space.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	request := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response := httptest.NewRecorder()
	resource.Server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "protocolVersion") {
		t.Fatalf("MCP = %d %s", response.Code, response.Body.String())
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := resource.Close(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-streamErrors:
	case <-ctx.Done():
		t.Fatal("SSE did not exit")
	}
	result, err := http.Get(server.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer result.Body.Close()
	_, _ = io.Copy(io.Discard, result.Body)
	if result.StatusCode != 503 {
		t.Fatalf("closed status = %d", result.StatusCode)
	}
}

// A file-backed IOA store must keep spaces and messages across a process
// restart; the hub now points the browser server at a database next to its own
// so a restart is not a silent message gap. The in-memory default loses the
// space the moment the process exits, so this case starts the same file twice
// and reads the message through a fresh client.
func TestFileBackedStoreKeepsMessagesAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ioa.sqlite")
	open := func() (*Resource, *httptest.Server, string) {
		resource := New(Config{AccessKey: "restart-key", Database: path})
		if err := resource.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(resource.Server.Handler())
		return resource, server, strings.Replace(server.URL, "http://", "http://restart-key@", 1)
	}

	resource, server, url := open()
	client, err := ioaclient.NewClient(url, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureRegistered(t.Context(), "receiver", "", nil); err != nil {
		t.Fatal(err)
	}
	space, err := client.Space(t.Context(), "restart", "restart")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Send(t.Context(), space.ID, protocols.SendMessage{Content: map[string]any{"text": "restart-proof"}}); err != nil {
		t.Fatal(err)
	}
	server.Close()
	if err := resource.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	resource2, server2, url2 := open()
	defer server2.Close()
	defer func() { _ = resource2.Close(context.Background()) }()
	client2, err := ioaclient.NewClient(url2, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client2.EnsureRegistered(t.Context(), "receiver", "", nil); err != nil {
		t.Fatal(err)
	}
	history, err := client2.ReadPublic(t.Context(), space.ID, protocols.ReadOptions{All: true})
	if err != nil {
		t.Fatalf("read after restart: %v", err)
	}
	for _, message := range history {
		if text, _ := message.Content["text"].(string); text == "restart-proof" {
			return
		}
	}
	t.Fatalf("message lost across restart: %#v", history)
}

// One write path serves `ioa send` and the console bridge. A protocol body that
// does not match its skill schema (checkpoint requires `id`, team requires
// `team`/`text`, handoff/swarm must be objects) used to reach the store: the
// next consumer saw a malformed protocol message instead of a refused write.
// Validation reads the same embedded `ioa://skills/<name>/schema.json` the
// client documents; plain collaboration text without a content type stays
// untouched. A rejected write must leave no row in the store.
func TestMessageWriteValidatesTheProtocolSchemaAtTheServer(t *testing.T) {
	resource := New(Config{AccessKey: "schema-key"})
	if err := resource.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resource.Close(context.Background()) }()
	server := httptest.NewServer(resource.Server.Handler())
	defer server.Close()
	client, err := ioaclient.NewClient(strings.Replace(server.URL, "http://", "http://schema-key@", 1), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureRegistered(t.Context(), "sender", "", nil); err != nil {
		t.Fatal(err)
	}
	space, err := client.Space(t.Context(), "schema", "schema")
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name        string
		contentType string
		content     map[string]any
	}{
		{name: "checkpoint_without_required_id", contentType: "checkpoint", content: map[string]any{"title": "checkpoint without the required id"}},
		{name: "handoff_with_non_string_title", contentType: "handoff", content: map[string]any{"title": 42}},
		{name: "team_without_required_text", contentType: "team", content: map[string]any{"team": "red"}},
		{name: "swarm_without_required_content", contentType: "swarm", content: map[string]any{"targets": []string{"10.0.0.1"}}},
	} {
		t.Run("rejects_"+test.name, func(t *testing.T) {
			_, err := client.Send(t.Context(), space.ID, protocols.SendMessage{ContentType: test.contentType, Content: test.content})
			if err == nil {
				t.Fatalf("malformed %s was accepted", test.contentType)
			}
			var protocolErr *protocols.Error
			if !errors.As(err, &protocolErr) || protocolErr.Status != http.StatusUnprocessableEntity {
				t.Fatalf("malformed %s error = %v, want a 422 protocol error", test.contentType, err)
			}
			if !strings.Contains(err.Error(), test.contentType) {
				t.Fatalf("refusal does not name the protocol: %v", err)
			}
		})
	}
	history, err := client.ReadPublic(t.Context(), space.ID, protocols.ReadOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 0 {
		t.Fatalf("rejected writes were stored: %#v", history)
	}

	for _, test := range []struct {
		name        string
		contentType string
		content     map[string]any
	}{
		{name: "checkpoint", contentType: "checkpoint", content: map[string]any{"id": "cp-1", "title": "review this"}},
		{name: "handoff", contentType: "handoff", content: map[string]any{"title": "delegated", "message": "context"}},
		{name: "team", contentType: "team", content: map[string]any{"team": "red", "text": "hello"}},
		{name: "swarm", contentType: "swarm", content: map[string]any{"content": "work on this"}},
	} {
		t.Run("accepts_valid_"+test.name, func(t *testing.T) {
			if _, err := client.Send(t.Context(), space.ID, protocols.SendMessage{ContentType: test.contentType, Content: test.content}); err != nil {
				t.Fatalf("valid %s was refused: %v", test.contentType, err)
			}
		})
	}

	// No content type: ordinary collaboration text, not a protocol message.
	if _, err := client.Send(t.Context(), space.ID, protocols.SendMessage{Content: map[string]any{"text": "plain note"}}); err != nil {
		t.Fatalf("plain message was refused: %v", err)
	}
	// A content type with no embedded schema stays ordinary text as well.
	if _, err := client.Send(t.Context(), space.ID, protocols.SendMessage{ContentType: "review-note", Content: map[string]any{"anything": true}}); err != nil {
		t.Fatalf("message without an embedded schema was refused: %v", err)
	}
	history, err = client.ReadPublic(t.Context(), space.ID, protocols.ReadOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 6 {
		t.Fatalf("stored messages = %d, want the four valid protocol messages and two plain notes: %#v", len(history), history)
	}
}

// A schema that exists but cannot be compiled is a server fault, not "no
// schema". It must refuse the write (500) instead of letting the malformed
// body through. Only a genuinely missing embedded schema is pass-through.
func TestSchemaCompileFailureFailsClosed(t *testing.T) {
	original := readIOSchema
	readIOSchema = func(name string) (map[string]any, error) {
		if name == "broken-protocol" {
			return map[string]any{"type": "not-a-valid-json-schema-type"}, nil
		}
		return original(name)
	}
	t.Cleanup(func() { readIOSchema = original })

	if schema, err := compiledIOSchema("checkpoint"); err != nil || schema == nil {
		t.Fatalf("embedded checkpoint schema = %v, %v; want compiled schema", schema, err)
	}
	if schema, err := compiledIOSchema("no-such-embedded-schema"); err != nil || schema != nil {
		t.Fatalf("missing schema = %v, %v; want nil, nil (ordinary text)", schema, err)
	}
	if schema, err := compiledIOSchema("broken-protocol"); err == nil || schema != nil {
		t.Fatalf("broken schema = %v, %v; want a compile error", schema, err)
	}

	resource := New(Config{AccessKey: "schemap-fail-key"})
	if err := resource.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resource.Close(context.Background()) }()
	server := httptest.NewServer(resource.Server.Handler())
	defer server.Close()
	client, err := ioaclient.NewClient(strings.Replace(server.URL, "http://", "http://schemap-fail-key@", 1), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureRegistered(t.Context(), "sender", "", nil); err != nil {
		t.Fatal(err)
	}
	space, err := client.Space(t.Context(), "schema-failure", "schema-failure")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Send(t.Context(), space.ID, protocols.SendMessage{ContentType: "broken-protocol", Content: map[string]any{"id": "x"}}); err == nil {
		t.Fatal("a write whose schema failed to compile was accepted")
	} else {
		var protocolErr *protocols.Error
		if !errors.As(err, &protocolErr) || protocolErr.Status != http.StatusInternalServerError {
			t.Fatalf("schema compile failure error = %v, want a 500 protocol error", err)
		}
	}
	history, err := client.ReadPublic(t.Context(), space.ID, protocols.ReadOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 0 {
		t.Fatalf("write with an uncompilable schema was stored: %#v", history)
	}
}
