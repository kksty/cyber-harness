// Package server implements the owned IOA service independently of its host.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	ioaskills "github.com/chainreactors/ioa/skills"
	"github.com/chainreactors/ioa/protocols"
	ioaserver "github.com/chainreactors/ioa/server"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

type Config struct {
	AccessKey string
	Database  string
	// MCP enables the standalone server's additional MCP route. Web mounts
	// retain their existing REST/SSE surface unless explicitly selected.
	MCP bool
}

type Resource struct {
	Server    *Server
	config    Config
	store     *ioaserver.SQLiteStore
	closeOnce sync.Once
	closeErr  error
}

// Server publishes business operations. Only Resource can start or close it.
type Server struct {
	mu       sync.Mutex
	service  *ioaserver.Service
	handler  http.Handler
	key      string
	lifetime context.Context
	cancel   context.CancelFunc
	stopping bool
	active   int
	done     chan struct{}
}

func New(config Config) *Resource {
	return &Resource{config: config, Server: &Server{done: make(chan struct{})}}
}

func (r *Resource) Start(ctx context.Context) error {
	s := r.Server
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return fmt.Errorf("IOA server is closed")
	}
	if s.service != nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	database := r.config.Database
	if database == "" {
		database = ":memory:"
	}
	store, err := ioaserver.NewSQLiteStore(database)
	if err != nil {
		return err
	}
	r.store = store
	key := r.config.AccessKey
	if key == "" {
		key = protocols.NewToken()
	}
	service := ioaserver.NewService(store, key)
	handler := ioaserver.AuthMiddleware(service)(ioaserver.NewHandler(service))
	if r.config.MCP {
		handler = ioaserver.NewHTTPHandler(service)
	}
	s.service, s.handler, s.key = service, handler, key
	s.lifetime, s.cancel = context.WithCancel(context.Background())
	return ctx.Err()
}

func (s *Server) Handler() http.Handler { return s }

func (s *Server) AccessKey() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.key
}

func (s *Server) admit(ctx context.Context) (context.Context, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.service == nil || s.stopping {
		return nil, nil, fmt.Errorf("IOA server is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	s.active++
	call, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.lifetime, cancel)
	return call, func() {
		stop()
		cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.active--
		if s.stopping && s.active == 0 {
			close(s.done)
		}
	}, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// One write path serves both `ioa send` and the console bridge: validate the
	// protocol body here, before the store accepts it. An invalid checkpoint or
	// handoff used to be stored and only fail (or be ignored) at the next
	// consumer; a write is the cheapest place to refuse it.
	if err := s.validateWrite(r); err != nil {
		writeIOAError(w, err)
		return
	}
	ctx, release, err := s.admit(r.Context())
	if err != nil {
		http.Error(w, "IOA server is unavailable", http.StatusServiceUnavailable)
		return
	}
	defer release()
	s.handler.ServeHTTP(w, r.WithContext(ctx))
}

// maxMessageBody bounds the validation read. IOA message content is protocol
// JSON (checkpoint/handoff bodies), never file bytes, so this is generous.
const maxMessageBody = 16 << 20

// validateWrite validates a message-body write against the IOA skill's embedded
// content schema. The schemas at `ioa://skills/<name>/schema.json` are the
// canonical wire definitions for checkpoint/handoff/swarm/team; a content type
// without an embedded schema is ordinary collaboration text (or a reviewer
// reply) and is passed through untouched.
func (s *Server) validateWrite(r *http.Request) error {
	if r.Method != http.MethodPost || !strings.HasSuffix(strings.TrimRight(r.URL.Path, "/"), "/messages") {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxMessageBody+1))
	if err != nil {
		return protocols.ProtocolError(http.StatusBadRequest, "read message body: %s", err)
	}
	if len(raw) > maxMessageBody {
		return protocols.ProtocolError(http.StatusRequestEntityTooLarge, "message body exceeds %d bytes", maxMessageBody)
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var body protocols.SendMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return protocols.ProtocolError(http.StatusBadRequest, "invalid json: %s", err)
	}
	contentType := strings.TrimSpace(body.ContentType)
	if contentType == "" {
		return nil
	}
	compiled, ok := compiledIOSchema(contentType)
	if !ok {
		return nil
	}
	if err := compiled.Validate(body.Content); err != nil {
		return protocols.ProtocolError(http.StatusUnprocessableEntity, "content does not match the %s protocol: %s", contentType, err)
	}
	return nil
}

// compiledIOSchema resolves the ioa module's embedded schema for one content
// type. Compilation is cached: the schemas are static, the write path is hot.
var ioSchemas sync.Map // content type -> *jsonschema.Schema

func compiledIOSchema(contentType string) (*jsonschema.Schema, bool) {
	if cached, ok := ioSchemas.Load(contentType); ok {
		schema, _ := cached.(*jsonschema.Schema)
		return schema, schema != nil
	}
	raw, err := ioaskills.ReadSchema(contentType)
	if err != nil {
		return nil, false
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, false
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, false
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("schema.json", value); err != nil {
		return nil, false
	}
	schema, err := compiler.Compile("schema.json")
	if err != nil {
		return nil, false
	}
	ioSchemas.Store(contentType, schema)
	return schema, true
}

// writeIOAError matches the external server's error shape so a client sees the
// same `{"detail": ...}` body whether the refusal came from validation or from
// the store.
func writeIOAError(w http.ResponseWriter, err error) {
	status, detail := http.StatusBadRequest, err.Error()
	if protocol, ok := err.(*protocols.Error); ok {
		status, detail = protocol.Status, protocol.Detail
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(protocols.ErrorResponse{Detail: detail})
}

func (s *Server) RegisterIdentity(ctx context.Context, registration protocols.AuthRegister) (protocols.AuthResponse, error) {
	call, release, err := s.admit(ctx)
	if err != nil {
		return protocols.AuthResponse{}, err
	}
	defer release()
	return s.service.AuthRegister(call, registration)
}

func (r *Resource) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s := r.Server
	s.mu.Lock()
	if !s.stopping {
		s.stopping = true
		if s.cancel != nil {
			s.cancel()
		}
		if s.active == 0 {
			close(s.done)
		}
	}
	s.mu.Unlock()
	select {
	case <-s.done:
	default:
		select {
		case <-s.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.closeOnce.Do(func() {
		if r.store != nil {
			r.closeErr = r.store.Close()
		}
	})
	return r.closeErr
}
