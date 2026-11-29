package guardrail

// Child-session ownership for guardrail reviews. A sub-session's intercepted
// tool call is part of its root's review surface: the operator approves it while
// looking at the parent run, and the harness resolves the exact child session
// from the operation id. These tests pin the composition the Saker control plane
// depends on (docs/02, "Guardrail 子会话归属").

import (
	"errors"
	"testing"
	"time"

	"github.com/chainreactors/cyber/core/operation"
	toolhooks "github.com/chainreactors/cyber/core/tool/hooks"
)

// stubSessionTree stands in for agent/session.Runtime: the physical root plus
// the live descendants of a logical session.
type stubSessionTree []string

func (s stubSessionTree) SessionIDs(string) []string { return s }

func TestSessionReviewsIncludeChildSessions(t *testing.T) {
	policy := &scriptedPolicy{check: fixedDecision(Action_ACTION_BLOCK, "flagged")}
	runtime, registry, _ := policyFixture(t, runtimeOptions{timeout: time.Second, mode: ModeSafe}, policy)
	run, _ := executionCounter()

	done := make(chan error, 1)
	go func() {
		_, err := toolhooks.Execute(callContext(), registry, "bash", `{"command":"id"}`, run)
		done <- err
	}()
	pending := waitPending(t, runtime)
	opID := pending.Operation.OperationId
	if pending.SessionId == "" {
		t.Fatal("pending review has no session id")
	}

	// The root alone does not see the child's review.
	if reviews := sessionReviews(runtime, stubSessionTree{"root"}, "root"); len(reviews) != 0 {
		t.Fatalf("root without children saw %d reviews", len(reviews))
	}
	// The scoped tree does, and the resolve selector maps back to the child.
	tree := stubSessionTree{"root", pending.SessionId}
	reviews := sessionReviews(runtime, tree, "root")
	if len(reviews) != 1 || reviews[0].SessionId != pending.SessionId {
		t.Fatalf("tree reviews = %+v, want the child %s", reviews, pending.SessionId)
	}
	if got := reviewSession(runtime, tree, "root", opID); got != pending.SessionId {
		t.Fatalf("reviewSession(root) = %q, want child %q", got, pending.SessionId)
	}

	// Resolving with the child session derived from the operation succeeds, which
	// is what the control plane does after a parent-scoped pending read.
	childCtx := operation.ContextWithInvocation(callContext(), operation.Invocation{SessionID: pending.SessionId})
	if err := runtime.Resolve(childCtx, opID, false); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, operation.ErrDenied) {
		t.Fatalf("rejected child review: err=%v", err)
	}
}

func TestSessionReviewsFallBackToLiteralRoot(t *testing.T) {
	// A session runtime that has not registered the root yet must not turn a
	// direct selector into "no sessions".
	if reviews := sessionReviews(&Runtime{}, stubSessionTree{}, "sess-x"); len(reviews) != 0 {
		t.Fatalf("empty tree produced %d reviews", len(reviews))
	}
}
