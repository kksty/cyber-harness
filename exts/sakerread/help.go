package sakerread

import (
	"context"
	"fmt"
	"os"
	"strings"

	aop "github.com/chainreactors/cyber/aop"
	coretool "github.com/chainreactors/cyber/core/tool"
)

// readHelpEnvKey selects how much of the read-tool contract stays resident.
// Only the exact value "layered" switches modes; unset, empty and every other
// value keep the full descriptions, so a typo cannot silently change what the
// model sees. The extension reads it once in Load, so the mode is fixed for the
// lifetime of a loaded session.
const readHelpEnvKey = "SAKER_READ_HELP"

type readHelpMode string

const (
	readHelpModeFull    readHelpMode = "full"
	readHelpModeLayered readHelpMode = "layered"
)

// readHelpModeFromEnv maps a SAKER_READ_HELP value to a help mode. Everything
// except the exact value "layered" keeps the existing full contract.
func readHelpModeFromEnv(value string) readHelpMode {
	if value == string(readHelpModeLayered) {
		return readHelpModeLayered
	}
	return readHelpModeFull
}

func currentReadHelpMode() readHelpMode {
	return readHelpModeFromEnv(os.Getenv(readHelpEnvKey))
}

// helpToolDescription stays short on purpose: the tool only looks up a contract
// this binary already carries; it does not call the CLI or read any ledger. It
// names the edge cases where the resident short contract is not enough, so the
// model has a concrete reason to look up the full one. In layered mode every
// read tool keeps a short resident description and this lookup returns that
// tool's complete text.
const helpToolDescription = "查看 Saker 只读工具的完整契约（用途、参数、输出与续读）。只读本地：只返回文本，不调用 Saker CLI、不读取账本，也不依赖环境。遇 blocked、跨页版本变化、多 id 预览、错误等边界或不确定怎么续读时，先查对应 topic。topic 必填，可选值：board、wake、focus、facts、changes、readiness、playbooks、kb。"

type helpArgs struct {
	Topic string `json:"topic" jsonschema:"description=要查看完整契约的读工具 topic,enum=board,enum=wake,enum=focus,enum=facts,enum=changes,enum=readiness,enum=playbooks,enum=kb"`
}

// helpTool serves the full contract of one read tool from the same description
// constants those tools carry in full mode. There is no second copy, so the
// full-mode contract, the layered resident pointer and the on-demand contract
// cannot drift apart; and because the lookup is local, it never needs
// SAKER_BIN, SAKER_AUTH or the ledger.
type helpTool struct{}

func newHelpTool() *helpTool { return &helpTool{} }

func (t *helpTool) Name() string        { return helpToolName }
func (t *helpTool) Description() string { return helpToolDescription }

func (t *helpTool) Definition() *aop.ToolDefinition {
	return coretool.Def(t.Name(), t.Description(), helpArgs{})
}

func (t *helpTool) Execute(_ context.Context, arguments string) (*aop.ToolResult, error) {
	args, err := decodeArgs[helpArgs](arguments)
	if err != nil {
		return invalidArgumentsResult(helpToolName, err), nil
	}
	topic := strings.TrimSpace(args.Topic)
	if topic == "" {
		return invalidArgumentsResult(helpToolName, fmt.Errorf("topic 必填；可选值：%s", helpTopicList())), nil
	}
	contract, ok := readToolContract(topic)
	if !ok {
		return invalidArgumentsResult(helpToolName, fmt.Errorf("未知 topic %q；可选值：%s", args.Topic, helpTopicList())), nil
	}
	return coretool.TextResult(contract), nil
}

// helpTopicList renders the valid topics in fixed order for errors.
func helpTopicList() string {
	return strings.Join(readToolTopics, "、")
}

// readToolContract returns the full-mode description text of the read tool for
// topic. The returned string is exactly the description the tool carries in
// full mode and what saker_help returns in layered mode: no wrapper, no trailer
// and no CLI output are added, so the answer is the single source of truth for
// the complete contract.
func readToolContract(topic string) (string, bool) {
	switch topic {
	case boardTopic:
		return boardToolDescription, true
	case wakeTopic:
		return wakeToolDescription, true
	case focusTopic:
		return focusToolDescription, true
	case factsTopic:
		return factsToolDescription, true
	case changesTopic:
		return changesToolDescription, true
	case readinessTopic:
		return readinessToolDescription, true
	case playbooksTopic:
		return playbooksToolDescription, true
	case kbTopic:
		return kbToolDescription, true
	default:
		return "", false
	}
}
