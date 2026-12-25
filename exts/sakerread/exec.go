package sakerread

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	aop "github.com/chainreactors/cyber/aop"
	"github.com/chainreactors/cyber/core/operation"
	coretool "github.com/chainreactors/cyber/core/tool"
)

const (
	// defaultTimeout is the budget for a read verb that makes one HTTP request.
	// The CLI's own HTTP timeout is 30s and its output is capped (16 KiB, wake
	// 32 KiB), so 60s leaves startup/parse margin. Multi-request verbs get one
	// extra request budget per additional sequential request; see
	// operationTimeout.
	defaultTimeout = 60 * time.Second

	// maxOperationTimeout bounds the scaled multi-request budget. A long ids
	// batch gets enough time for its sequential per-id reads without letting a
	// pathological call hold the turn for tens of minutes; a batch larger than
	// this budget allows must be split or read one id at a time.
	maxOperationTimeout = 5 * time.Minute

	// toolEnvBinKey is the per-turn variable the Saker session supplies with the
	// absolute path of the saker executable. The host process environment is
	// deliberately not consulted for it: a non-Saker session must get the
	// explicit "no Saker environment" error rather than run an unrelated binary.
	toolEnvBinKey = "SAKER_BIN"
)

// commandRequest is one resolved CLI invocation: the executable and flags built
// from the tool arguments, plus the per-turn environment and workspace. It
// carries no secret of its own; the environment is only handed to the child.
type commandRequest struct {
	path string
	args []string
	env  []string
	dir  string
}

// processResult keeps the CLI's two streams and how the process ended. exitCode
// is meaningful only when startErr is nil; a non-zero exit may follow a partial
// stdout and/or stderr, and both are kept for the model.
type processResult struct {
	stdout   string
	stderr   string
	exitCode int
	startErr error
}

// commandRunner is the replaceable process boundary. Production uses
// defaultCommandRunner (exec.CommandContext); tests substitute it to observe
// the exact argv, environment and directory without launching Saker.
type commandRunner func(context.Context, commandRequest) processResult

// defaultCommandRunner runs the real Saker read verb under the turn context.
// Per-turn ToolEnv is layered over os.Environ and handed to the child only; it
// is never logged, copied into the result, or written back to the process.
func defaultCommandRunner(ctx context.Context, req commandRequest) processResult {
	cmd := exec.CommandContext(ctx, req.path, req.args...)
	cmd.Env = req.env
	cmd.Dir = req.dir
	// Read verbs never read stdin; leaving it nil gives the child an empty
	// stream instead of the host's, so a stuck read cannot wait on the turn.
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	result := processResult{stdout: stdout.String(), stderr: stderr.String()}
	if err == nil {
		return result
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		result.exitCode = exitErr.ExitCode()
		return result
	}
	// Anything that is not an exit status (missing binary, permission, invalid
	// working directory) is a start failure: there is no CLI error text.
	result.startErr = err
	return result
}

// executor holds the process boundary and the per-call deadline. It is
// stateless between calls, so one instance can serve concurrent tool calls.
type executor struct {
	run     commandRunner
	timeout time.Duration
}

func newExecutor(run commandRunner, timeout time.Duration) *executor {
	if run == nil {
		run = defaultCommandRunner
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return &executor{run: run, timeout: timeout}
}

// execute resolves the Saker environment for this turn and runs one read verb.
// The bin path comes from the per-turn ToolEnv only. On failure the returned
// text carries the exit status and the CLI's stderr (and stdout when non-empty)
// so the failure cause survives; nothing from the environment is echoed.
func (e *executor) execute(ctx context.Context, tool, verb string, flags []string) *aop.ToolResult {
	if ctx == nil {
		ctx = context.Background()
	}
	perTurn := operation.ToolEnvFromContext(ctx)
	bin := toolEnvValue(perTurn, toolEnvBinKey)
	if bin == "" {
		return coretool.ErrorResult(fmt.Sprintf(
			"%s 无法执行：当前会话没有 Saker 只读环境（%s 未设置或为空）。本工具只在 Saker 会话中可用；非 Saker 会话请改用已有 CLI 兜底。本次未读取任何数据。\n",
			tool, toolEnvBinKey))
	}
	request := commandRequest{
		path: bin,
		args: append([]string{verb}, flags...),
		env:  mergedEnvironment(os.Environ(), perTurn),
		dir:  operation.WorkDirFromContext(ctx, ""),
	}
	plan := operationTimeoutPlan(e.timeout, verb, flags)
	runCtx := ctx
	if plan.budget > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, plan.budget)
		defer cancel()
	}
	result := e.run(runCtx, request)
	return e.interpret(ctx, runCtx, tool, plan, result)
}

// timeoutPlan is the per-call deadline plus whether the call is a multi-id
// facts batch that reached the cap and must be split on timeout.
type timeoutPlan struct {
	budget     time.Duration
	splitBatch bool
}

// operationTimeout scales the deadline for the CLI's sequential HTTP requests.
// One request gets base (by default 60s: the CLI's 30s HTTP timeout plus
// startup margin); every additional sequential request gets base/2 (30s by
// default). wake reads board, focus and readiness (three requests), and facts
// --ids reads one fact per id; every other verb makes one request. The result
// is capped at maxOperationTimeout (or at base when a caller supplied a larger
// budget) so a large batch stays bounded.
func operationTimeout(base time.Duration, verb string, flags []string) time.Duration {
	return operationTimeoutPlan(base, verb, flags).budget
}

// operationTimeoutPlan also records when a facts --ids batch is at or above the
// 5-minute total cap, so a timeout error can tell the model to split the batch
// or read one id at a time instead of retrying the same oversized call.
func operationTimeoutPlan(base time.Duration, verb string, flags []string) timeoutPlan {
	requests := requestCount(verb, flags)
	raw := base
	if requests > 1 {
		raw += time.Duration(requests-1) * (base / 2)
	}
	limit := maxOperationTimeout
	if base > limit {
		limit = base
	}
	budget := raw
	if budget > limit {
		budget = limit
	}
	return timeoutPlan{
		budget:     budget,
		splitBatch: verb == factsTopic && requests > 1 && raw >= maxOperationTimeout,
	}
}

// requestCount returns how many sequential HTTP requests the CLI makes for the
// resolved verb and flags. wake always reads the board and may also read focus
// and readiness (intent can come from SAKER_SELF rather than --intent), so it
// is budgeted for all three. facts with ids makes one read per id; its list
// mode and every other verb make one request.
func requestCount(verb string, flags []string) int {
	switch verb {
	case wakeTopic:
		return 3
	case factsTopic:
		for i := 0; i+1 < len(flags); i++ {
			if flags[i] != "--ids" {
				continue
			}
			ids := strings.TrimSpace(flags[i+1])
			if ids == "" {
				return 1
			}
			return strings.Count(ids, ",") + 1
		}
		return 1
	default:
		return 1
	}
}

// interpret turns the process outcome into the model-visible result. Context
// cancellation and the per-call deadline are checked before the exit status:
// exec.CommandContext kills the child when either fires, and the resulting
// non-zero exit status is not a CLI answer.
func (e *executor) interpret(parent, runCtx context.Context, tool string, plan timeoutPlan, result processResult) *aop.ToolResult {
	if err := parent.Err(); err != nil {
		return failureResult(tool, "执行未完成："+contextFailureLabel(err)+"。", result)
	}
	if err := runCtx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			headline := fmt.Sprintf("执行超时（本次操作预算 %s），已终止 CLI 进程，本次读取未完成。", plan.budget)
			if plan.splitBatch {
				headline += " 本次多 id 批量读取已达到总预算上限，请拆批或逐个 id 读取。"
			}
			return failureResult(tool, headline, result)
		}
		return failureResult(tool, "执行已取消（context canceled），本次读取未完成。", result)
	}
	if result.startErr != nil {
		return coretool.ErrorResult(fmt.Sprintf("%s 无法启动 Saker 只读 CLI：%v。本次未读取任何数据。\n", tool, result.startErr))
	}
	if result.exitCode != 0 {
		return failureResult(tool, fmt.Sprintf("执行失败（exit code %d）。", result.exitCode), result)
	}
	return coretool.TextResult(result.stdout)
}

func contextFailureLabel(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "上下文已到期（context deadline exceeded）"
	case errors.Is(err, context.Canceled):
		return "已取消（context canceled）"
	default:
		return "已中断（" + err.Error() + "）"
	}
}

// failureResult keeps the CLI's own error text. The headline says what went
// wrong; stderr and (when non-empty) stdout are appended verbatim so an
// `error=…` line or a partial `truncated=…` trailer is not lost. A silent
// non-zero exit still returns an error because the exit code is in the
// headline.
func failureResult(tool, headline string, result processResult) *aop.ToolResult {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", tool, headline)
	appendStream(&b, "stderr", result.stderr)
	appendStream(&b, "stdout", result.stdout)
	if strings.TrimSpace(result.stderr) == "" && strings.TrimSpace(result.stdout) == "" {
		b.WriteString("CLI 没有输出。\n")
	}
	return coretool.ErrorResult(b.String())
}

func appendStream(b *strings.Builder, name, text string) {
	text = strings.TrimRight(text, "\r\n")
	if strings.TrimSpace(text) == "" {
		return
	}
	fmt.Fprintf(b, "%s:\n%s\n", name, text)
}

// toolEnvValue returns the last value for key in a KEY=VALUE list, trimmed.
// Later entries win, matching how os/exec resolves duplicate names when the
// child is started; an explicit empty value clears an earlier one.
func toolEnvValue(env []string, key string) string {
	value := ""
	for _, item := range env {
		name, val, ok := strings.Cut(item, "=")
		if !ok || name != key {
			continue
		}
		value = val
	}
	return strings.TrimSpace(value)
}

// mergedEnvironment returns os.Environ with per-turn ToolEnv layered on top
// (same-name keys replaced), sorted for a deterministic child environment. It
// copies what it needs and never mutates either input. Windows environment
// names are case-insensitive, so PATH and Path are the same key there.
func mergedEnvironment(ambient, perTurn []string) []string {
	type binding struct{ key, value string }
	bindings := make(map[string]binding, len(ambient)+len(perTurn))
	canonical := func(key string) string {
		if runtime.GOOS == "windows" {
			return strings.ToUpper(key)
		}
		return key
	}
	add := func(items []string) {
		for _, item := range items {
			key, value, ok := strings.Cut(item, "=")
			if !ok || key == "" {
				continue
			}
			bindings[canonical(key)] = binding{key: key, value: value}
		}
	}
	add(ambient)
	add(perTurn)
	keys := make([]string, 0, len(bindings))
	for key := range bindings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		item := bindings[key]
		out = append(out, item.key+"="+item.value)
	}
	return out
}
