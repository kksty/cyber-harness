package sakertime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	timeToolName = "saker_time"

	// defaultTimeout covers the Saker CLI's own 30s HTTP timeout plus startup
	// margin. The verb makes one control-plane request.
	defaultTimeout = 60 * time.Second

	// toolEnvBinKey is the per-turn variable the Saker session supplies with the
	// absolute path of the saker executable. The host process environment is
	// deliberately not consulted, so a non-Saker session gets the explicit
	// "no Saker time environment" error rather than a guessed local clock.
	toolEnvBinKey = "SAKER_BIN"
)

const timeToolDescription = "读取 Saker 控制面的权威当前时间（只读、无参数）。调用 `$SAKER_BIN time`，返回服务端 JSON：now（RFC3339，带时区偏移）、timezone、zone、unix_ms、utc_offset_seconds。这是 Saker 控制面时钟，不是目标系统时钟；同一 Saker 项目的指挥官与执行者读到同一个时钟。它只是一次即时读数，不设置截止、不启动提醒，也不要求在每轮固定调用。参数只接受空对象 `{}`（或省略参数）；未知参数会被拒绝。不是分页工具，没有 truncated/dropped/has_more/next_cursor，也不写账本。仅 Saker 会话可用；缺 SAKER_BIN 等环境、CLI 非 0 退出、超时或取消都会返回明确错误文本，不能把错误当作当前时间。"

type timeArgs struct{}

type commandRequest struct {
	path string
	args []string
	env  []string
	dir  string
}

type processResult struct {
	stdout   string
	stderr   string
	exitCode int
	startErr error
}

type commandRunner func(context.Context, commandRequest) processResult

// defaultCommandRunner runs the Saker CLI under the turn context. Per-turn
// ToolEnv is layered over os.Environ and handed only to the child.
func defaultCommandRunner(ctx context.Context, req commandRequest) processResult {
	cmd := exec.CommandContext(ctx, req.path, req.args...)
	cmd.Env = req.env
	cmd.Dir = req.dir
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
	result.startErr = err
	return result
}

type timeTool struct {
	run     commandRunner
	timeout time.Duration
}

func newTimeTool(run commandRunner, timeout time.Duration) *timeTool {
	if run == nil {
		run = defaultCommandRunner
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return &timeTool{run: run, timeout: timeout}
}

func (t *timeTool) Name() string        { return timeToolName }
func (t *timeTool) Description() string { return timeToolDescription }

func (t *timeTool) Definition() *aop.ToolDefinition {
	return coretool.Def(timeToolName, timeToolDescription, timeArgs{})
}

func (t *timeTool) Execute(ctx context.Context, arguments string) (*aop.ToolResult, error) {
	if err := decodeTimeArgs(arguments); err != nil {
		return coretool.ErrorResult(fmt.Sprintf("%s 参数无效：%v。本次未读取时间。\n", timeToolName, err)), nil
	}
	return t.execute(ctx), nil
}

// decodeTimeArgs accepts only an empty object (or empty arguments). Unknown
// fields and trailing content are rejected because saker_time has no
// parameters; a silently ignored field would hide a caller's wrong expectation
// about setting a timebox.
func decodeTimeArgs(arguments string) error {
	if strings.TrimSpace(arguments) == "" {
		return nil
	}
	var args timeArgs
	decoder := json.NewDecoder(strings.NewReader(arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			return fmt.Errorf("未知参数 %s", field)
		}
		return fmt.Errorf("参数 JSON 无效：%v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("参数 JSON 之后有多余内容")
	}
	return nil
}

func (t *timeTool) execute(ctx context.Context) *aop.ToolResult {
	if ctx == nil {
		ctx = context.Background()
	}
	perTurn := operation.ToolEnvFromContext(ctx)
	bin := toolEnvValue(perTurn, toolEnvBinKey)
	if bin == "" {
		return coretool.ErrorResult(fmt.Sprintf(
			"%s 无法执行：当前会话没有 Saker 时间环境（%s 未设置或为空）。本工具只在 Saker 会话中可用；非 Saker 会话请改用已有 CLI 或控制面接口兜底。本次未读取时间。\n",
			timeToolName, toolEnvBinKey))
	}
	request := commandRequest{
		path: bin,
		args: []string{"time"},
		env:  mergedEnvironment(os.Environ(), perTurn),
		dir:  operation.WorkDirFromContext(ctx, ""),
	}
	runCtx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	result := t.run(runCtx, request)
	return interpretTimeResult(ctx, runCtx, result)
}

func interpretTimeResult(parent, runCtx context.Context, result processResult) *aop.ToolResult {
	if err := parent.Err(); err != nil {
		return failureTimeResult("执行未完成："+timeContextFailureLabel(err)+"。", result)
	}
	if err := runCtx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return failureTimeResult("执行超时（本次操作预算已到），已终止 CLI 进程，本次未读取时间。", result)
		}
		return failureTimeResult("执行已取消（context canceled），本次未读取时间。", result)
	}
	if result.startErr != nil {
		return coretool.ErrorResult(fmt.Sprintf("%s 无法启动 Saker CLI：%v。本次未读取时间。\n", timeToolName, result.startErr))
	}
	if result.exitCode != 0 {
		return failureTimeResult(fmt.Sprintf("执行失败（exit code %d）。", result.exitCode), result)
	}
	if strings.TrimSpace(result.stdout) == "" {
		return coretool.ErrorResult(fmt.Sprintf("%s 没有输出：CLI 成功退出但没有返回时间 JSON。本次未读取到时间。\n", timeToolName))
	}
	return coretool.TextResult(result.stdout)
}

func timeContextFailureLabel(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "上下文已到期（context deadline exceeded）"
	case errors.Is(err, context.Canceled):
		return "已取消（context canceled）"
	default:
		return "已中断（" + err.Error() + "）"
	}
}

func failureTimeResult(headline string, result processResult) *aop.ToolResult {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", timeToolName, headline)
	appendTimeStream(&b, "stderr", result.stderr)
	appendTimeStream(&b, "stdout", result.stdout)
	if strings.TrimSpace(result.stderr) == "" && strings.TrimSpace(result.stdout) == "" {
		b.WriteString("CLI 没有输出。\n")
	}
	return coretool.ErrorResult(b.String())
}

func appendTimeStream(b *strings.Builder, name, text string) {
	text = strings.TrimRight(text, "\r\n")
	if strings.TrimSpace(text) == "" {
		return
	}
	fmt.Fprintf(b, "%s:\n%s\n", name, text)
}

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
