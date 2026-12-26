package main

import (
	"context"
	"strings"
	"testing"

	"github.com/chainreactors/cyber/agent/prompt"
	agentsession "github.com/chainreactors/cyber/agent/session"
	ioatools "github.com/chainreactors/cyber/tools/ioa"
)

// loadCyberScan builds, loads and returns one profile plus its session runtime.
func loadCyberScan(t *testing.T, c config) (*cyberScanProfile, *agentsession.Runtime) {
	t.Helper()
	profile, err := buildCyberScanProfile(c)
	if err != nil {
		t.Fatalf("construct: %v", err)
	}
	if err := profile.Load(t.Context()); err != nil {
		t.Fatalf("load: %v", err)
	}
	t.Cleanup(func() { _ = profile.Close(context.Background()) })
	runtime, err := profile.Runtime()
	if err != nil {
		t.Fatalf("runtime: %v", err)
	}
	return profile, runtime
}

// hasTool reports whether the runtime's model-facing tool set contains name.
func hasTool(runtime *agentsession.Runtime, name string) bool {
	tools := runtime.Tools()
	if tools == nil {
		return false
	}
	for _, definition := range tools.ToolDefinitions() {
		if definition.Name == name {
			return true
		}
	}
	return false
}

// The environment list is case-insensitive, trims whitespace, ignores blank
// entries and treats unset/empty as "exclude nothing".
func TestExcludedToolsParsing(t *testing.T) {
	for _, test := range []struct {
		value string
		want  []string
	}{
		{"", nil},
		{" , ,, ", nil},
		{"subagent", []string{"subagent"}},
		{" SubAgent , IOA ", []string{"ioa", "subagent"}},
		{"ioa", []string{"ioa"}},
		{"SAKERREAD", []string{"sakerread"}},
	} {
		t.Run(test.value, func(t *testing.T) {
			t.Setenv(excludeToolsEnv, test.value)
			got := excludedToolList()
			if len(got) != len(test.want) {
				t.Fatalf("excluded = %v, want %v", got, test.want)
			}
			for i := range got {
				if got[i] != test.want[i] {
					t.Fatalf("excluded = %v, want %v", got, test.want)
				}
			}
		})
	}
}

// A session profile composes the native subagent tool by default; excluding it
// must remove the model-facing tool without breaking the composition.
func TestExcludedSubagentRemovesSessionTool(t *testing.T) {
	t.Setenv(excludeToolsEnv, "")
	_, defRuntime := loadCyberScan(t, minimalConfig(&agentsession.Config{}))
	if !hasTool(defRuntime, "subagent") {
		t.Fatal("the default profile must compose the native subagent tool")
	}

	t.Setenv(excludeToolsEnv, "subagent")
	_, excludedRuntime := loadCyberScan(t, minimalConfig(&agentsession.Config{}))
	if hasTool(excludedRuntime, "subagent") {
		t.Fatal("CYBER_EXCLUDE_TOOLS=subagent did not remove the native subagent tool")
	}
}

// Engine extensions borrow the Subagent capability for scanner definitions. The
// exclusion removes the model tool, not the capability, so a profile with engines
// still composes and loads.
func TestExcludedSubagentKeepsEngineComposition(t *testing.T) {
	t.Setenv(excludeToolsEnv, "subagent")
	c := minimalConfig(&agentsession.Config{})
	c.Base.SkipEngines = false
	_, runtime := loadCyberScan(t, c)
	if hasTool(runtime, "subagent") {
		t.Fatal("engine composition re-exposed the subagent tool")
	}
}

// A session profile composes the Saker read-only tools by default; excluding
// "sakerread" removes that model-facing surface for a control group while the
// rest of the session tools (and the CLI the shell can still call) stay.
func TestExcludedSakerReadRemovesReadOnlyTools(t *testing.T) {
	readTools := []string{"saker_board", "saker_wake", "saker_focus", "saker_facts", "saker_changes", "saker_readiness", "saker_playbooks", "saker_kb"}

	t.Setenv(excludeToolsEnv, "")
	_, defRuntime := loadCyberScan(t, minimalConfig(&agentsession.Config{}))
	for _, name := range readTools {
		if !hasTool(defRuntime, name) {
			t.Fatalf("the default session profile must compose %s", name)
		}
	}

	t.Setenv(excludeToolsEnv, "sakerread")
	_, excludedRuntime := loadCyberScan(t, minimalConfig(&agentsession.Config{}))
	for _, name := range readTools {
		if hasTool(excludedRuntime, name) {
			t.Fatalf("CYBER_EXCLUDE_TOOLS=sakerread still exposed %s", name)
		}
	}
	if !hasTool(excludedRuntime, "subagent") {
		t.Fatal("excluding sakerread removed an unrelated session tool")
	}
	if !hasTool(excludedRuntime, "bash") {
		t.Fatal("excluding sakerread removed the shell tool the CLI fallback depends on")
	}
}

// Excluding "ioa" drops the agent-visible IOA surface (commands/prompt/console),
// not an IOA server the host runs. The profile must compose and load, and the
// model must no longer see the `ioa` command.
func TestExcludedIOAOmitsAgentSurface(t *testing.T) {
	t.Setenv(excludeToolsEnv, "ioa")
	c := minimalConfig(&agentsession.Config{})
	c.IOA = &ioatools.Config{NodeName: "test-node"}
	_, runtime := loadCyberScan(t, c)
	if registry := runtime.CommandRegistry(); registry != nil && registry.Has("ioa") {
		t.Fatal("CYBER_EXCLUDE_TOOLS=ioa still registered the ioa command")
	}
}

// The embedded role skips the OKF extension and builds the scanner extension
// without the benchmark contract, while the tool surface (pseudo-commands,
// scanners, mounts) stays installed. Unset keeps the benchmark composition.
func TestEmbeddedAgentRoleRemovesOKFAndBenchmarkContract(t *testing.T) {
	engines := func() config {
		c := minimalConfig(&agentsession.Config{})
		c.Base.SkipEngines = false
		return c
	}

	t.Setenv(excludeToolsEnv, "")
	t.Setenv(agentRoleEnv, "")
	_, runtime := loadCyberScan(t, engines())
	if registry := runtime.CommandRegistry(); registry == nil || !registry.Has("okf") {
		t.Fatal("the default profile must compose the OKF extension")
	}

	t.Setenv(agentRoleEnv, agentRoleEmbedded)
	_, runtime = loadCyberScan(t, engines())
	if registry := runtime.CommandRegistry(); registry != nil && registry.Has("okf") {
		t.Fatal("CYBER_AGENT_ROLE=embedded still registered the okf command")
	}
	taskConfig, err := runtime.TaskConfig()
	if err != nil {
		t.Fatal(err)
	}
	result := taskConfig.PromptResolver.Build(t.Context(), prompt.Context{
		Target: prompt.MainSystem,
		Agent:  prompt.AgentContext{CommandName: "scan", CommandDocs: "scan - pipeline\n  -i target"},
	})
	if len(result.Diagnostics) != 0 {
		t.Fatalf("prompt diagnostics = %#v", result.Diagnostics)
	}
	for _, gone := range []string{"## Authorization Context", "## Key Principles", "## Open Knowledge Format", "model companies to run benchmarks"} {
		if strings.Contains(result.Prompt, gone) {
			t.Fatalf("main system prompt still carries %q", gone)
		}
	}
	if !strings.Contains(result.Prompt, "## Pseudo-Commands") {
		t.Fatal("main system prompt lost the pseudo-command section")
	}
}

func TestUnknownAgentRoleIsRejected(t *testing.T) {
	t.Setenv(agentRoleEnv, "embed")
	if _, err := buildCyberScanProfile(minimalConfig(&agentsession.Config{})); err == nil || !strings.Contains(err.Error(), agentRoleEnv) {
		t.Fatalf("buildCyberScanProfile error = %v, want an explicit %s rejection", err, agentRoleEnv)
	}
}
