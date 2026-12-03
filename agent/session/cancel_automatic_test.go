package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/chainreactors/cyber/agent"
	agenthooks "github.com/chainreactors/cyber/agent/hooks"
	"github.com/chainreactors/cyber/agent/inbox"
	aop "github.com/chainreactors/cyber/aop"
)

// A watchdog cancel may name a turn the runtime already ended. The cancel must
// still stop the session's automatic continuation, otherwise the runtime keeps
// starting turns the control plane cannot see.
func TestCancelAfterTurnEndedStopsAutomaticContinuation(t *testing.T) {
	provider := &runtimeSemanticProvider{}
	rt := newBareRuntime(t, nil, provider)
	conversation, err := rt.OpenSession(t.Context(), SessionOptions{ID: "session-1"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := conversation.Run(t.Context(), RunInput{TurnID: "turn-done", Message: agent.TextInput("done")})
	if err != nil {
		t.Fatal(err)
	}
	<-run.done
	if _, err := run.Wait(); err != nil {
		t.Fatalf("turn = %v", err)
	}

	started := make(chan string, 4)
	rt.Observe(func(event *aop.Event) {
		if event.SessionId == "session-1" && event.GetTurnStarted() != nil {
			started <- event.TurnId
		}
	})
	if err := rt.CancelSessionRun("session-1", "turn-done"); err == nil {
		t.Fatal("cancel of an ended turn reported success; the caller must still see NOT_FOUND")
	}
	if err := rt.Deliver(t.Context(), inbox.NewSystemMessage("automatic work")); err != nil {
		t.Fatal(err)
	}
	select {
	case turn := <-started:
		t.Fatalf("automatic turn %q started after cancel", turn)
	case <-time.After(150 * time.Millisecond):
	}
	if provider.callCount() != 1 {
		t.Fatalf("provider calls = %d, want 1", provider.callCount())
	}
}

// An explicit turn lifts the stop; the next asynchronous input may continue
// automatically again.
func TestExplicitRunAfterCancelResumesAutomaticContinuation(t *testing.T) {
	provider := &runtimeSemanticProvider{}
	rt := newBareRuntime(t, nil, provider)
	conversation, err := rt.OpenSession(t.Context(), SessionOptions{ID: "session-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.CancelSessionRun("session-1", "turn-gone"); err == nil {
		t.Fatal("cancel without an active turn reported success")
	}
	run, err := conversation.Run(t.Context(), RunInput{TurnID: "turn-explicit", Message: agent.TextInput("resume")})
	if err != nil {
		t.Fatal(err)
	}
	<-run.done
	if _, err := run.Wait(); err != nil {
		t.Fatalf("explicit turn = %v", err)
	}

	ended := make(chan *aop.Event, 1)
	rt.Observe(func(event *aop.Event) {
		if event.SessionId == "session-1" && event.GetTurnEnded() != nil && event.TurnId != "turn-explicit" {
			ended <- event
		}
	})
	if err := rt.Deliver(t.Context(), inbox.NewSystemMessage("automatic work")); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-ended:
		if event.TurnId == "" {
			t.Fatal("automatic Run has no turn_id")
		}
	case <-time.After(time.Second):
		t.Fatal("automatic continuation did not resume after an explicit turn")
	}
	if provider.callCount() != 2 {
		t.Fatalf("provider calls = %d, want 2", provider.callCount())
	}
}

// A stale cancel names the ended turn while an automatic continuation is
// already running; that continuation must be canceled too.
func TestStaleCancelStopsActiveAutomaticRun(t *testing.T) {
	provider := &runtimeSemanticProvider{started: make(chan struct{}), release: make(chan struct{})}
	rt := newBareRuntime(t, nil, provider)
	if _, err := rt.OpenSession(t.Context(), SessionOptions{ID: "session-1"}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Deliver(t.Context(), inbox.NewSystemMessage("automatic work")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-provider.started:
	case <-time.After(time.Second):
		t.Fatal("automatic run did not start")
	}
	rt.mu.RLock()
	var automatic *Run
	for _, candidate := range rt.runs {
		if candidate.sessionID == "session-1" {
			automatic = candidate
			break
		}
	}
	rt.mu.RUnlock()
	if automatic == nil {
		t.Fatal("automatic run is not in the runtime run table")
	}
	if err := rt.CancelSessionRun("session-1", "turn-stale"); err == nil {
		t.Fatal("stale cancel reported success")
	}
	select {
	case <-automatic.done:
	case <-time.After(time.Second):
		t.Fatal("active automatic run was not stopped")
	}
	if result, err := automatic.Wait(); !errors.Is(err, context.Canceled) || result == nil || result.Stop != agenthooks.StopReasonCanceled {
		t.Fatalf("automatic run = %+v, %v", result, err)
	}
	if provider.callCount() != 1 {
		t.Fatalf("provider calls = %d, want 1", provider.callCount())
	}
	if err := rt.Deliver(t.Context(), inbox.NewSystemMessage("automatic again")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if provider.callCount() != 1 {
		t.Fatalf("a new automatic run started after cancel; provider calls = %d", provider.callCount())
	}
}

// A late cancel for an older turn must not suppress the automatic continuation
// of a newer explicit run. The control plane has moved on; only the named turn
// (if it is still active) is cancelled.
func TestLateCancelAfterNewExplicitRunKeepsAutomaticContinuation(t *testing.T) {
	provider := &runtimeSemanticProvider{blockOn: 2, started: make(chan struct{}), release: make(chan struct{})}
	rt := newBareRuntime(t, nil, provider)
	conversation, err := rt.OpenSession(t.Context(), SessionOptions{ID: "session-1"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := conversation.Run(t.Context(), RunInput{TurnID: "turn-1", Message: agent.TextInput("first")})
	if err != nil {
		t.Fatal(err)
	}
	<-first.done
	if _, err := first.Wait(); err != nil {
		t.Fatalf("first turn = %v", err)
	}

	second, err := conversation.Run(t.Context(), RunInput{TurnID: "turn-2", Message: agent.TextInput("second")})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-provider.started:
	case <-time.After(time.Second):
		t.Fatal("second run did not reach the provider")
	}

	if err := rt.CancelSessionRun("session-1", "turn-1"); err == nil {
		t.Fatal("late cancel of an ended turn reported success")
	}
	rt.mu.RLock()
	_, state := rt.findSessionLocked("session-1")
	rt.mu.RUnlock()
	if state == nil {
		t.Fatal("session vanished")
	}
	if state.automaticContinuationStopped() {
		t.Fatal("late cancel stopped the newer explicit run's automatic continuation")
	}
	select {
	case <-second.done:
		t.Fatal("late cancel cancelled the newer explicit run")
	default:
	}

	close(provider.release)
	<-second.done
	if _, err := second.Wait(); err != nil {
		t.Fatalf("second turn = %v", err)
	}

	started := make(chan struct{}, 1)
	rt.Observe(func(event *aop.Event) {
		if event.SessionId == "session-1" && event.GetTurnStarted() != nil &&
			event.TurnId != "turn-1" && event.TurnId != "turn-2" {
			select {
			case started <- struct{}{}:
			default:
			}
		}
	})
	if err := rt.Deliver(t.Context(), inbox.NewSystemMessage("automatic work")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("automatic continuation did not resume after the late cancel")
	}
}
