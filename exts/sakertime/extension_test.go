package sakertime

import (
	"context"
	"strings"
	"testing"

	"github.com/chainreactors/cyber/core/extension"
	coretool "github.com/chainreactors/cyber/core/tool"
	"github.com/chainreactors/cyber/pkg/harness"
)

func loadSakerTimeSurface(t *testing.T) (coretool.Executor, map[string]string) {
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
		if strings.HasPrefix(definition.Name, "saker_") {
			registered[definition.Name] = definition.Description
		}
	}
	return executor, registered
}

// The extension must mount through the ordinary tool registry used by agent
// sessions, and register exactly the one native clock tool.
func TestExtensionRegistersSakerTime(t *testing.T) {
	executor, registered := loadSakerTimeSurface(t)
	if len(registered) != 1 {
		t.Fatalf("registered %d saker_* tools, want 1: %v", len(registered), registered)
	}
	description, ok := registered[timeToolName]
	if !ok {
		t.Fatalf("tool registry has no %s", timeToolName)
	}
	if description != timeToolDescription {
		t.Fatalf("%s description differs from the tool contract", timeToolName)
	}
	for _, definition := range executor.ToolDefinitions() {
		if definition.Name == timeToolName {
			if definition.InputSchema == nil || len(definition.InputSchema.GetData()) == 0 {
				t.Fatal("saker_time has no input schema")
			}
			return
		}
	}
	t.Fatalf("tool definitions do not include %s", timeToolName)
}

// A non-Saker session keeps the tool but must get an explicit error instead of
// a guessed local clock.
func TestSakerTimeWithoutSakerEnvironmentIsAnExplicitError(t *testing.T) {
	executor, _ := loadSakerTimeSurface(t)
	result, err := executor.ExecuteTool(context.Background(), timeToolName, `{}`)
	if err != nil {
		t.Fatalf("ExecuteTool returned error: %v", err)
	}
	if result == nil || !result.IsError {
		t.Fatalf("missing Saker environment was not an error: %#v", result)
	}
	text := coretool.ResultText(result)
	if !strings.Contains(text, "没有 Saker 时间环境") || !strings.Contains(text, "SAKER_BIN") {
		t.Fatalf("missing Saker environment error = %q", text)
	}
}

func TestSakerTimeRejectsParameters(t *testing.T) {
	executor, _ := loadSakerTimeSurface(t)
	for _, args := range []string{`{"seconds":5}`, `{"timebox":true}`, `{} {}`} {
		result, err := executor.ExecuteTool(context.Background(), timeToolName, args)
		if err != nil {
			t.Fatalf("ExecuteTool(%s) returned error: %v", args, err)
		}
		if result == nil || !result.IsError {
			t.Fatalf("saker_time accepted unsupported arguments %s: %#v", args, result)
		}
		if text := coretool.ResultText(result); !strings.Contains(text, "参数无效") {
			t.Fatalf("argument error for %s = %q", args, text)
		}
	}
}
