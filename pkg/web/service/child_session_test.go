package service

import (
	"context"
	"testing"
	"time"

	aop "github.com/chainreactors/cyber/aop"
	types "github.com/chainreactors/cyber/core/types"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Child sessions (subagents) publish on the same agent connection as the
// session that spawned them, but their events carry the child session id and
// turn id. Before this fix the hub only resolved the root turn, so a child
// turn_ended was either dropped or stored on a timeline nobody watched, and the
// parent's subscribers never saw the child's usage. The tests below pin the
// archive rule: a child event is stored and delivered on its parent's timeline,
// the original session/turn/event identities stay in the archived event, and
// the parent tool call that spawned the child is recorded next to the row.

func childStartedEvent(child, parent, call string) *aop.Event {
	return &aop.Event{
		Id: "start-" + child, SessionId: child,
		Payload: &aop.Event_SessionStarted{SessionStarted: &aop.SessionStarted{
			Model: "test-model", ParentSessionId: parent, ParentToolCallId: call,
		}},
	}
}

func childUsageEvent(child, turn string, tokens int) *aop.Event {
	return &aop.Event{
		Id: "usage-" + child + "-" + turn, SessionId: child, TurnId: turn,
		Payload: &aop.Event_Usage{Usage: &aop.TokenUsage{TotalTokens: uint64(tokens)}},
	}
}

func childTurnEndedEvent(id, child, turn string, tokens int) *aop.Event {
	return &aop.Event{
		Id: id, SessionId: child, TurnId: turn,
		Payload: &aop.Event_TurnEnded{TurnEnded: &aop.TurnEnded{
			StopReason: "completed", Usage: &aop.TokenUsage{TotalTokens: uint64(tokens)},
		}},
	}
}

func createStoredSessionOnNode(t *testing.T, store *SQLiteStore, id, nodeID string) {
	t.Helper()
	if err := store.CreateSession(context.Background(), &types.SessionRecord{
		Session:   &aop.Session{Id: id, State: SessionStateOpen, NodeId: nodeID},
		CreatedAt: timestamppb.Now(), UpdatedAt: timestamppb.Now(),
	}); err != nil {
		t.Fatalf("CreateSession(%q): %v", id, err)
	}
}

func childEventPool(t *testing.T, store *SQLiteStore) (*Service, *AgentPool, *remoteAgent) {
	t.Helper()
	svc := NewService(ServiceConfig{Store: store})
	t.Cleanup(func() { svc.Close(context.Background()) })
	pool := NewAgentPool(svc.Hub(), store)
	pool.SetSessionLookup(svc)
	remote := &remoteAgent{nodeState: newNodeState(), nodeID: "node-1", name: "worker"}
	return svc, pool, remote
}

func storedEventRows(t *testing.T, store *SQLiteStore, sessionID string) []aopEventModel {
	t.Helper()
	var rows []aopEventModel
	if err := store.orm.NewSelect().Model(&rows).
		Where("session_id = ?", sessionID).OrderExpr("cursor ASC").Scan(context.Background()); err != nil {
		t.Fatalf("list event rows: %v", err)
	}
	return rows
}

func TestChildSessionEventsArchiveUnderParentTimeline(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir()+"/events.db", ScanSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	createStoredSessionOnNode(t, store, "parent", "node-1")
	createStoredSessionOnNode(t, store, "unrelated", "node-1")
	svc, pool, remote := childEventPool(t, store)
	deliveries, stop := svc.hub.SubscribeAOP("parent")
	defer stop()

	forwardEvent(t, pool, remote, "parent-turn", childStartedEvent("child", "parent", "call-1"))
	forwardEvent(t, pool, remote, "child-turn", childUsageEvent("child", "child-turn", 11))
	forwardEvent(t, pool, remote, "child-turn", childTurnEndedEvent("end-child", "child", "child-turn", 11))

	// The live subscriber on the parent session sees all three child events,
	// with the child identity untouched.
	want := []string{"start-child", "usage-child-child-turn", "end-child"}
	for _, id := range want {
		select {
		case delivery := <-deliveries:
			if delivery.Event.GetId() != id || delivery.Event.GetSessionId() != "child" || delivery.Cursor == "" {
				t.Fatalf("delivery = %+v, want child event %s on the parent stream", delivery, id)
			}
		case <-time.After(time.Second):
			t.Fatalf("parent subscriber did not receive child event %s", id)
		}
	}
	if len(deliveries) != 0 {
		t.Fatalf("unexpected extra deliveries: %d", len(deliveries))
	}

	rows := storedEventRows(t, store, "parent")
	if len(rows) != 3 {
		t.Fatalf("parent timeline rows = %d, want 3 (child lifecycle archived under parent)", len(rows))
	}
	for _, row := range rows {
		if row.OriginSessionID != "child" || row.ParentToolCallID != "call-1" {
			t.Fatalf("child row lost its provenance: %+v", row)
		}
	}
	if rows := storedEventRows(t, store, "unrelated"); len(rows) != 0 {
		t.Fatalf("unrelated root session received child events: %+v", rows)
	}
	events, err := store.ListAOPEvents(context.Background(), "parent", 20)
	if err != nil || len(events) != 3 {
		t.Fatalf("ListAOPEvents(parent) = %d, err=%v", len(events), err)
	}
	if events[0].GetSessionStarted().GetParentToolCallId() != "call-1" || events[0].GetTurnId() != "" {
		t.Fatalf("archived SessionStarted lost its parent link: %+v", events[0])
	}
	if events[2].GetTurnEnded().GetUsage().GetTotalTokens() != 11 {
		t.Fatalf("archived child terminal lost its usage: %+v", events[2])
	}
}

// A child terminal that arrives after the parent turn ended must still land on
// the parent timeline, and replaying the same terminal (same event id after a
// reconnect, or a new event id after a hub restart) must archive it once.
func TestLateChildTerminalArchivesOnceAcrossRestart(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir()+"/events.db", ScanSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	createStoredSessionOnNode(t, store, "parent", "node-1")

	first := NewService(ServiceConfig{Store: store})
	pool := NewAgentPool(first.Hub(), store)
	pool.SetSessionLookup(first)
	remote := &remoteAgent{nodeState: newNodeState(), nodeID: "node-1", name: "worker"}
	first.registerSessionTask("parent-turn", "parent")
	forwardEvent(t, pool, remote, "parent-turn", childStartedEvent("child", "parent", "call-1"))
	forwardEvent(t, pool, remote, "parent-turn", &aop.Event{
		Id: "parent-end", SessionId: "parent", TurnId: "parent-turn",
		Payload: &aop.Event_TurnEnded{TurnEnded: &aop.TurnEnded{StopReason: "completed"}},
	})
	// The parent turn is over, but the async child is still running.
	forwardEvent(t, pool, remote, "child-turn", childUsageEvent("child", "child-turn", 13))
	forwardEvent(t, pool, remote, "child-turn", childTurnEndedEvent("end-child", "child", "child-turn", 13))
	first.Close(context.Background())

	// A new hub process has no in-memory child map; the durable timeline must
	// still resolve the child to its parent.
	restarted := NewService(ServiceConfig{Store: store})
	defer restarted.Close(context.Background())
	pool = NewAgentPool(restarted.Hub(), store)
	pool.SetSessionLookup(restarted)
	remote = &remoteAgent{nodeState: newNodeState(), nodeID: "node-1", name: "worker"}
	forwardEvent(t, pool, remote, "child-turn", childTurnEndedEvent("end-child-replayed", "child", "child-turn", 13))
	forwardEvent(t, pool, remote, "child-turn", childUsageEvent("child", "child-turn", 13))

	rows := storedEventRows(t, store, "parent")
	var terminals int
	for _, row := range rows {
		event, err := eventFromProto(row.EventProto)
		if err != nil {
			t.Fatal(err)
		}
		if event.GetTurnEnded() != nil && event.GetSessionId() == "child" {
			terminals++
		}
	}
	if terminals != 1 {
		t.Fatalf("child terminals = %d, want 1 (late replay must not duplicate the terminal)", terminals)
	}
	if len(rows) != 4 {
		// child start, parent end, child usage, child terminal; the replayed
		// terminal and the replayed usage are both duplicates.
		t.Fatalf("parent timeline rows = %d, want 4: %+v", len(rows), rows)
	}
}

// A parent session can reuse a turn id. A late terminal from the previous
// generation's child must keep the parent tool call that spawned it, not the
// one that happens to be current when the terminal arrives.
func TestChildTerminalKeepsOriginalParentCallAcrossTurnReuse(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir()+"/events.db", ScanSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	createStoredSessionOnNode(t, store, "parent", "node-1")
	_, pool, remote := childEventPool(t, store)

	startParentTurn := func(id string) {
		forwardEvent(t, pool, remote, "parent", &aop.Event{
			Id: id, SessionId: "parent", TurnId: "reused",
			Payload: &aop.Event_TurnStarted{TurnStarted: &aop.TurnStarted{}},
		})
	}
	startParentTurn("parent-start-1")
	forwardEvent(t, pool, remote, "parent", childStartedEvent("child-old", "parent", "call-old"))
	forwardEvent(t, pool, remote, "child-old-turn", childTurnEndedEvent("end-old", "child-old", "child-old-turn", 7))

	startParentTurn("parent-start-2")
	forwardEvent(t, pool, remote, "parent", childStartedEvent("child-new", "parent", "call-new"))
	forwardEvent(t, pool, remote, "child-new-turn", childTurnEndedEvent("end-new", "child-new", "child-new-turn", 9))

	// The old generation's async child reports late, after the turn id was
	// reused. It must not be attributed to call-new.
	forwardEvent(t, pool, remote, "child-old-turn", childTurnEndedEvent("end-old-late", "child-old", "child-old-turn", 7))

	rows := storedEventRows(t, store, "parent")
	calls := map[string]string{}
	terminals := map[string]int{}
	for _, row := range rows {
		event, err := eventFromProto(row.EventProto)
		if err != nil {
			t.Fatal(err)
		}
		switch started := event.GetSessionStarted(); {
		case started != nil:
			calls[event.GetSessionId()] = started.GetParentToolCallId()
		case event.GetTurnEnded() != nil && event.GetSessionId() != "parent":
			terminals[event.GetSessionId()]++
			if row.ParentToolCallID != calls[event.GetSessionId()] {
				t.Fatalf("terminal for %s recorded parent call %q, want %q", event.GetSessionId(), row.ParentToolCallID, calls[event.GetSessionId()])
			}
		}
	}
	if calls["child-old"] != "call-old" || calls["child-new"] != "call-new" {
		t.Fatalf("child parent calls = %+v", calls)
	}
	if terminals["child-old"] != 1 || terminals["child-new"] != 1 {
		t.Fatalf("child terminals = %+v, want one each", terminals)
	}
}

// A structured parent link that cannot be verified against the node and the
// stored parent session is an observation gap: the hub must not guess a
// timeline and must not leak the child event into another root session.
func TestUnverifiableChildLinkStaysAGap(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir()+"/events.db", ScanSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	createStoredSessionOnNode(t, store, "parent", "node-1")
	_, pool, remote := childEventPool(t, store)

	forwardEvent(t, pool, remote, "parent", childStartedEvent("child-good", "parent", "call-1"))
	forwardEvent(t, pool, remote, "parent", childStartedEvent("child-no-call", "parent", ""))
	forwardEvent(t, pool, remote, "parent", childStartedEvent("child-no-parent", "", "call-2"))
	forwardEvent(t, pool, remote, "parent", childStartedEvent("child-ghost", "missing-parent", "call-3"))

	other := &remoteAgent{nodeState: newNodeState(), nodeID: "node-2", name: "other"}
	forwardEvent(t, pool, other, "parent", childStartedEvent("child-other-node", "parent", "call-4"))

	rows := storedEventRows(t, store, "parent")
	if len(rows) != 1 {
		t.Fatalf("parent timeline rows = %d, want only the verifiable child: %+v", len(rows), rows)
	}
	if rows[0].EventID != "start-child-good" {
		t.Fatalf("wrong child archived: %+v", rows[0])
	}
}

// The parent subscription is the only stream Saker watches. Replaying it after
// a disconnect must return the child lifecycle in cursor order, and resuming
// from a stored cursor must return only the tail.
func TestChildSessionEventsReplayForParentSubscription(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir()+"/events.db", ScanSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	createStoredSessionOnNode(t, store, "parent", "node-1")
	svc, pool, remote := childEventPool(t, store)
	forwardEvent(t, pool, remote, "parent-turn", childStartedEvent("child", "parent", "call-1"))
	forwardEvent(t, pool, remote, "child-turn", childUsageEvent("child", "child-turn", 11))
	forwardEvent(t, pool, remote, "child-turn", childTurnEndedEvent("end-child", "child", "child-turn", 11))

	watch := func(after string, want int) []*aop.EventDelivery {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var got []*aop.EventDelivery
		err := svc.API().Sessions.WatchEvents(ctx, &aop.WatchEventsRequest{SessionId: "parent", AfterCursor: after}, func(delivery *aop.EventDelivery) error {
			got = append(got, delivery)
			if len(got) == want {
				cancel()
			}
			return nil
		})
		if err != nil && err != context.Canceled {
			t.Fatalf("watch replay: %v", err)
		}
		return got
	}
	all := watch("", 3)
	if len(all) != 3 || all[0].Event.GetId() != "start-child" || all[2].Event.GetId() != "end-child" {
		t.Fatalf("replayed parent timeline = %+v", all)
	}
	if all[1].Cursor <= all[0].Cursor || all[2].Cursor <= all[1].Cursor {
		t.Fatalf("replay cursors are not ordered: %q %q %q", all[0].Cursor, all[1].Cursor, all[2].Cursor)
	}
	tail := watch(all[1].Cursor, 1)
	if len(tail) != 1 || tail[0].Event.GetId() != "end-child" {
		t.Fatalf("reconnect tail = %+v", tail)
	}
}

// sync/async/fork share one archive rule, but each announces its mode in the
// SessionStarted extension. The parent timeline must keep that structure so the
// consumer can attribute the child without guessing from timing.
func TestChildSessionModesReplayWithTheirStructure(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir()+"/events.db", ScanSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	createStoredSessionOnNode(t, store, "parent", "node-1")
	_, pool, remote := childEventPool(t, store)

	modes := []struct {
		child, run, context string
	}{
		{"child-sync", types.DelegationRunForeground, types.DelegationContextFresh},
		{"child-async", types.DelegationRunBackground, types.DelegationContextFresh},
		{"child-fork", types.DelegationRunBackground, types.DelegationContextFork},
	}
	for _, mode := range modes {
		started := childStartedEvent(mode.child, "parent", "call-"+mode.child)
		if err := aop.SetTypedExtension(started, &types.DelegationDetail{RunMode: mode.run, ContextMode: mode.context}); err != nil {
			t.Fatal(err)
		}
		forwardEvent(t, pool, remote, "parent", started)
		forwardEvent(t, pool, remote, mode.child+"-turn", childTurnEndedEvent("end-"+mode.child, mode.child, mode.child+"-turn", 5))
	}
	rows := storedEventRows(t, store, "parent")
	seen := map[string]bool{}
	for _, row := range rows {
		event, err := eventFromProto(row.EventProto)
		if err != nil {
			t.Fatal(err)
		}
		if event.GetSessionStarted() == nil {
			continue
		}
		detail := new(types.DelegationDetail)
		found, err := aop.FindTypedExtension(event, detail)
		if err != nil || !found {
			t.Fatalf("child %s lost its delegation detail: found=%v err=%v", event.GetSessionId(), found, err)
		}
		seen[event.GetSessionId()+"/"+detail.GetRunMode()+"/"+detail.GetContextMode()] = true
	}
	for _, mode := range modes {
		if !seen[mode.child+"/"+mode.run+"/"+mode.context] {
			t.Fatalf("missing replayed mode %s: %+v", mode.child, seen)
		}
	}
}

// A replaced root session (rotation) must not absorb a late terminal from a
// child that was started under the previous session id. The child route is
// fixed when it announces itself.
func TestParentSessionRotationKeepsOldChildOnItsTimeline(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir()+"/events.db", ScanSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	createStoredSessionOnNode(t, store, "parent-old", "node-1")
	createStoredSessionOnNode(t, store, "parent-new", "node-1")
	svc, pool, remote := childEventPool(t, store)
	forwardEvent(t, pool, remote, "old-turn", childStartedEvent("child", "parent-old", "call-1"))
	svc.registerSessionTask("new-turn", "parent-new")
	forwardEvent(t, pool, remote, "new-turn", &aop.Event{
		Id: "new-start", SessionId: "parent-new", TurnId: "new-turn",
		Payload: &aop.Event_TurnStarted{TurnStarted: &aop.TurnStarted{}},
	})
	forwardEvent(t, pool, remote, "child-turn", childTurnEndedEvent("end-child", "child", "child-turn", 4))

	if oldRows := storedEventRows(t, store, "parent-old"); len(oldRows) != 2 {
		t.Fatalf("rotated-out parent rows = %d, want child start + terminal: %+v", len(oldRows), oldRows)
	}
	if newRows := storedEventRows(t, store, "parent-new"); len(newRows) != 1 {
		t.Fatalf("new parent absorbed the old child's terminal: %+v", newRows)
	}
}
