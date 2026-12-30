package sakertime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chainreactors/cyber/core/operation"
	coretool "github.com/chainreactors/cyber/core/tool"
)

func timeEnvContext() context.Context {
	return operation.ContextWithToolEnv(context.Background(), []string{
		"SAKER_BIN=/opt/saker", "SAKER_BATTLE=http://127.0.0.1:8080/p/p1/api",
		"SAKER_AGENT=http://127.0.0.1:8080/agent/p1/api", "SAKER_AUTH=Bearer tok",
	})
}

func TestTimeToolRunsCLITimeAndReturnsServerJSON(t *testing.T) {
	const serverJSON = `{"now":"2026-12-30T21:30:00+08:00","timezone":"CST","zone":"CST","unix_ms":1796122200000,"utc_offset_seconds":28800}`
	var got commandRequest
	runner := func(_ context.Context, req commandRequest) processResult {
		got = req
		return processResult{stdout: serverJSON + "\n"}
	}
	tool := newTimeTool(runner, time.Second)
	result, err := tool.Execute(timeEnvContext(), "{}")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result == nil || result.IsError {
		t.Fatalf("saker_time failed: %#v", result)
	}
	if got.path != "/opt/saker" || len(got.args) != 1 || got.args[0] != "time" {
		t.Fatalf("CLI argv = %q %v, want /opt/saker [time]", got.path, got.args)
	}
	if envValue(got.env, "SAKER_BIN") != "/opt/saker" {
		t.Fatalf("child SAKER_BIN = %q", envValue(got.env, "SAKER_BIN"))
	}
	if text := coretool.ResultText(result); text != serverJSON+"\n" {
		t.Fatalf("tool output = %q, want the server JSON verbatim", text)
	}
}

func TestTimeToolMissingEnvironmentIsExplicit(t *testing.T) {
	tool := newTimeTool(func(context.Context, commandRequest) processResult {
		t.Fatal("CLI must not be started without SAKER_BIN")
		return processResult{}
	}, time.Second)
	result, err := tool.Execute(context.Background(), "{}")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result == nil || !result.IsError {
		t.Fatalf("missing environment was not an error: %#v", result)
	}
	text := coretool.ResultText(result)
	if !strings.Contains(text, "没有 Saker 时间环境") || !strings.Contains(text, "SAKER_BIN") {
		t.Fatalf("missing-environment text = %q", text)
	}
}

func TestTimeToolDescriptionNamesControlPlaneClockNotTargetClock(t *testing.T) {
	description := newTimeTool(nil, time.Second).Description()
	for _, want := range []string{"Saker 控制面", "不是目标系统时钟", "不设置截止", "不启动提醒"} {
		if !strings.Contains(description, want) {
			t.Fatalf("saker_time description lacks %q: %s", want, description)
		}
	}
}

func TestTimeToolPreservesCLIErrorText(t *testing.T) {
	runner := func(context.Context, commandRequest) processResult {
		return processResult{stdout: `{"stale":true}`, stderr: "error=503 time unavailable\n", exitCode: 1}
	}
	tool := newTimeTool(runner, time.Second)
	result, err := tool.Execute(timeEnvContext(), "{}")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result == nil || !result.IsError {
		t.Fatalf("non-zero CLI exit was not an error: %#v", result)
	}
	text := coretool.ResultText(result)
	for _, want := range []string{"执行失败（exit code 1）", "error=503 time unavailable", "stale"} {
		if !strings.Contains(text, want) {
			t.Fatalf("error text missing %q: %q", want, text)
		}
	}
}

func TestTimeToolTimeoutIsNotATimeReading(t *testing.T) {
	runner := func(ctx context.Context, _ commandRequest) processResult {
		<-ctx.Done()
		return processResult{exitCode: -1}
	}
	tool := newTimeTool(runner, 10*time.Millisecond)
	result := tool.execute(timeEnvContext())
	if result == nil || !result.IsError {
		t.Fatalf("timeout was not an error: %#v", result)
	}
	if text := coretool.ResultText(result); !strings.Contains(text, "执行超时") {
		t.Fatalf("timeout text = %q", text)
	}
}

func TestTimeToolEmptySuccessOutputIsAnError(t *testing.T) {
	tool := newTimeTool(func(context.Context, commandRequest) processResult {
		return processResult{stdout: " \n"}
	}, time.Second)
	result, err := tool.Execute(timeEnvContext(), "")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result == nil || !result.IsError || !strings.Contains(coretool.ResultText(result), "没有输出") {
		t.Fatalf("empty output result = %#v", result)
	}
}

func envValue(env []string, key string) string {
	for _, item := range env {
		name, value, ok := strings.Cut(item, "=")
		if ok && name == key {
			return value
		}
	}
	return ""
}
