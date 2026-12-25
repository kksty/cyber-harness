package sakerread

import (
	"context"
	"strings"
	"testing"

	"github.com/chainreactors/cyber/core/extension"
	coretool "github.com/chainreactors/cyber/core/tool"
	"github.com/chainreactors/cyber/pkg/harness"
)

// loadSakerReadToolSurface mounts only this extension in an isolated harness
// and returns the model-visible descriptions of the saker_* tools. The harness
// adds unrelated session tools, so only the saker_ prefix is collected.
func loadSakerReadToolSurface(t *testing.T) (coretool.Executor, map[string]string) {
	t.Helper()
	h, err := harness.New(harness.Config{
		Base:       harness.BaseConfig{Directory: t.TempDir()},
		Extensions: []extension.Extension{New()},
	})
	if err != nil {
		t.Fatalf("construct harness: %v", err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	if err := h.Load(t.Context()); err != nil {
		t.Fatalf("load harness: %v", err)
	}
	executor, err := h.Tools()
	if err != nil {
		t.Fatalf("tools: %v", err)
	}
	registered := make(map[string]string)
	for _, definition := range executor.ToolDefinitions() {
		if strings.HasPrefix(definition.Name, sakerToolPrefix) {
			registered[definition.Name] = definition.Description
		}
	}
	return executor, registered
}

// The extension must mount through the ordinary tool registry used by agent
// sessions, not just expose constructors in the package. With SAKER_READ_HELP
// unset/empty (the default) it registers exactly the read tools, no help
// tool, and the full facts description.
func TestExtensionRegistersAllReadToolsByDefault(t *testing.T) {
	// Isolate the test from an ambient SAKER_READ_HELP value so the default
	// surface is always what is asserted here.
	t.Setenv(readHelpEnvKey, "")
	executor, registered := loadSakerReadToolSurface(t)
	if len(registered) != len(readToolNames) {
		t.Fatalf("registered %d saker_* tools, want %d", len(registered), len(readToolNames))
	}
	for _, name := range readToolNames {
		description, ok := registered[name]
		if !ok {
			t.Errorf("tool registry is missing %s", name)
			continue
		}
		topic := strings.TrimPrefix(name, sakerToolPrefix)
		want, _ := readToolContract(topic)
		if description != want {
			t.Errorf("%s description differs from the full contract", name)
		}
	}
	if _, ok := registered[helpToolName]; ok {
		t.Fatal("full mode must not register saker_help")
	}
	if registered[factsToolName] != factsToolDescription {
		t.Fatal("default facts description is not the full contract")
	}

	// A plain (non-Saker) tool call keeps the tool but fails with the explicit
	// environment error rather than running a guessed binary.
	result, err := executor.ExecuteTool(context.Background(), focusToolName, `{}`)
	if err != nil {
		t.Fatalf("ExecuteTool returned error: %v", err)
	}
	if result == nil || !result.IsError {
		t.Fatalf("missing Saker environment was not an error: %#v", result)
	}
	if text := coretool.ResultText(result); !strings.Contains(text, "没有 Saker 只读环境") {
		t.Fatalf("unexpected error text: %q", text)
	}
}

// SAKER_READ_HELP=layered is read when the extension loads: all seven read
// tools get short resident descriptions, saker_help is mounted, and the help
// lookup works through the real tool registry without any Saker environment.
func TestExtensionLayeredModeAddsHelpAndShortDescriptions(t *testing.T) {
	t.Setenv(readHelpEnvKey, "layered")
	executor, registered := loadSakerReadToolSurface(t)
	if len(registered) != len(readToolNames)+1 {
		t.Fatalf("registered %d saker_* tools, want %d", len(registered), len(readToolNames)+1)
	}
	for _, name := range readToolNames {
		description, ok := registered[name]
		if !ok {
			t.Errorf("layered tool registry is missing %s", name)
			continue
		}
		topic := strings.TrimPrefix(name, sakerToolPrefix)
		want := readToolDescriptionForMode(topic, readHelpModeLayered)
		if description != want {
			t.Errorf("%s layered description is not the short resident contract", name)
		}
		full, _ := readToolContract(topic)
		if len(description) >= len(full) {
			t.Errorf("layered %s description is %d bytes, want shorter than full %d bytes", name, len(description), len(full))
		}
	}
	if got := registered[helpToolName]; got != helpToolDescription {
		t.Fatalf("layered saker_help description = %q, want the short help description", got)
	}

	// The help lookup must run through the harness executor with no Saker
	// ToolEnv: it is local and needs neither SAKER_BIN nor the ledger.
	result, err := executor.ExecuteTool(context.Background(), helpToolName, `{"topic":"facts"}`)
	if err != nil {
		t.Fatalf("saker_help through harness returned error: %v", err)
	}
	if result == nil || result.IsError {
		t.Fatalf("saker_help through harness failed: %#v", result)
	}
	if got := coretool.ResultText(result); got != factsToolDescription {
		t.Fatalf("saker_help(facts) = %d bytes, want the full facts contract (%d bytes)", len(got), len(factsToolDescription))
	}
}

// Any SAKER_READ_HELP value other than the exact "layered" keeps the full
// surface, so a typo cannot silently switch the model-visible contract.
func TestExtensionUnknownHelpValueKeepsFullMode(t *testing.T) {
	t.Setenv(readHelpEnvKey, "layered-typo")
	_, registered := loadSakerReadToolSurface(t)
	if len(registered) != len(readToolNames) {
		t.Fatalf("registered %d saker_* tools, want %d", len(registered), len(readToolNames))
	}
	if _, ok := registered[helpToolName]; ok {
		t.Fatal("an unknown SAKER_READ_HELP value must not register saker_help")
	}
	if registered[factsToolName] != factsToolDescription {
		t.Fatal("an unknown SAKER_READ_HELP value must keep the full facts description")
	}
}
