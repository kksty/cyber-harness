package service

import (
	"context"
	"fmt"
	operationpb "github.com/chainreactors/cyber/aop/operation"
	"github.com/chainreactors/cyber/exts/guardrail"
	"github.com/chainreactors/cyber/exts/jev"
	"google.golang.org/protobuf/types/known/timestamppb"
	"log/slog"

	aop "github.com/chainreactors/cyber/aop"
	filepb "github.com/chainreactors/cyber/aop/file"
	ptypb "github.com/chainreactors/cyber/aop/pty"
	toolpb "github.com/chainreactors/cyber/aop/tool"
	types "github.com/chainreactors/cyber/core/types"
	"github.com/chainreactors/cyber/pkg/output"
	managementapi "github.com/chainreactors/cyber/pkg/web/api"
	protobuf "google.golang.org/protobuf/proto"
)

func namespaceMessage[T protobuf.Message](message protobuf.Message) (T, error) {
	value, ok := message.(T)
	if !ok {
		var zero T
		return zero, fmt.Errorf("unexpected namespace message %T", message)
	}
	return value, nil
}

func (p *AgentPool) registerAgentNamespaces(mux *aop.NamespaceMux, agent *remoteAgent) error {
	if err := mux.Register(&jev.ProtocolMessage{}, func(_ context.Context, envelope *aop.Envelope, message protobuf.Message, _ aop.SendFunc) error {
		value, err := namespaceMessage[*jev.ProtocolMessage](message)
		if err != nil {
			return err
		}
		if value.GetLibrary() == nil && value.GetIdle() == nil {
			return fmt.Errorf("unsupported JEV reply")
		}
		agent.finishTask(envelope.ReplyTo, protobuf.CloneOf(value))
		return nil
	}); err != nil {
		return err
	}
	if err := mux.Register(&guardrail.ProtocolMessage{}, func(_ context.Context, envelope *aop.Envelope, message protobuf.Message, _ aop.SendFunc) error {
		value, err := namespaceMessage[*guardrail.ProtocolMessage](message)
		if err != nil {
			return err
		}
		if value.GetPendingResult() == nil && value.GetResolved() == nil {
			return fmt.Errorf("unsupported guardrail reply")
		}
		agent.finishTask(envelope.ReplyTo, protobuf.CloneOf(value))
		return nil
	}); err != nil {
		return err
	}
	if err := mux.Register(&aop.ProtocolMessage{}, func(_ context.Context, envelope *aop.Envelope, message protobuf.Message, _ aop.SendFunc) error {
		value, err := namespaceMessage[*aop.ProtocolMessage](message)
		if err != nil {
			return err
		}
		p.handleAgentCoreMessage(agent, envelope, value)
		return nil
	}); err != nil {
		return err
	}
	if err := mux.Register(&types.CommandProtocolMessage{}, func(_ context.Context, envelope *aop.Envelope, message protobuf.Message, _ aop.SendFunc) error {
		value, err := namespaceMessage[*types.CommandProtocolMessage](message)
		if err != nil {
			return err
		}
		p.handleAgentCommandMessage(agent, envelope, value)
		return nil
	}); err != nil {
		return err
	}
	if err := mux.Register(&filepb.ProtocolMessage{}, func(_ context.Context, envelope *aop.Envelope, message protobuf.Message, _ aop.SendFunc) error {
		value, err := namespaceMessage[*filepb.ProtocolMessage](message)
		if err != nil {
			return err
		}
		p.handleAgentFileMessage(agent, envelope, value)
		return nil
	}); err != nil {
		return err
	}
	if err := mux.Register(&types.ReloadProtocolMessage{}, func(_ context.Context, _ *aop.Envelope, message protobuf.Message, _ aop.SendFunc) error {
		value, err := namespaceMessage[*types.ReloadProtocolMessage](message)
		if err != nil {
			return err
		}
		p.handleAgentReloadMessage(agent, value)
		return nil
	}); err != nil {
		return err
	}
	if err := mux.Register(&ptypb.ProtocolMessage{}, func(_ context.Context, _ *aop.Envelope, message protobuf.Message, _ aop.SendFunc) error {
		value, err := namespaceMessage[*ptypb.ProtocolMessage](message)
		if err != nil {
			return err
		}
		p.forwardPTYMessage(value)
		return nil
	}); err != nil {
		return err
	}
	if err := mux.Register(&toolpb.ProtocolMessage{}, func(_ context.Context, envelope *aop.Envelope, message protobuf.Message, _ aop.SendFunc) error {
		value, err := namespaceMessage[*toolpb.ProtocolMessage](message)
		if err != nil {
			return err
		}
		if progress := value.GetProgress(); progress != nil {
			p.handleToolProgress(envelope.ReplyTo, progress)
		}
		return nil
	}); err != nil {
		return err
	}
	return nil
}

func (p *AgentPool) handleAgentCoreMessage(agent *remoteAgent, envelope *aop.Envelope, value *aop.ProtocolMessage) {
	if agent == nil || envelope == nil || value == nil {
		return
	}
	correlationID := envelope.ReplyTo
	switch payload := value.Message.(type) {
	case *aop.ProtocolMessage_AgentStatus:
		status := payload.AgentStatus
		if status == nil {
			return
		}
		agent.mu.Lock()
		agent.status = protobuf.CloneOf(status)
		agent.mu.Unlock()

	case *aop.ProtocolMessage_AgentStats:
		agent.mu.Lock()
		if payload.AgentStats == nil {
			agent.stats = &aop.AgentStats{}
		} else {
			agent.stats = protobuf.CloneOf(payload.AgentStats)
		}
		agent.mu.Unlock()

	case *aop.ProtocolMessage_OpenSessionResponse:
		response := payload.OpenSessionResponse
		if accepted := response.GetAccepted(); accepted != nil {
			agent.mu.Lock()
			agent.openSessions[accepted.Id] = struct{}{}
			agent.mu.Unlock()
		}
		agent.finishTask(correlationID, protobuf.CloneOf(response))

	case *aop.ProtocolMessage_CloseSessionResponse:
		response := payload.CloseSessionResponse
		if accepted := response.GetAccepted(); accepted != nil {
			agent.mu.Lock()
			delete(agent.openSessions, accepted.Id)
			agent.mu.Unlock()
		}
		agent.finishTask(correlationID, protobuf.CloneOf(response))

	case *aop.ProtocolMessage_RunTurnResponse:
		if rejected := payload.RunTurnResponse.GetRejected(); rejected != nil {
			agent.finishTask(correlationID, protobuf.CloneOf(payload.RunTurnResponse))
		}

	case *aop.ProtocolMessage_CancelTurnResponse:
		agent.finishTask(correlationID, protobuf.CloneOf(payload.CancelTurnResponse))

	case *aop.ProtocolMessage_Event:
		p.forwardAOPFrame(agent, correlationID, payload.Event)

	case *aop.ProtocolMessage_ProtocolError:
		if payload.ProtocolError != nil {
			agent.finishTask(correlationID, protobuf.CloneOf(payload.ProtocolError))
		}
	}
}

func (p *AgentPool) handleAgentCommandMessage(agent *remoteAgent, envelope *aop.Envelope, value *types.CommandProtocolMessage) {
	if agent == nil || envelope == nil || value == nil {
		return
	}
	if catalog := value.GetCatalog(); catalog != nil {
		agent.mu.Lock()
		agent.commandsMenu = cloneCommandSpecs(catalog.Commands)
		agent.mu.Unlock()
		return
	}
	if result := value.GetResult(); result != nil {
		agent.finishTask(envelope.ReplyTo, protobuf.CloneOf(result))
	}
}

func (p *AgentPool) handleAgentFileMessage(agent *remoteAgent, envelope *aop.Envelope, value *filepb.ProtocolMessage) {
	if agent == nil || envelope == nil || value == nil {
		return
	}
	if result := value.GetResult(); result != nil {
		agent.finishTask(envelope.ReplyTo, protobuf.CloneOf(result))
	}
}

func (p *AgentPool) handleAgentReloadMessage(agent *remoteAgent, value *types.ReloadProtocolMessage) {
	if agent == nil || value == nil {
		return
	}
	result := value.GetResult()
	if result == nil {
		return
	}
	agent.mu.Lock()
	if agent.status == nil {
		agent.status = &aop.AgentStatus{}
	}
	if result.Ok {
		agent.status.Provider = result.Provider
		agent.status.Model = result.Model
		agent.status.ConfigError = ""
	} else {
		agent.status.ConfigError = result.Error
	}
	agent.mu.Unlock()
}

func (p *AgentPool) forwardAOPFrame(agent *remoteAgent, correlationID string, event *aop.Event) {
	if event == nil || event.Payload == nil {
		return
	}
	// A subagent publishes on the same node connection as its parent, but with
	// its own session and turn ids. Resolve the structured parent link first:
	// the root task lookup below cannot see a child turn, and treating the
	// child id as a session would either drop the event or archive it on a
	// timeline nobody watches.
	ownerID := ""
	child := false
	parentCall := ""
	if p.sessions != nil && event.SessionId != "" {
		if resolved, ok := p.resolveChildRoute(agent, event); ok {
			ownerID, child, parentCall = resolved.Timeline, true, resolved.ParentToolCallID
		} else {
			lookup := correlationID
			if event.TurnId != "" {
				lookup = event.TurnId
			}
			sessionID, ok := p.sessions.TaskSession(lookup)
			if !ok {
				switch event.Payload.(type) {
				case *aop.Event_SessionStarted, *aop.Event_SessionEnded:
					sessionID = event.SessionId
				default:
					// Session commands emit durable AOP messages without a turn ID:
					// they belong to the Runtime session, not to an LLM turn. The
					// agent connection also sends those events without reply_to, so
					// task correlation cannot resolve them. Accept the event only
					// when this exact agent has the Runtime session open; this keeps
					// standalone scan telemetry from leaking into chat history.
					if agent.sessionOpen(event.SessionId) {
						sessionID = event.SessionId
					} else {
						sessionID = ""
					}
				}
			}
			ownerID = sessionID
			child = ownerID != "" && event.SessionId != "" && event.SessionId != ownerID
		}
		if ownerID != "" {
			if child {
				p.sessions.BroadcastChildAOPEvent(ownerID, parentCall, event)
			} else {
				p.sessions.BroadcastAOPEvent(ownerID, event)
			}
		}
	}
	if extension := event.GetExtension(); extension != nil && p.store != nil && (extension.MessageIs(new(toolpb.Artifact)) || extension.MessageIs(new(toolpb.Loot))) {
		if err := p.store.archiveArtifactEvents(context.Background(), []*aop.Event{event}); err != nil {
			message := fmt.Sprintf("result archive failed: %v", err)
			slog.Error(message, "event_id", event.Id, "session_id", event.SessionId)
			taskID := correlationID
			ref := new(operationpb.Ref)
			if found, err := aop.FindTypedExtension(event, ref); found && err == nil && ref.CallId != "" {
				taskID = ref.CallId
			}
			// Keep the task busy until its real terminal; archival failure does
			// not mean the node has stopped executing.
			agent.mu.Lock()
			for _, id := range []string{taskID, correlationID, event.TurnId} {
				if _, pending := agent.tasks[id]; pending {
					if agent.archiveErrors == nil {
						agent.archiveErrors = make(map[string]string)
					}
					agent.archiveErrors[id] = message
					break
				}
			}
			agent.mu.Unlock()
			if p.sessions != nil {
				timeline := ownerID
				if timeline == "" {
					timeline = event.SessionId
				}
				failure := &aop.Event{Id: generateID(), SessionId: event.SessionId, TurnId: event.TurnId, Emitter: "cyber.web", EmittedAt: timestamppb.Now(), Payload: &aop.Event_Error{Error: &aop.ProtocolError{Code: "RESULT_ARCHIVE_FAILED", Message: message}}}
				if child {
					p.sessions.BroadcastChildAOPEvent(timeline, parentCall, failure)
				} else {
					p.sessions.BroadcastAOPEvent(timeline, failure)
				}
			}
		}
	}
	if child {
		// A child terminal is not the parent's terminal: converging the parent
		// task here would end the root turn before the child reports its usage.
		return
	}
	switch event.Payload.(type) {
	case *aop.Event_TurnEnded:
		// Runtime already published the terminal error; release without a second terminal.
		agent.finishTask(event.TurnId, nil)
	case *aop.Event_ToolResult:
		agent.convergeOnToolResult(correlationID, event)
	}
}

// resolveChildRoute maps one event to the parent timeline it belongs to. A
// child announces itself through SessionStarted's structured parent session and
// parent tool call; later events only carry the child session id, so the route
// is read back from the archived SessionStarted row. The node, parent session
// and spawning call are all checked; when the chain is incomplete this returns
// false and the event keeps whatever resolution the root path can give (an
// unverifiable link is an observation gap, not a guessed parent).
func (p *AgentPool) resolveChildRoute(agent *remoteAgent, event *aop.Event) (aopEventRoute, bool) {
	if agent == nil || event == nil || event.SessionId == "" {
		return aopEventRoute{}, false
	}
	if started := event.GetSessionStarted(); started != nil && started.GetParentSessionId() != "" {
		// A continuation opened by /resume or /compact names its parent session
		// but has no spawning tool call. It is a new durable session in its own
		// right, not a subagent: register it so a turn can target it, and keep
		// its events on its own timeline.
		if started.GetParentToolCallId() == "" {
			p.ensureContinuationSession(agent, event)
			return aopEventRoute{}, false
		}
		route := aopEventRoute{
			Timeline: started.GetParentSessionId(), Origin: event.SessionId,
			ParentToolCallID: started.GetParentToolCallId(),
		}
		if route.Timeline == route.Origin {
			return aopEventRoute{}, false
		}
		if p.store != nil {
			parent, err := p.store.GetSession(context.Background(), route.Timeline)
			if err != nil || parent.GetSession().GetNodeId() == "" || parent.GetSession().GetNodeId() != agent.NodeID() {
				return aopEventRoute{}, false
			}
		}
		return route, true
	}
	if p.store == nil {
		return aopEventRoute{}, false
	}
	route, ok, err := p.store.ChildSessionRoute(context.Background(), agent.NodeID(), event.SessionId)
	if err != nil {
		slog.Error("resolve child session route", "child_session", event.SessionId, "error", err)
		return aopEventRoute{}, false
	}
	return route, ok
}

func (p *AgentPool) handleToolProgress(operationID string, value *toolpb.Progress) {
	if value == nil || p.hub == nil {
		return
	}
	if value.CallId != "" {
		operationID = value.CallId
	}
	if operationID == "" {
		return
	}
	line := output.StripANSI(value.Text)
	if line != "" {
		p.hub.BroadcastScan(managementapi.ScanProgressEvent(operationID, line), false)
	}
}

func (p *AgentPool) forwardPTYMessage(message *ptypb.ProtocolMessage) {
	streamID := ptypb.StreamID(message)
	if streamID == "" {
		return
	}
	p.ptyMu.RLock()
	ch := p.ptySubs[streamID]
	if ch != nil {
		select {
		case ch <- message:
		default:
			p.ptyDrops.Add(1)
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- message:
			default:
				p.ptyDrops.Add(1)
			}
		}
	}
	p.ptyMu.RUnlock()
}

// ensureContinuationSession registers a /resume or /compact continuation. Its
// SessionStarted names the old session as parent but has no parent tool call;
// without a record the hub would reject every turn addressed to the new id.
func (p *AgentPool) ensureContinuationSession(agent *remoteAgent, event *aop.Event) {
	if p == nil || p.store == nil || agent == nil || event == nil || event.GetSessionId() == "" {
		return
	}
	ctx := context.Background()
	if _, err := p.store.GetSession(ctx, event.GetSessionId()); err == nil {
		return
	}
	now := timestamppb.Now()
	_ = p.store.CreateSession(ctx, &types.SessionRecord{
		Session:   &aop.Session{Id: event.GetSessionId(), State: managementapi.SessionStateOpen, NodeId: agent.NodeID()},
		AgentName: agent.Name(),
		CreatedAt: now,
		UpdatedAt: now,
	})
}
