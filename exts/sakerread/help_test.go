package sakerread

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	coretool "github.com/chainreactors/cyber/core/tool"
)

// SAKER_READ_HELP is a load-time switch: only the exact value "layered" selects
// the short resident contract; unset, empty and every other value must keep the
// full descriptions so a misspelled value cannot silently change the
// model-visible surface.
func TestReadHelpModeFromEnvSelectsLayeredOnlyForExactValue(t *testing.T) {
	cases := []struct {
		value string
		want  readHelpMode
	}{
		{"", readHelpModeFull},
		{"full", readHelpModeFull},
		{"layered", readHelpModeLayered},
		{"LAYERED", readHelpModeFull},
		{" layered ", readHelpModeFull},
		{"layered=true", readHelpModeFull},
		{"1", readHelpModeFull},
		{"saker_help", readHelpModeFull},
	}
	for _, test := range cases {
		if got := readHelpModeFromEnv(test.value); got != test.want {
			t.Errorf("readHelpModeFromEnv(%q) = %q, want %q", test.value, got, test.want)
		}
	}
}

// saker_help is a short local lookup: its description says it only returns
// contracts, does not call the CLI or read the ledger, and lists the topics;
// its schema requires topic and enumerates the eight valid values.
func TestHelpToolDefinitionListsRequiredTopicAndTopics(t *testing.T) {
	help := newHelpTool()
	definition := help.Definition()
	if definition == nil || definition.Name != helpToolName || definition.Type != "function" {
		t.Fatalf("saker_help definition = %#v", definition)
	}
	if definition.Description != help.Description() || definition.Description != helpToolDescription {
		t.Fatal("saker_help description does not match its definition")
	}
	if len(help.Description()) >= 400 {
		t.Errorf("saker_help description is %d bytes; it should stay short", len(help.Description()))
	}
	for _, want := range []string{"完整契约", "只读", "不调用 Saker CLI", "不读取账本", "blocked", "先查", "topic 必填", "board、wake、focus、facts、changes、readiness、playbooks、kb"} {
		if !strings.Contains(help.Description(), want) {
			t.Errorf("saker_help description is missing %q: %q", want, help.Description())
		}
	}
	for _, forbidden := range []string{"curl", "bash", "Authorization", "Bearer", "令牌"} {
		if strings.Contains(help.Description(), forbidden) {
			t.Errorf("saker_help description carries %q", forbidden)
		}
	}

	var schema struct {
		Type       string   `json:"type"`
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type string   `json:"type"`
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(definition.InputSchema.Data, &schema); err != nil {
		t.Fatalf("decode saker_help schema: %v", err)
	}
	if schema.Type != "object" {
		t.Errorf("saker_help schema type = %q, want object", schema.Type)
	}
	if !slices.Equal(schema.Required, []string{"topic"}) {
		t.Errorf("saker_help required = %v, want [topic]", schema.Required)
	}
	topic, ok := schema.Properties["topic"]
	if !ok || topic.Type != "string" {
		t.Fatalf("saker_help topic schema = %#v, want string", topic)
	}
	if !slices.Equal(topic.Enum, readToolTopics) {
		t.Errorf("saker_help topic enum = %v, want %v", topic.Enum, readToolTopics)
	}
}

// Every valid topic must return the exact full-mode description of that tool.
// Layered mode gives every read tool a short resident description, so help is
// the bridge back to the complete contract. The lookup runs locally: no CLI
// call, no SAKER_BIN and no SAKER_AUTH are needed, and auth never leaks.
func TestHelpReturnsTheFullContractOfEveryReadTool(t *testing.T) {
	calls := 0
	run := func(context.Context, commandRequest) processResult {
		calls++
		return processResult{stdout: "should not run\n"}
	}
	full := toolsByName(t, newTools(run, time.Second))
	layered := toolsByName(t, newToolsForMode(run, time.Second, readHelpModeLayered))
	help, ok := layered[helpToolName]
	if !ok {
		t.Fatal("layered mode is missing saker_help")
	}
	authCtx := contextWithToolEnv("", "SAKER_BIN=/turn/saker", "SAKER_AUTH=Authorization: Bearer turn-secret")
	for _, topic := range readToolTopics {
		toolName := sakerToolPrefix + topic
		want := full[toolName].Description()
		if want == "" {
			t.Fatalf("full mode has no description for %s", toolName)
		}
		for _, ctx := range []context.Context{context.Background(), authCtx} {
			result, err := help.Execute(ctx, `{"topic":"`+topic+`"}`)
			if err != nil {
				t.Fatalf("saker_help(%s) returned error: %v", topic, err)
			}
			if result == nil || result.IsError {
				t.Fatalf("saker_help(%s) failed: %#v", topic, result)
			}
			text := coretool.ResultText(result)
			if text != want {
				t.Errorf("saker_help(%s) text differs from the full %s description (got %d bytes, want %d)",
					topic, toolName, len(text), len(want))
			}
			if gotLayered := layered[toolName].Description(); len(gotLayered) >= len(want) {
				t.Errorf("layered %s description is %d bytes, want shorter than full %d bytes", toolName, len(gotLayered), len(want))
			}
			if text == layered[toolName].Description() {
				t.Errorf("saker_help(%s) returned the short resident text instead of the full one", topic)
			}
			if strings.Contains(text, "turn-secret") {
				t.Fatalf("saker_help(%s) leaked SAKER_AUTH", topic)
			}
		}
	}
	if calls != 0 {
		t.Fatalf("saker_help invoked the CLI %d times; it must be a local lookup", calls)
	}
}

// saker_help specifically, and not only the shared description constants, must
// expose the full facts text that the full arm carries. This is the A/B bridge:
// the short resident contract points at this exact text.
func TestHelpFactsTopicEqualsFullFactsDescription(t *testing.T) {
	layered := toolsByName(t, newToolsForMode(nil, time.Second, readHelpModeLayered))
	help := layered[helpToolName]
	result, err := help.Execute(context.Background(), `{"topic":"facts"}`)
	if err != nil {
		t.Fatalf("saker_help returned error: %v", err)
	}
	if result.IsError {
		t.Fatalf("saker_help failed: %s", coretool.ResultText(result))
	}
	got := coretool.ResultText(result)
	if got != factsToolDescription {
		t.Fatalf("saker_help(facts) = %d bytes, want the full facts description (%d bytes)", len(got), len(factsToolDescription))
	}
	if got == factsLayeredDescription {
		t.Fatal("saker_help(facts) returned the short resident contract instead of the full one")
	}
}

// A missing, empty, unknown or malformed topic is an explicit error that lists
// the valid topics; it must never look like an empty or successful contract,
// and the local lookup must not run the CLI or leak the auth value.
func TestHelpRejectsInvalidTopicsAndArguments(t *testing.T) {
	allTopics := "可选值：board、wake、focus、facts、changes、readiness、playbooks、kb"
	cases := []struct {
		name      string
		arguments string
		want      []string
	}{
		{"missing topic", `{}`, []string{"topic 必填", allTopics}},
		{"empty topic", `{"topic":""}`, []string{"topic 必填", allTopics}},
		{"blank topic", `{"topic":"   "}`, []string{"topic 必填", allTopics}},
		{"unknown topic", `{"topic":"plugins"}`, []string{"未知 topic", `"plugins"`, allTopics}},
		{"unknown field", `{"topic":"facts","tool":"saker_facts"}`, []string{"未知参数"}},
		{"topic wrong type", `{"topic":42}`, []string{"参数 JSON 无效"}},
		{"malformed json", `{`, []string{"参数 JSON 无效"}},
		{"trailing content", `{"topic":"facts"} {}`, []string{"多余内容"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			run := func(context.Context, commandRequest) processResult {
				calls++
				return processResult{stdout: "should not run\n"}
			}
			tools := toolsByName(t, newToolsForMode(run, time.Second, readHelpModeLayered))
			ctx := contextWithToolEnv("", "SAKER_BIN=/turn/saker", "SAKER_AUTH=Authorization: Bearer turn-secret")
			result, err := tools[helpToolName].Execute(ctx, test.arguments)
			if err != nil {
				t.Fatalf("Execute returned error: %v", err)
			}
			if calls != 0 {
				t.Fatalf("saker_help ran the CLI %d times", calls)
			}
			if result == nil || !result.IsError {
				t.Fatalf("invalid saker_help arguments were accepted: %#v", result)
			}
			text := coretool.ResultText(result)
			for _, want := range append([]string{"saker_help 参数无效", "未读取任何数据"}, test.want...) {
				if !strings.Contains(text, want) {
					t.Errorf("error text %q does not contain %q", text, want)
				}
			}
			if strings.Contains(text, factsToolDescription) || strings.Contains(text, "读取 Saker 事实") {
				t.Fatalf("error text returned a contract instead of an error: %q", text)
			}
			if strings.Contains(text, "turn-secret") {
				t.Fatalf("error text leaked SAKER_AUTH: %q", text)
			}
		})
	}
}

// The short resident facts description is the only thing the model sees about
// saker_facts in layered mode, so it must stay clearly shorter than the long
// contract while keeping every honesty-critical clause and pointing at
// saker_help({topic:"facts"}).
func TestLayeredFactsDescriptionKeepsHonestySemantics(t *testing.T) {
	short := factsLayeredDescription
	long := factsToolDescription
	if len(short) >= len(long) {
		t.Fatalf("layered facts description = %d bytes, full = %d bytes; layered must be shorter", len(short), len(long))
	}
	// Keep it at or under half the long contract so layered actually moves
	// resident context rather than a few bytes. The short text still has to
	// carry the v2 trailer, blocked, multi-id atomic, page/summary/evidence,
	// pending-evidence and mode-specific recovery clauses below.
	if len(short) > len(long)/2 {
		t.Fatalf("layered facts description = %d bytes, want at most half of the full %d bytes", len(short), len(long))
	}
	required := []string{
		"只读",
		"不带 ids", "带 ids", "fact_doc", "fact_evidence",
		"doc_offset", "doc_limit", "evidence_offset", "evidence_limit", "next_offset",
		"默认自动装页到预算内", "无需猜小窗口",
		"当前版本", "claim_version", "offset=0",
		"多 id", "有界预览", "单独传该 id",
		"withheld", "撤回状态", "原因", "不是空事实", "未展示内容仍然存在",
		"错误文本", "不是空结果", "仅 Saker 会话可用",
		"type=…", "truncated", "dropped", "has_more", "next_cursor",
		"blocked", "边界",
		`saker_help({topic:"facts"})`,
		// read-contract-v2: the list page line, summary flag, explicit evidence
		// window, blocked continuation offset and atomic multi-id failure.
		"type=page", "零结果也有", "summary_truncated=true", "fact_meta",
		"type=evidence", "默认只给证据 id", "has_more=false 时忽略 next_cursor",
		"blocked=true", "evidence_offset=<offset+1>", "不要循环同一 offset", "该条走 HTTP/原件",
		"整批原子", "错误文本含失败 id", "要部分结果逐个传",
		"truncated=true 时 next_cursor 空", "has_more=true 时 next_cursor 原样给 cursor",
		// A declared path set not confirmed fully registered is not "no
		// evidence"; its size is the declared-original count, not a pending
		// count, and the per-path gap is not recorded. Field names match the CLI.
		"declared_evidence", "evidence_incomplete", "evidence_note",
		"evidence 是已登记证据数",
		"evidence=0 且有 declared_evidence 不是「没有证据」",
		"具体未登记项账本未记录、无法确定",
		// refs are citations without registered originals, separate from the
		// retained declaration-path set; withheld rows expose none.
		"refs_count/refs", "refs_truncated", "不计入 evidence", "withheld 行不给、未遮罩的 withdrawn 行仍给",
		// record_version is the current record/row revision; claim_version stays
		// the assertion version. Source provenance states and the undeclared
		// claim_form are visible on the same read surface.
		"record_version", "confidence_state", "proof_state", "claim_form 空=未声明",
		// explicit historical version read: the selector row carries the current
		// comparison and the old body is not a current premise.
		"fact_version", "historical", "current_claim_version", "current_record_version",
		"显式读历史", "历史版本不构成本轮当前前提", "核验记录仍仅操作员可读",
	}
	for _, want := range required {
		if !strings.Contains(short, want) {
			t.Errorf("layered facts description is missing %q", want)
		}
	}
	for _, forbidden := range []string{"curl", "bash", "Authorization", "Bearer", "令牌"} {
		if strings.Contains(short, forbidden) {
			t.Errorf("layered facts description carries %q", forbidden)
		}
	}
	// The help pointer is part of the discoverability fix: it must come before
	// the detailed clauses, not only as a trailing afterthought.
	if helpAt, detailsAt := strings.Index(short, "saker_help"), strings.Index(short, "不带 ids"); helpAt < 0 || helpAt > detailsAt {
		t.Errorf("layered facts description should point at saker_help before the details (help at %d, details at %d)", helpAt, detailsAt)
	}
	t.Logf("facts description bytes: full=%d layered=%d; help description=%d", len(long), len(short), len(helpToolDescription))
}
