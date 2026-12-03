package session

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chainreactors/cyber/agent"
	"github.com/chainreactors/cyber/aop"
	"github.com/chainreactors/cyber/core/types"
)

func TestDirectCommandInheritsCurrentAgentConfig(t *testing.T) {
	rt := newBareRuntime(t, nil, nil)
	var observed agent.Config
	var found bool
	var err error
	rt.config.Commands, rt.commandIndex, err = commandDeclarations([]Command{{
		Spec: &types.CommandSpec{Name: "/inspect-config"},
		Handler: func(ctx context.Context, _ *Session, _ []string) (*types.CommandResult, error) {
			observed, found = agent.ToolAgentConfig(ctx)
			return nil, nil
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := rt.OpenSession(t.Context(), SessionOptions{ID: "selected-session"})
	if err != nil {
		t.Fatal(err)
	}
	p := &scriptedProvider{}
	s.state.agent.SetProvider(p, "selected-model")
	if _, err := s.Command(t.Context(), "/inspect-config"); err != nil {
		t.Fatal(err)
	}
	if !found || observed.Model != "selected-model" || observed.Provider != p || observed.SessionID != s.ID() {
		t.Fatalf("command received stale config: model=%s session=%s present=%v", observed.Model, observed.SessionID, found)
	}
}

func TestCommandDeclarationOwnsDispatchAliasesAndCatalog(t *testing.T) {
	spec := &types.CommandSpec{Name: "/inspect", Aliases: []string{"/peek"}, Description: "Inspect this session"}
	owner, err := newUnitResource(t, nil, Config{Commands: []Command{{Spec: spec, AdvertiseRemote: true, Handler: func(_ context.Context, s *Session, args []string) (*types.CommandResult, error) {
		return commandText("/inspect", CommandPresentationPlain, s.ID()+":"+strings.Join(args, "|")).result, nil
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Start(t.Context(), t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	runtime := owner.Runtime()
	spec.Name, spec.Aliases[0] = "/mutated", "/changed"
	session, err := runtime.EnsureSession(SessionOptions{ID: "declarations"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.Command(t.Context(), `/peek "two words"`)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.GetContent()[0].GetText().GetText(); got != "declarations:two words" {
		t.Fatalf("handler result: %q", got)
	}
	var found bool
	for _, value := range runtime.CommandSpecs(true) {
		if value.Name == "/inspect" {
			found = true
			value.Name, value.Aliases[0] = "/external", "/outside"
		}
	}
	if !found {
		t.Fatal("declared command absent from remote catalog")
	}
	if _, err := session.Command(t.Context(), "/peek"); err != nil {
		t.Fatal(err)
	}
	help, err := session.Command(t.Context(), "/help")
	if err != nil || !strings.Contains(help.GetContent()[0].GetText().GetText(), "/inspect") {
		t.Fatalf("help misses declaration: %v %v", help, err)
	}
}

func TestCommandDeclarationsRejectAmbiguousNames(t *testing.T) {
	handler := func(context.Context, *Session, []string) (*types.CommandResult, error) { return nil, nil }
	for _, commands := range [][]Command{
		{{Spec: &types.CommandSpec{Name: "/status"}, Handler: handler}},
		{{Spec: &types.CommandSpec{Name: "/custom", Aliases: []string{"/goal"}}, Handler: handler}},
		{{Spec: &types.CommandSpec{Name: "missing-slash"}, Handler: handler}},
		{{Spec: &types.CommandSpec{Name: "/custom"}}},
	} {
		if _, err := newUnitResource(t, nil, Config{Commands: commands}); err == nil {
			t.Fatalf("accepted invalid declarations: %v", commands)
		}
	}
}

func TestCommandFailureDoesNotStrandSessionQueue(t *testing.T) {
	runtime := newBareRuntime(t, nil, nil)
	var err error
	runtime.config.Commands, runtime.commandIndex, err = commandDeclarations([]Command{{
		Spec:    &types.CommandSpec{Name: "/broken"},
		Handler: func(context.Context, *Session, []string) (*types.CommandResult, error) { panic("test handler") },
	}})
	if err != nil {
		t.Fatal(err)
	}
	session, err := runtime.EnsureSession(SessionOptions{ID: "failure"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Command(t.Context(), "/broken"); err == nil || !strings.Contains(err.Error(), "test handler") {
		t.Fatalf("handler failure: %v", err)
	}
	if _, err := session.Command(t.Context(), "/status"); err != nil {
		t.Fatalf("queue stranded: %v", err)
	}
	if err := runtime.CloseSession(t.Context(), "failure", SessionCloseCompleted); err != nil {
		t.Fatal(err)
	}
}

func TestCommandCatalogPreservesExposureWithoutLoad(t *testing.T) {
	owner, err := newUnitResource(t, nil, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if got := owner.Runtime().CommandSpecs(true); len(got) != 4 {
		t.Fatalf("remote command surface changed: %v", got)
	}
	resume := false
	for _, value := range owner.Runtime().CommandSpecs(true) {
		if value.Name == "/eval" || value.Name == "/loop" || value.Name == "/help" {
			t.Fatalf("local catalog entry exposed remotely: %s", value.Name)
		}
		if value.Name == "/resume" {
			resume = true
		}
	}
	if !resume {
		t.Fatal("/resume is not exposed to remote sessions")
	}
}

// /eval rounds carries the pacing, in a number or in plain language, and the
// session hands it to the next run.
func TestEvalRoundsCommandSetsSessionPacing(t *testing.T) {
	runtime := newBareRuntime(t, nil, nil)
	session, err := runtime.EnsureSession(SessionOptions{ID: "eval-rounds"})
	if err != nil {
		t.Fatal(err)
	}
	state := session.baseState().commands

	result, err := session.Command(t.Context(), "/eval rounds")
	if err != nil || !strings.Contains(result.GetContent()[0].GetText().GetText(), "auto") {
		t.Fatalf("default rounds = %v, %v, want auto", result, err)
	}
	if _, err := session.Command(t.Context(), "/eval rounds 尽量深入，最多十轮"); err != nil {
		t.Fatal(err)
	}
	if state.evalRounds != "尽量深入，最多十轮" {
		t.Fatalf("evalRounds = %q, want the plain-language spec", state.evalRounds)
	}
	// Setting the pacing must not be mistaken for setting the criteria.
	if state.evalCriteria != "" {
		t.Fatalf("evalCriteria = %q, want it untouched", state.evalCriteria)
	}
	if _, err := session.Command(t.Context(), "/eval 必须列出所有开放端口"); err != nil {
		t.Fatal(err)
	}
	status, err := session.Command(t.Context(), "/eval")
	if err != nil {
		t.Fatal(err)
	}
	if text := status.GetContent()[0].GetText().GetText(); !strings.Contains(text, "rounds: 尽量深入，最多十轮") {
		t.Fatalf("/eval status = %q, want the pacing shown alongside the criteria", text)
	}
	if _, err := session.Command(t.Context(), "/eval rounds auto"); err != nil {
		t.Fatal(err)
	}
	if state.evalRounds != "" {
		t.Fatalf("evalRounds = %q, want it cleared by auto", state.evalRounds)
	}
}

// /resume is available to remote sessions but may only read a history file
// inside the session's own workspace: the session's file tools already see that
// directory, and nothing here should widen it to another project's files.
func TestResumeCommandIsWorkspaceScoped(t *testing.T) {
	workspace := t.TempDir()
	outside := t.TempDir()
	history := func(dir string) string {
		path := filepath.Join(dir, "history.jsonl")
		writeSessionEvents(t, path, []*aop.Event{
			sessionTestEvent("root", &aop.Event{Payload: &aop.Event_SessionStarted{SessionStarted: &aop.SessionStarted{Model: "fixture-model"}}}),
			sessionTestEvent("root", &aop.Event{Payload: &aop.Event_Message{Message: &aop.Message{Id: "m-1", Role: "user", Content: []*aop.Content{aop.Text("old user")}}}}),
			sessionTestEvent("root", &aop.Event{Payload: &aop.Event_Message{Message: &aop.Message{Id: "m-2", Role: "assistant", Content: []*aop.Content{aop.Text("old assistant")}}}}),
		})
		return path
	}
	insidePath := history(workspace)
	outsidePath := history(outside)

	owner, err := newUnitResource(t, nil, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Start(t.Context(), t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	session, err := owner.Runtime().OpenSession(t.Context(), SessionOptions{ID: "resume-cmd", WorkDir: workspace})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Command(t.Context(), "/resume "+outsidePath); err == nil || !strings.Contains(err.Error(), "工作目录") {
		t.Fatalf("absolute outside path = %v", err)
	}
	if _, err := session.Command(t.Context(), "/resume ../"+filepath.Base(outside)+"/history.jsonl"); err == nil || !strings.Contains(err.Error(), "工作目录") {
		t.Fatalf("relative escape = %v", err)
	}
	result, err := session.Command(t.Context(), "/resume "+filepath.Base(insidePath))
	if err != nil {
		t.Fatalf("workspace path = %v", err)
	}
	// An AOP caller holds no in-process Session handle: the rotated id printed
	// in the /resume result text is how it learns which continuation to run the
	// resumed turn on (Saker parses "（session=<id>）"). Lock the shape here so a
	// wording change cannot silently break restart recovery on the host side.
	rotated := session.ID()
	if rotated == "resume-cmd" {
		t.Fatal("/resume did not rotate to a continuation session")
	}
	// Saker's parser reads the whole result as one text content
	// (internal/aopexec's commandResultText); a multi-part or non-text result would
	// change what it sees. Both shapes are part of the same cross-repo contract.
	if len(result.GetContent()) != 1 {
		t.Fatalf("/resume result has %d content parts, want exactly one text part", len(result.GetContent()))
	}
	if text := result.GetContent()[0].GetText().GetText(); !strings.Contains(text, fmt.Sprintf("（session=%s）", rotated)) {
		t.Fatalf("/resume result = %q, want the rotated id as （session=%s）", text, rotated)
	}
	if text := persistenceMessagesText(session.MessagesSnapshot()); !strings.Contains(text, "old user") || !strings.Contains(text, "old assistant") {
		t.Fatalf("resumed context = %q", text)
	}
}
