package sakerread

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chainreactors/cyber/core/operation"
	coretool "github.com/chainreactors/cyber/core/tool"
)

func contextWithToolEnv(workDir string, pairs ...string) context.Context {
	ctx := operation.ContextWithInvocation(context.Background(), operation.Invocation{WorkDir: workDir})
	return operation.ContextWithToolEnv(ctx, pairs)
}

func testBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return exe
}

// envValues returns every value for key in a KEY=VALUE list. Names are matched
// case-insensitively like the Windows environment does.
func envValues(env []string, key string) []string {
	var out []string
	for _, item := range env {
		name, value, ok := strings.Cut(item, "=")
		if ok && strings.EqualFold(name, key) {
			out = append(out, value)
		}
	}
	return out
}

func samePath(a, b string) bool {
	resolve := func(path string) string {
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		return filepath.Clean(path)
	}
	a, b = resolve(a), resolve(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// The per-turn ToolEnv supplies SAKER_BIN and the rest of the session values;
// they are layered over the host environment (overriding same-name keys) and
// only handed to the child process. WorkDirFromContext becomes the child's
// working directory.
func TestExecuteUsesTurnEnvironmentAndWorkDir(t *testing.T) {
	t.Setenv("SAKER_BIN", "/ambient/ignored/saker")
	t.Setenv("SAKER_AUTH", "Authorization: Bearer ambient-secret")
	t.Setenv("SAKERREAD_TEST_MODE", "from-ambient")
	t.Setenv("SAKERREAD_TEST_AMBIENT", "ambient-ok")

	workDir := t.TempDir()
	ctx := contextWithToolEnv(workDir,
		"SAKER_BIN=/turn/bin/saker",
		"SAKER_AUTH=Authorization: Bearer turn-secret",
		"SAKER_BATTLE=http://127.0.0.1:9/p/demo/api",
		"SAKER_SELF=in_self",
		"SAKERREAD_TEST_MODE=from-turn",
	)
	stdout := "type=window\tepoch=e1\tseq=1\tpending=0\ntruncated=false\ndropped=0\nhas_more=false\nnext_cursor=\n"
	var requests []commandRequest
	run := func(_ context.Context, req commandRequest) processResult {
		requests = append(requests, req)
		return processResult{stdout: stdout}
	}
	tool := toolsByName(t, newTools(run, time.Second))[focusToolName]
	result, err := tool.Execute(ctx, `{"intent":"in_x","layer":"cold","limit":5,"cursor":"c1"}`)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if result.IsError {
		t.Fatalf("Execute failed: %s", coretool.ResultText(result))
	}
	if len(requests) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(requests))
	}
	req := requests[0]
	if req.path != "/turn/bin/saker" {
		t.Errorf("path = %q, want the ToolEnv SAKER_BIN, not the ambient one", req.path)
	}
	wantArgs := []string{"focus", "--intent", "in_x", "--layer", "cold", "--limit", "5", "--cursor", "c1"}
	if !slices.Equal(req.args, wantArgs) {
		t.Errorf("argv = %v, want %v", req.args, wantArgs)
	}
	if req.dir != workDir {
		t.Errorf("dir = %q, want the turn work dir %q", req.dir, workDir)
	}
	for _, test := range []struct {
		key  string
		want string
	}{
		{"SAKER_BIN", "/turn/bin/saker"},
		{"SAKER_AUTH", "Authorization: Bearer turn-secret"},
		{"SAKER_BATTLE", "http://127.0.0.1:9/p/demo/api"},
		{"SAKER_SELF", "in_self"},
		{"SAKERREAD_TEST_MODE", "from-turn"},
		{"SAKERREAD_TEST_AMBIENT", "ambient-ok"},
	} {
		values := envValues(req.env, test.key)
		if len(values) != 1 || values[0] != test.want {
			t.Errorf("%s = %v, want exactly [%q]", test.key, values, test.want)
		}
	}
	text := coretool.ResultText(result)
	if text != stdout {
		t.Errorf("stdout was not returned verbatim:\n%q", text)
	}
	for _, secret := range []string{"turn-secret", "ambient-secret", "127.0.0.1:9", "Authorization: Bearer"} {
		if strings.Contains(text, secret) {
			t.Errorf("successful result leaked environment value %q", secret)
		}
	}
}

func TestExecuteLeavesEmptyWorkDirUnset(t *testing.T) {
	var requests []commandRequest
	run := func(_ context.Context, req commandRequest) processResult {
		requests = append(requests, req)
		return processResult{stdout: "ok\n"}
	}
	ctx := contextWithToolEnv("", "SAKER_BIN=/turn/saker")
	result, err := toolsByName(t, newTools(run, time.Second))[boardToolName].Execute(ctx, `{}`)
	if err != nil || result.IsError {
		t.Fatalf("Execute = %v, %v", coretool.ResultText(result), err)
	}
	if len(requests) != 1 || requests[0].dir != "" {
		t.Fatalf("requests = %#v, want one call with an empty dir", requests)
	}
}

// A non-Saker session keeps the tool registered but gets an explicit, local
// error instead of a guessed binary, a read file, or a leaked environment.
func TestExecuteWithoutToolEnvSakerBinIsAnExplicitError(t *testing.T) {
	t.Setenv("SAKER_BIN", testBinary(t))
	t.Setenv("SAKER_AUTH", "Authorization: Bearer ambient-secret")

	cases := []struct {
		name string
		ctx  func() context.Context
	}{
		{"no tool env", func() context.Context { return context.Background() }},
		{"empty bin", func() context.Context {
			return contextWithToolEnv("", "SAKER_BIN=", "SAKER_AUTH=Authorization: Bearer turn-secret", "SAKER_BATTLE=http://127.0.0.1:9/p/demo/api")
		}},
		{"blank bin", func() context.Context {
			return contextWithToolEnv("", "SAKER_BIN=   ", "SAKER_AUTH=Authorization: Bearer turn-secret")
		}},
		{"other env only", func() context.Context {
			return contextWithToolEnv("", "SAKER_AUTH=Authorization: Bearer turn-secret", "SAKER_BATTLE=http://127.0.0.1:9/p/demo/api", "SAKER_SELF=in_self")
		}},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			run := func(context.Context, commandRequest) processResult {
				calls++
				return processResult{stdout: "should not run\n"}
			}
			tools := toolsByName(t, newTools(run, time.Second))
			result, err := tools[boardToolName].Execute(test.ctx(), `{}`)
			if err != nil {
				t.Fatalf("Execute returned error: %v", err)
			}
			if calls != 0 {
				t.Fatalf("runner was called %d times without a ToolEnv SAKER_BIN", calls)
			}
			if result == nil || !result.IsError {
				t.Fatalf("missing Saker environment was not an error: %#v", result)
			}
			text := coretool.ResultText(result)
			for _, want := range []string{"没有 Saker 只读环境", "SAKER_BIN", "Saker 会话", "未读取任何数据"} {
				if !strings.Contains(text, want) {
					t.Errorf("error text %q is missing %q", text, want)
				}
			}
			for _, leak := range []string{"turn-secret", "ambient-secret", "Authorization: Bearer", "127.0.0.1:9", "in_self"} {
				if strings.Contains(text, leak) {
					t.Errorf("error text %q leaked environment value %q", text, leak)
				}
			}
		})
	}
}

func TestExecuteSuccessReturnsStdoutVerbatim(t *testing.T) {
	stdout := "type=project\tpaused=false\n" +
		"type=counts\tscope=intents\ttotal=3\n" +
		"truncated=true\n" +
		"dropped=2\n" +
		"has_more=true\n" +
		"next_cursor=\n"
	var requests []commandRequest
	run := func(_ context.Context, req commandRequest) processResult {
		requests = append(requests, req)
		return processResult{stdout: stdout}
	}
	result, err := toolsByName(t, newTools(run, time.Second))[boardToolName].Execute(contextWithToolEnv("", "SAKER_BIN=/turn/saker"), `{}`)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if result.IsError {
		t.Fatalf("success was marked as error: %s", coretool.ResultText(result))
	}
	if got := coretool.ResultText(result); got != stdout {
		t.Fatalf("stdout changed:\ngot  %q\nwant %q", got, stdout)
	}
	if len(requests) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(requests))
	}
}

func TestExecuteNonZeroPreservesExitCodeStderrAndStdout(t *testing.T) {
	const token = "Authorization: Bearer turn-secret"
	ctx := contextWithToolEnv("", "SAKER_BIN=/turn/saker", "SAKER_AUTH="+token)

	t.Run("stderr and stdout", func(t *testing.T) {
		run := func(context.Context, commandRequest) processResult {
			return processResult{
				stdout:   "type=counts\tscope=facts\ttotal=1\ntruncated=false\n",
				stderr:   "error=invalid_args --limit 必须是非负整数\n",
				exitCode: 2,
			}
		}
		result, err := toolsByName(t, newTools(run, time.Second))[focusToolName].Execute(ctx, `{"limit":1}`)
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}
		if !result.IsError {
			t.Fatal("non-zero exit was not an error")
		}
		text := coretool.ResultText(result)
		for _, want := range []string{"saker_focus", "执行失败（exit code 2）", "stderr:", "error=invalid_args --limit 必须是非负整数", "stdout:", "type=counts\tscope=facts\ttotal=1", "truncated=false"} {
			if !strings.Contains(text, want) {
				t.Errorf("error text %q is missing %q", text, want)
			}
		}
		if strings.Index(text, "stderr:") > strings.Index(text, "stdout:") {
			t.Errorf("stderr should come before stdout in %q", text)
		}
		for _, leak := range []string{"turn-secret", "Authorization: Bearer", "/turn/saker"} {
			if strings.Contains(text, leak) {
				t.Errorf("error text %q leaked %q", text, leak)
			}
		}
	})

	t.Run("stderr only", func(t *testing.T) {
		run := func(context.Context, commandRequest) processResult {
			return processResult{stderr: "error=request 连不上控制面：dial tcp 127.0.0.1:9: connectex refused\n", exitCode: 1}
		}
		result, err := toolsByName(t, newTools(run, time.Second))[changesToolName].Execute(ctx, `{}`)
		if err != nil || !result.IsError {
			t.Fatalf("Execute = %v, %v", coretool.ResultText(result), err)
		}
		text := coretool.ResultText(result)
		if !strings.Contains(text, "执行失败（exit code 1）") || !strings.Contains(text, "error=request 连不上控制面") {
			t.Fatalf("failure cause was lost: %q", text)
		}
		if strings.Contains(text, "stdout:") {
			t.Fatalf("empty stdout was printed: %q", text)
		}
	})

	t.Run("silent non-zero", func(t *testing.T) {
		run := func(context.Context, commandRequest) processResult {
			return processResult{exitCode: 7}
		}
		result, err := toolsByName(t, newTools(run, time.Second))[wakeToolName].Execute(ctx, `{}`)
		if err != nil || !result.IsError {
			t.Fatalf("empty output with a non-zero exit was not an error: %v, %v", result, err)
		}
		text := coretool.ResultText(result)
		if !strings.Contains(text, "执行失败（exit code 7）") || !strings.Contains(text, "CLI 没有输出") {
			t.Fatalf("silent failure text = %q", text)
		}
	})
}

func TestExecuteStartFailureIsReported(t *testing.T) {
	ctx := contextWithToolEnv("", "SAKER_BIN=/turn/saker", "SAKER_AUTH=Authorization: Bearer turn-secret")

	t.Run("runner start error", func(t *testing.T) {
		run := func(context.Context, commandRequest) processResult {
			return processResult{startErr: errors.New("exec: no such file or directory")}
		}
		result, err := toolsByName(t, newTools(run, time.Second))[readinessToolName].Execute(ctx, `{}`)
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}
		if !result.IsError {
			t.Fatal("start failure was not an error")
		}
		text := coretool.ResultText(result)
		for _, want := range []string{"无法启动 Saker 只读 CLI", "exec: no such file or directory", "未读取任何数据"} {
			if !strings.Contains(text, want) {
				t.Errorf("error text %q is missing %q", text, want)
			}
		}
		if strings.Contains(text, "turn-secret") {
			t.Fatalf("error text leaked SAKER_AUTH: %q", text)
		}
	})

	t.Run("missing executable", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "saker-does-not-exist")
		missingCtx := contextWithToolEnv("", "SAKER_BIN="+missing, "SAKER_AUTH=Authorization: Bearer turn-secret")
		result, err := toolsByName(t, newTools(defaultCommandRunner, 2*time.Second))[boardToolName].Execute(missingCtx, `{}`)
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}
		if !result.IsError {
			t.Fatalf("missing executable was not an error: %s", coretool.ResultText(result))
		}
		text := coretool.ResultText(result)
		if !strings.Contains(text, "无法启动 Saker 只读 CLI") {
			t.Fatalf("missing executable text = %q", text)
		}
		if strings.Contains(text, "turn-secret") {
			t.Fatalf("error text leaked SAKER_AUTH: %q", text)
		}
	})
}

// Cancelling the turn context must stop the CLI child and report cancellation,
// not a normal non-zero CLI answer.
func TestExecuteCancelStopsTheCLI(t *testing.T) {
	exe := testBinary(t)
	tools := newTools(defaultCommandRunner, 5*time.Second)
	base := contextWithToolEnv("",
		helperProcessEnv+"=1",
		helperModeEnv+"=sleep",
		"SAKER_BIN="+exe,
		"SAKER_AUTH=Authorization: Bearer turn-secret",
	)
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	go func() {
		time.Sleep(250 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	result, err := tools[0].Execute(ctx, `{}`)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !result.IsError {
		t.Fatalf("canceled call was not an error: %s", coretool.ResultText(result))
	}
	text := coretool.ResultText(result)
	for _, want := range []string{"执行未完成", "context canceled"} {
		if !strings.Contains(text, want) {
			t.Errorf("cancel error %q is missing %q", text, want)
		}
	}
	if strings.Contains(text, "turn-secret") {
		t.Fatalf("cancel error leaked SAKER_AUTH: %q", text)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("cancel took %s; the helper child was not stopped", elapsed)
	}
}

// The per-call deadline terminates the CLI and reports a timeout, not a CLI
// failure the model could mistake for a reading.
func TestExecuteTimeoutStopsTheCLI(t *testing.T) {
	exe := testBinary(t)
	ctx := contextWithToolEnv("",
		helperProcessEnv+"=1",
		helperModeEnv+"=sleep",
		"SAKER_BIN="+exe,
		"SAKER_AUTH=Authorization: Bearer turn-secret",
	)
	tools := newTools(defaultCommandRunner, 300*time.Millisecond)
	started := time.Now()
	result, err := tools[0].Execute(ctx, `{}`)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !result.IsError {
		t.Fatalf("timed-out call was not an error: %s", coretool.ResultText(result))
	}
	text := coretool.ResultText(result)
	for _, want := range []string{"执行超时", "已终止 CLI 进程"} {
		if !strings.Contains(text, want) {
			t.Errorf("timeout error %q is missing %q", text, want)
		}
	}
	if strings.Contains(text, "turn-secret") {
		t.Fatalf("timeout error leaked SAKER_AUTH: %q", text)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("timeout took %s; the helper child was not stopped", elapsed)
	}
}

// The CLI makes one HTTP request per read in most verbs, but wake reads three
// resources and facts --ids reads one fact per id. The outer deadline must
// cover those sequential requests (the CLI's own HTTP timeout is 30s each)
// instead of killing a legitimate batch at the 60s single-request budget, and
// it must stay bounded for long batches.
func TestOperationTimeoutBudgetsForSequentialCLIRequests(t *testing.T) {
	cases := []struct {
		name  string
		base  time.Duration
		verb  string
		flags []string
		want  time.Duration
	}{
		{"board single request", defaultTimeout, boardTopic, nil, 60 * time.Second},
		{"focus single request", defaultTimeout, focusTopic, []string{"--intent", "in_1"}, 60 * time.Second},
		{"changes single request", defaultTimeout, changesTopic, []string{"--since", "3"}, 60 * time.Second},
		{"playbooks id single request", defaultTimeout, playbooksTopic, []string{"--id", "pb_1"}, 60 * time.Second},
		{"kb search single request", defaultTimeout, kbTopic, []string{"--q", "relay"}, 60 * time.Second},
		{"kb id single request", defaultTimeout, kbTopic, []string{"--id", "kb_1"}, 60 * time.Second},
		{"facts list single request", defaultTimeout, factsTopic, nil, 60 * time.Second},
		{"facts one id single request", defaultTimeout, factsTopic, []string{"--ids", "f_1"}, 60 * time.Second},
		{"wake three requests", defaultTimeout, wakeTopic, nil, 120 * time.Second},
		{"wake three requests with intent", defaultTimeout, wakeTopic, []string{"--intent", "in_1"}, 120 * time.Second},
		{"facts two ids", defaultTimeout, factsTopic, []string{"--ids", "f_1,f_2"}, 90 * time.Second},
		{"facts three ids", defaultTimeout, factsTopic, []string{"--ids", "f_1,f_2,f_3"}, 120 * time.Second},
		{"facts five ids", defaultTimeout, factsTopic, []string{"--ids", "f_1,f_2,f_3,f_4,f_5"}, 180 * time.Second},
		{"facts nine ids at cap", defaultTimeout, factsTopic, []string{"--ids", "1,2,3,4,5,6,7,8,9"}, 5 * time.Minute},
		{"facts ten ids stay capped", defaultTimeout, factsTopic, []string{"--ids", "1,2,3,4,5,6,7,8,9,10"}, 5 * time.Minute},
		{"facts huge batch stays capped", defaultTimeout, factsTopic, []string{"--ids", strings.Repeat("f_1,", 200) + "f_1"}, 5 * time.Minute},
		// The injected timeout scales the whole budget, so timeout tests can
		// exercise multi-request behavior without waiting minutes.
		{"wake scales with injected base", 2 * time.Second, wakeTopic, nil, 4 * time.Second},
		{"facts two ids scales with injected base", 2 * time.Second, factsTopic, []string{"--ids", "f_1,f_2"}, 3 * time.Second},
		{"base above cap is not shortened", 6 * time.Minute, boardTopic, nil, 6 * time.Minute},
		{"multi-request base above cap stays at base", 6 * time.Minute, wakeTopic, nil, 6 * time.Minute},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := operationTimeout(test.base, test.verb, test.flags); got != test.want {
				t.Errorf("operationTimeout(%s, %v) = %s, want %s", test.verb, test.flags, got, test.want)
			}
		})
	}
}

// The 5-minute total budget on a facts --ids batch is a cap, not a suggestion:
// when the batch reaches that cap and still times out, the error must point at
// splitting or reading one id at a time. Smaller batches and wake (which cannot
// be split by id) must not get that advice.
func TestFactsTimeoutErrorSuggestsSplittingOnlyWhenBatchBudgetIsCapped(t *testing.T) {
	cases := []struct {
		name       string
		verb       string
		flags      []string
		wantBudget time.Duration
		wantSplit  bool
	}{
		{"facts five ids below cap", factsTopic, []string{"--ids", "f_1,f_2,f_3,f_4,f_5"}, 180 * time.Second, false},
		{"facts eight ids below cap", factsTopic, []string{"--ids", "1,2,3,4,5,6,7,8"}, 270 * time.Second, false},
		{"facts nine ids at cap", factsTopic, []string{"--ids", "1,2,3,4,5,6,7,8,9"}, 5 * time.Minute, true},
		{"facts ten ids capped", factsTopic, []string{"--ids", "1,2,3,4,5,6,7,8,9,10"}, 5 * time.Minute, true},
		{"facts list has no batch to split", factsTopic, nil, defaultTimeout, false},
		{"wake is not an id batch", wakeTopic, nil, 120 * time.Second, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			plan := operationTimeoutPlan(defaultTimeout, test.verb, test.flags)
			if plan.budget != test.wantBudget || plan.splitBatch != test.wantSplit {
				t.Fatalf("operationTimeoutPlan = {budget:%s splitBatch:%v}, want {%s %v}",
					plan.budget, plan.splitBatch, test.wantBudget, test.wantSplit)
			}
			expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()
			result := newExecutor(nil, defaultTimeout).interpret(context.Background(), expired, factsToolName, plan, processResult{})
			if result == nil || !result.IsError {
				t.Fatalf("expired deadline was not an error: %#v", result)
			}
			text := coretool.ResultText(result)
			if !strings.Contains(text, "执行超时") || !strings.Contains(text, plan.budget.String()) {
				t.Errorf("timeout text %q does not state the effective budget %s", text, plan.budget)
			}
			hasSplitHint := strings.Contains(text, "拆批或逐个 id 读取")
			if hasSplitHint != test.wantSplit {
				t.Errorf("timeout text split hint = %v, want %v: %q", hasSplitHint, test.wantSplit, text)
			}
		})
	}
}

// A multi-request CLI that runs past the single-request budget must not be
// killed early when the operation has a scaled budget. wake (3 requests) and
// facts --ids (one per id) both outlive base here and must complete; the old
// fixed base deadline would have terminated the fake CLI.
func TestExecuteGivesMultiRequestCLITheirScaledBudget(t *testing.T) {
	const base = time.Second
	const delay = 1100 * time.Millisecond
	cases := []struct {
		name   string
		tool   string
		args   string
		budget time.Duration
	}{
		{"wake", wakeToolName, `{}`, 2 * time.Second},
		{"facts two ids", factsToolName, `{"ids":["f_1","f_2"]}`, 1500 * time.Millisecond},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			run := func(ctx context.Context, _ commandRequest) processResult {
				calls++
				deadline, ok := ctx.Deadline()
				if !ok {
					t.Fatal("runner context has no deadline")
				}
				remaining := time.Until(deadline)
				if remaining > test.budget || remaining < test.budget-250*time.Millisecond {
					t.Errorf("runner deadline leaves %s, want about %s", remaining, test.budget)
				}
				select {
				case <-time.After(delay):
					return processResult{stdout: "ok\n"}
				case <-ctx.Done():
					return processResult{startErr: ctx.Err()}
				}
			}
			tools := toolsByName(t, newTools(run, base))
			result, err := tools[test.tool].Execute(contextWithToolEnv("", "SAKER_BIN=/turn/saker"), test.args)
			if err != nil {
				t.Fatalf("Execute returned error: %v", err)
			}
			if result.IsError {
				t.Fatalf("multi-request CLI was killed before its scaled budget: %s", coretool.ResultText(result))
			}
			if calls != 1 {
				t.Fatalf("runner calls = %d, want 1", calls)
			}
			if got := coretool.ResultText(result); got != "ok\n" {
				t.Fatalf("stdout = %q, want ok", got)
			}
		})
	}
}

// The real process boundary: a helper executable receives the mapped argv, the
// per-turn environment layered over the ambient one, and the turn work dir.
func TestExecuteRealProcessRoundTrip(t *testing.T) {
	exe := testBinary(t)
	t.Setenv("SAKERREAD_TEST_MODE", "ambient-mode")
	t.Setenv("SAKERREAD_TEST_AMBIENT", "ambient-ok")
	t.Setenv("SAKER_BATTLE", "http://ambient.invalid/p/demo/api")
	t.Setenv("SAKER_AUTH", "Authorization: Bearer ambient-secret")

	workDir := t.TempDir()
	const token = "Authorization: Bearer turn-secret-token"
	ctx := contextWithToolEnv(workDir,
		helperProcessEnv+"=1",
		helperModeEnv+"=capture",
		// Saker exports SAKER_BIN with forward slashes (filepath.ToSlash) so the
		// session shell can use it; the native path must accept that spelling too.
		"SAKER_BIN="+filepath.ToSlash(exe),
		"SAKER_AUTH="+token,
		"SAKER_BATTLE=http://127.0.0.1:9/p/demo/api",
		"SAKER_SELF=in_self",
	)
	tool := toolsByName(t, newTools(defaultCommandRunner, 5*time.Second))[focusToolName]
	result, err := tool.Execute(ctx, `{"layer":"cold","limit":5,"cursor":"c1"}`)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if result.IsError {
		t.Fatalf("helper run failed: %s", coretool.ResultText(result))
	}
	text := coretool.ResultText(result)
	if strings.Contains(text, "turn-secret-token") {
		t.Fatalf("tool output leaked SAKER_AUTH: %q", text)
	}
	var observed struct {
		Args        []string `json:"args"`
		Cwd         string   `json:"cwd"`
		Ambient     string   `json:"ambient"`
		Battle      string   `json:"battle"`
		Self        string   `json:"self"`
		AuthPresent bool     `json:"auth_present"`
		AuthSHA256  string   `json:"auth_sha256"`
	}
	if err := json.Unmarshal([]byte(text), &observed); err != nil {
		t.Fatalf("helper output is not the captured JSON: %q (%v)", text, err)
	}
	wantArgs := []string{"focus", "--layer", "cold", "--limit", "5", "--cursor", "c1"}
	if !slices.Equal(observed.Args, wantArgs) {
		t.Errorf("helper argv = %v, want %v", observed.Args, wantArgs)
	}
	if !samePath(observed.Cwd, workDir) {
		t.Errorf("helper cwd = %q, want %q", observed.Cwd, workDir)
	}
	if observed.Ambient != "ambient-ok" {
		t.Errorf("ambient environment was not inherited: %q", observed.Ambient)
	}
	if observed.Battle != "http://127.0.0.1:9/p/demo/api" {
		t.Errorf("per-turn SAKER_BATTLE did not override ambient: %q", observed.Battle)
	}
	if observed.Self != "in_self" {
		t.Errorf("per-turn SAKER_SELF = %q", observed.Self)
	}
	if !observed.AuthPresent || observed.AuthSHA256 != sha256Hex(token) {
		t.Errorf("per-turn SAKER_AUTH was not delivered verbatim: present=%v hash=%q", observed.AuthPresent, observed.AuthSHA256)
	}
}

// saker_kb crosses the same real process boundary: the mapped search/id flags
// reach the CLI, the per-turn environment and work dir are layered, and the
// unknown-id error text comes back instead of being replaced.
func TestKBExecuteRealProcessRoundTrip(t *testing.T) {
	exe := testBinary(t)
	workDir := t.TempDir()
	const token = "Authorization: Bearer turn-secret-token"
	cases := []struct {
		name string
		args string
		want []string
	}{
		{"search", `{"q":"kerberos relay","tag":"ad","limit":5,"offset":10}`, []string{"kb", "--q", "kerberos relay", "--tag", "ad", "--limit", "5", "--offset", "10"}},
		{"id", `{"id":"kb_1"}`, []string{"kb", "--id", "kb_1"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			ctx := contextWithToolEnv(workDir,
				helperProcessEnv+"=1",
				helperModeEnv+"=capture",
				"SAKER_BIN="+filepath.ToSlash(exe),
				"SAKER_AUTH="+token,
				"SAKER_BATTLE=http://127.0.0.1:9/p/demo/api",
			)
			tool := toolsByName(t, newTools(defaultCommandRunner, 5*time.Second))[kbToolName]
			result, err := tool.Execute(ctx, test.args)
			if err != nil {
				t.Fatalf("Execute returned error: %v", err)
			}
			if result.IsError {
				t.Fatalf("helper run failed: %s", coretool.ResultText(result))
			}
			text := coretool.ResultText(result)
			if strings.Contains(text, "turn-secret-token") {
				t.Fatalf("tool output leaked SAKER_AUTH: %q", text)
			}
			var observed struct {
				Args        []string `json:"args"`
				Cwd         string   `json:"cwd"`
				Battle      string   `json:"battle"`
				AuthPresent bool     `json:"auth_present"`
			}
			if err := json.Unmarshal([]byte(text), &observed); err != nil {
				t.Fatalf("helper output is not the captured JSON: %q (%v)", text, err)
			}
			if !slices.Equal(observed.Args, test.want) {
				t.Errorf("helper argv = %v, want %v", observed.Args, test.want)
			}
			if !samePath(observed.Cwd, workDir) {
				t.Errorf("helper cwd = %q, want %q", observed.Cwd, workDir)
			}
			if observed.Battle != "http://127.0.0.1:9/p/demo/api" {
				t.Errorf("per-turn SAKER_BATTLE = %q", observed.Battle)
			}
			if !observed.AuthPresent {
				t.Error("per-turn SAKER_AUTH was not delivered")
			}
		})
	}
}

// The same real process path preserves a non-zero exit's stderr and stdout and
// turns a silent non-zero exit into an error.
func TestExecuteRealProcessFailure(t *testing.T) {
	exe := testBinary(t)

	t.Run("stderr and stdout", func(t *testing.T) {
		ctx := contextWithToolEnv("",
			helperProcessEnv+"=1",
			helperModeEnv+"=fail",
			"SAKER_BIN="+exe,
			"SAKER_AUTH=Authorization: Bearer turn-secret",
		)
		result, err := toolsByName(t, newTools(defaultCommandRunner, 5*time.Second))[factsToolName].Execute(ctx, `{"ids":["a","b"]}`)
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}
		if !result.IsError {
			t.Fatalf("helper failure was not an error: %s", coretool.ResultText(result))
		}
		text := coretool.ResultText(result)
		for _, want := range []string{"执行失败（exit code 2）", "stderr:", "error=invalid_args --limit 必须是非负整数", "stdout:", "type=counts\tscope=facts\ttotal=1"} {
			if !strings.Contains(text, want) {
				t.Errorf("failure text %q is missing %q", text, want)
			}
		}
		if strings.Contains(text, "turn-secret") {
			t.Fatalf("failure text leaked SAKER_AUTH: %q", text)
		}
	})

	t.Run("silent non-zero", func(t *testing.T) {
		ctx := contextWithToolEnv("",
			helperProcessEnv+"=1",
			helperModeEnv+"=silent-fail",
			"SAKER_BIN="+exe,
		)
		result, err := toolsByName(t, newTools(defaultCommandRunner, 5*time.Second))[changesToolName].Execute(ctx, `{}`)
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}
		if !result.IsError {
			t.Fatalf("silent non-zero exit was not an error: %s", coretool.ResultText(result))
		}
		text := coretool.ResultText(result)
		if !strings.Contains(text, "执行失败（exit code 3）") || !strings.Contains(text, "CLI 没有输出") {
			t.Fatalf("silent failure text = %q", text)
		}
	})
}
