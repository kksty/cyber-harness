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
// does not match its skill schema (checkpoint requires `id`) used to reach the
// store: the next consumer saw a malformed checkpoint instead of a refused
// write. Validation reads the same embedded `ioa://skills/<name>/schema.json`
// the client documents; plain collaboration text without a content type stays
// untouched.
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

	invalid := map[string]any{"title": "checkpoint without the required id"}
	if _, err := client.Send(t.Context(), space.ID, protocols.SendMessage{ContentType: "checkpoint", Content: invalid}); err == nil {
		t.Fatal("malformed checkpoint was stored: want a 422 from the write path")
	} else if !strings.Contains(err.Error(), "checkpoint") {
		t.Fatalf("refusal does not name the protocol: %v", err)
	}

	valid := map[string]any{"id": "cp-1", "title": "review this"}
	if _, err := client.Send(t.Context(), space.ID, protocols.SendMessage{ContentType: "checkpoint", Content: valid}); err != nil {
		t.Fatalf("valid checkpoint was refused: %v", err)
	}

	// No content type: ordinary collaboration text, not a protocol message.
	if _, err := client.Send(t.Context(), space.ID, protocols.SendMessage{Content: map[string]any{"text": "plain note"}}); err != nil {
		t.Fatalf("plain message was refused: %v", err)
	}
}