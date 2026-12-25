package agent

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/chainreactors/cyber/agent/hooks"
	"github.com/chainreactors/cyber/agent/inbox"
	"github.com/chainreactors/cyber/agent/prompt"
	"github.com/chainreactors/cyber/agent/provider"
	aop "github.com/chainreactors/cyber/aop"
	coreevents "github.com/chainreactors/cyber/core/events"
	corehooks "github.com/chainreactors/cyber/core/hooks"
	"github.com/chainreactors/cyber/core/telemetry"
	coretool "github.com/chainreactors/cyber/core/tool"
	types "github.com/chainreactors/cyber/core/types"
)

type TransformContextFunc func([]*aop.Message) []*aop.Message

// Loop is the replaceable reasoning algorithm used by an Agent. Config is the
// Agent's actual run snapshot; implementations return the canonical Result.
// A nil Loop disables reasoning and never falls back to StandardLoop.
type Loop interface {
	Run(context.Context, Config) (*Result, error)
}

// NoLoop is the reasoning algorithm of a profile that selects sessions without
// selecting reasoning. It exists so that "no loop" is a value a consumer can
// borrow like any other, instead of a nil every consumer has to test for --
// the same reason a host that routes nothing still publishes an endpoint.
func NoLoop() Loop { return noLoop{} }

type noLoop struct{}

func (noLoop) Run(context.Context, Config) (*Result, error) {
	return nil, fmt.Errorf("agent loop is not configured")
}

// SystemPromptFunc resolves the system prompt once at the start of a run.
type SystemPromptFunc func(context.Context, *Config) (string, error)

type CompactionSettings struct {
	ReserveTokens    int
	KeepRecentTokens int
}

type Config struct {
	Loop             Loop
	Provider         provider.Provider
	Tools            coretool.Executor
	Model            string
	SystemPrompt     string
	SystemPromptFn   SystemPromptFunc
	PromptResolver   prompt.Resolver
	Messages         []*aop.Message
	MaxTokens        int
	ContextWindow    int
	Compaction       CompactionSettings
	Temperature      *float64
	Stream           bool
	MaxRetries       int // Zero selects the default; a negative value disables retries.
	TokenBudget      int
	Logger           telemetry.Logger
	TransformContext TransformContextFunc
	Bus              aop.EventPublisher
	// Hooks is the typed extension registry shared by a runtime and its derived
	// agents. Nil means no handlers and keeps the dispatch fast path allocation-free.
	Hooks         *corehooks.Registry
	MaxTurns      int
	LoopScheduler *LoopScheduler
	Inbox         inbox.Inbox
	// Lifetime bounds derived work independently of one tool invocation.
	Lifetime         context.Context
	Expander         *inbox.Expander
	MaxResultSize    int
	MaxParallelTools int
	CacheRetention   provider.CacheRetention
	SessionID        string
	// ModelSessionID identifies the logical conversation across physical
	// session rotations (compaction/resume). Event attribution uses SessionID.
	ModelSessionID   string
	TurnID           string
	ParentSessionID  string
	ParentToolCallID string
	Delegation       *types.DelegationDetail
	// WorkDir is the per-session workspace the file and shell tools resolve
	// relative paths against. Empty keeps each tool's own default (the agent
	// process directory). A control plane that runs one case directory per
	// session sets it on the session, not on the whole agent.
	WorkDir string
	// AgentName tags emitted AOP events; the composition root sets it.
	AgentName string
	// MessageCounter seeds message_id allocation ("m-<n>") when a session is
	// restored; Result.MessageCounter carries the final value for saving.
	MessageCounter int64
	// CaptureProviderFrames emits exact provider request/response bytes as AOP
	// ProviderFrame events. Disabled by default because payloads may be sensitive.
	CaptureProviderFrames bool

	emitter *aopEmitter
}

// Builder methods — each returns a modified copy (Config is a value type).

func (c Config) WithProvider(p provider.Provider) Config { c.Provider = p; return c }
func (c Config) WithLoop(loop Loop) Config               { c.Loop = loop; return c }
func (c Config) WithTools(t coretool.Executor) Config    { c.Tools = t; return c }
func (c Config) WithModel(m string) Config               { c.Model = m; return c }
func (c Config) WithSystemPrompt(s string) Config {
	c.SystemPrompt, c.SystemPromptFn = s, nil
	return c
}
func (c Config) WithSystemPromptFunc(fn SystemPromptFunc) Config {
	c.SystemPrompt, c.SystemPromptFn = "", fn
	return c
}
func (c Config) WithMessages(msgs []*aop.Message) Config { c.Messages = msgs; return c }
func (c Config) WithStream(s bool) Config                { c.Stream = s; return c }
func (c Config) WithInbox(ib inbox.Inbox) Config         { c.Inbox = ib; return c }
func (c Config) WithLogger(l telemetry.Logger) Config    { c.Logger = l; return c }
func (c Config) WithBus(b aop.EventPublisher) Config     { c.Bus = b; return c }
func (c Config) WithMaxTokens(n int) Config              { c.MaxTokens = n; return c }
func (c Config) WithContextWindow(n int) Config          { c.ContextWindow = n; return c }
func (c Config) WithTemperature(t float64) Config        { c.Temperature = &t; return c }
func (c Config) WithMaxRetries(n int) Config             { c.MaxRetries = n; return c }
func (c Config) WithTokenBudget(n int) Config            { c.TokenBudget = n; return c }
func (c Config) WithExpander(e *inbox.Expander) Config   { c.Expander = e; return c }
func (c Config) WithTransformContext(fn TransformContextFunc) Config {
	c.TransformContext = fn
	return c
}
func (c Config) WithCacheRetention(r provider.CacheRetention) Config { c.CacheRetention = r; return c }
func (c Config) WithSessionID(id string) Config                      { c.SessionID = id; return c }
func (c Config) WithTurnID(id string) Config                         { c.TurnID = id; return c }
func (c Config) WithAgentName(name string) Config                    { c.AgentName = name; return c }
func (c Config) WithHooks(r *corehooks.Registry) Config              { c.Hooks = r; return c }
func (c Config) WithLoopScheduler(s *LoopScheduler) Config {
	c.LoopScheduler = s
	return c
}

func (c Config) init() Config {
	if c.Logger == nil {
		c.Logger = telemetry.NopLogger()
	}
	if c.MaxRetries == 0 {
		c.MaxRetries = DefaultMaxRetries
	}
	if c.MaxTokens <= 0 {
		c.MaxTokens = DefaultMaxTokens
	}
	if c.ContextWindow <= 0 {
		c.ContextWindow = ModelContextWindow(c.Model)
	}
	if c.Compaction.ReserveTokens <= 0 {
		c.Compaction.ReserveTokens = DefaultCompactionReserve
	}
	if c.Compaction.KeepRecentTokens <= 0 {
		c.Compaction.KeepRecentTokens = DefaultKeepRecentTokens
	}
	if c.MaxResultSize <= 0 {
		c.MaxResultSize = DefaultMaxResultSize
	}
	if c.MaxParallelTools <= 0 {
		c.MaxParallelTools = DefaultMaxParallelTools
	}
	if c.SessionID == "" {
		c.SessionID = randomID()
	}
	if c.ModelSessionID == "" {
		c.ModelSessionID = c.SessionID
	}
	if c.Tools == nil {
		c.Tools = coretool.EmptyExecutor()
	}
	if c.Inbox == nil {
		c.Inbox = inbox.NewBuffered(SubInboxCapacity)
	}
	if c.Bus == nil {
		c.Bus = coreevents.New()
	}
	if c.emitter == nil {
		c.emitter = newAOPEmitter(c.Bus, c.AgentName, c.SessionID, c.ParentSessionID, c.ParentToolCallID, c.Delegation, c.MessageCounter)
	}
	return c
}

func randomID() string {
	b := make([]byte, 8)
	_, _ = crand.Read(b)
	return hex.EncodeToString(b)
}

// NewAgent creates an Agent with exactly the configured Loop. A nil Loop keeps
// state and tools usable while Run reports that reasoning is unavailable.
func NewAgent(cfg Config) *Agent {
	cfg = cfg.init()
	return &Agent{
		Cfg: cfg,
		state: State{
			Tools: cfg.Tools,
		},
	}
}

type Result struct {
	Output      string
	NewMessages []*aop.Message
	Messages    []*aop.Message
	Turns       int
	TotalUsage  *aop.TokenUsage
	// TurnUsages holds per-turn usage; the turn number is the slice index + 1.
	TurnUsages     []*aop.TokenUsage
	ContextTokens  int
	Stop           hooks.StopReason
	Err            error
	MessageCounter int64
}

type State struct {
	Messages     []*aop.Message
	Tools        coretool.Executor
	ErrorMessage string
	LastError    error
}

// MergeTokenUsage accumulates the counters of next into total and returns the
// result. A nil next leaves total untouched, so "usage was not reported" stays
// distinguishable from zero.
//
// Input/output/total and every additive Detail counter are summed. Two Detail
// entries are not counters: context_window is the resolved model window (the
// latest non-zero value wins instead of being added per call), and
// context_tokens is the last request's occupancy, which lives in
// Result.ContextTokens and is never added to the Detail sum. Every other Detail
// key is treated as a counter, including keys this package does not know: a
// provider-specific accounting field must survive a merge instead of being
// dropped by a caller that only copies a fixed allow-list.
func MergeTokenUsage(total, next *aop.TokenUsage) *aop.TokenUsage {
	if next == nil {
		return total
	}
	if total == nil {
		total = &aop.TokenUsage{}
	}
	total.InputTokens += next.InputTokens
	total.OutputTokens += next.OutputTokens
	total.TotalTokens += next.TotalTokens
	if next.Model != "" {
		total.Model = next.Model
	}
	if len(next.Detail) == 0 {
		return total
	}
	if total.Detail == nil {
		total.Detail = make(map[string]uint64, len(next.Detail))
	}
	for key, value := range next.Detail {
		switch key {
		case "context_tokens":
			// Per-request occupancy, tracked in Result.ContextTokens.
		case "context_window":
			if value > 0 {
				total.Detail[key] = value
			}
		default:
			total.Detail[key] += value
		}
	}
	return total
}
