package sakerread

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	coretool "github.com/chainreactors/cyber/core/tool"
)

// readToolNames is defined in tools.go: the eight CLI read verbs are production
// knowledge (registration order and saker_help topics), not test-only data.
// saker_help is not a read verb and is not part of that list.

func toolsByName(t *testing.T, tools []coretool.Tool) map[string]coretool.Tool {
	t.Helper()
	out := make(map[string]coretool.Tool, len(tools))
	for _, tool := range tools {
		if _, exists := out[tool.Name()]; exists {
			t.Fatalf("duplicate tool %q", tool.Name())
		}
		out[tool.Name()] = tool
	}
	return out
}

func TestToolsExposeTheReadOnlyContract(t *testing.T) {
	tools := newTools(func(context.Context, commandRequest) processResult {
		return processResult{stdout: "ok\n"}
	}, time.Second)
	total := 0
	defer func() { t.Logf("read tool descriptions: %d bytes total", total) }()

	byName := toolsByName(t, tools)
	if len(byName) != len(readToolNames) {
		t.Fatalf("registered %d tools, want %d", len(byName), len(readToolNames))
	}
	for _, name := range readToolNames {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("missing tool %q", name)
		}
		definition := tool.Definition()
		if definition == nil || definition.Name != name || definition.Type != "function" {
			t.Fatalf("%s definition = %#v", name, definition)
		}
		if definition.Description != tool.Description() || strings.TrimSpace(tool.Description()) == "" {
			t.Fatalf("%s description does not match its definition", name)
		}
		if definition.InputSchema == nil {
			t.Fatalf("%s has no input schema", name)
		}
		total += len(tool.Description())
		t.Logf("%s description: %d bytes", name, len(tool.Description()))
		for _, want := range []string{"只读", "type=…", "truncated", "dropped", "has_more", "next_cursor", "错误文本", "仅 Saker 会话可用"} {
			if !strings.Contains(tool.Description(), want) {
				t.Errorf("%s description is missing %q", name, want)
			}
		}
		for _, forbidden := range []string{"curl", "bash", "Authorization", "Bearer", "令牌"} {
			if strings.Contains(tool.Description(), forbidden) {
				t.Errorf("%s description carries %q; the tool description should stay self-contained", name, forbidden)
			}
		}
	}
}

// TestToolDescriptionsStateTheReadContractV2 pins the model-visible clauses
// read-contract-v2 adds (plus the later playbooks read contract): the focus default layer, withheld/missing rows and the
// omitted-zero claim version, the facts page line and evidence window, blocked
// continuation and atomic multi-id failure, changes fields/tx/reason, the
// readiness total/notice/not_checked/verify_bytes split, board top-N vs limits
// and API enumeration, and the wake section notices and cursor ownership. Each
// description is the only place the model learns these rules before it calls
// the CLI; a missing clause is how a cut page reads as the whole ledger, a
// blocked evidence id reads as retryable at the same offset, or a multi-id
// failure reads as a partial result. The later goal/pending-evidence/focus/
// review/version clarifications are pinned by the test below.
func TestToolDescriptionsStateTheReadContractV2(t *testing.T) {
	want := map[string][]string{
		boardToolName: {
			"project 含 generated_at",
			"capacity（free 未设上限时省略）",
			"coordination、run_attention、progress",
			"premise_out_of_scope、eval_pass（有判定才出现）、eval_reason、last_stop、declared",
			"done 最多 10 行、其余每类最多 20 行",
			"type=limits list=<list> shown=<n> total=<m> cut=true",
			"open/stopped/waiting/running/done/frontier/findings/notes",
			"goals.open/goals.needs_review",
			"未裁剪不输出",
			"limits 是服务端 top-N、不是显示裁剪",
			"truncated=true 才是显示裁剪",
			"完整枚举用 HTTP API $SAKER_BATTLE/intents、$SAKER_BATTLE/facts、$SAKER_BATTLE/changes、$SAKER_BATTLE/graph",
			"$SAKER_BATTLE/focus",
			"$SAKER_BATTLE/goals",
			"saker_facts/saker_changes/saker_focus",
		},
		wakeToolName: {
			"focus 段是默认焦点层（hot+warm，不含 cold",
			"readiness 段同 saker_readiness",
			"?verify_bytes=1",
			"type=notice section=<board|focus|readiness> dropped=<N>",
			"游标属于 saker_focus，不能传回 wake",
			"把 next_cursor 原样作为 saker_focus 的 cursor",
		},
		focusToolName: {
			"layer（hot/warm/cold/focus；省略或 focus=hot+warm 焦点索引、不含 cold，cold 用 layer=cold；输出 layer=focus 可照抄回传）",
			"首行 counts 给各层计数、total 与快照 epoch、seq",
			"0 表示该层无行，不是数据缺失",
			"withdrawn、missing、temperature、reasons",
			"claim_version（断言版本；为 0 或未知时省略，省略不是 0 版本）",
			"record_version（该行在快照里的记录/行修订版本；缺失时省略）",
			"summary（最多 240 字符，裁剪时末尾追加省略号并标 summary_truncated=true）",
			"withheld=true 的行只给身份、状态、temperature、reasons、withheld_reason、withheld_note",
			"不给 title/summary/claim_version/record_version/applies_to/时间",
			"不是空事实或不存在",
		},
		factsToolName: {
			"不带 ids 时列表",
			"带 ids 时按 id 读详情",
			"fact_meta 元数据、fact_doc 正文、fact_evidence 证据 id",
			"列表首行固定 type=page",
			"scope=facts、q/kind/intent、total、epoch、seq",
			"零结果也输出，total=0",
			"行带 claim_version",
			"summary 最多 80 字符，裁剪时 summary_truncated=true",
			"列表行与详情头另给 confidence_state（not_recorded|declared|legacy_unrecorded）、proof 与 proof_state",
			"ids 详情头在 claim_version 旁另给 record_version（当前记录/行修订版本",
			"claim_form 空=未声明（不默认 observation）",
			"declared_evidence=N",
			"evidence_incomplete=true",
			"evidence_note",
			"has_more=false 时忽略 next_cursor（可能仍是 watermark）",
			"fact_meta 给完整摘要（最多 400 字符，裁剪时 summary_truncated=true）、claim_form 空=未声明（不默认 observation）、applies_to（kind:value 或空）、entity_ref、observed_at/effective_at（空=未提供）、source_ref、severity、可选 severity_basis（非空才输出；最多 500 字符，说明定级依据或为何未定级；输出超过 400 字符时裁剪并给 severity_basis_truncated=true，完整值走 HTTP）、tags",
			"时间为空不是 0 或当前时间",
			"fact_evidence 后给 type=evidence 行",
			"unavailable=true",
			"默认自动页只给证据 id",
			"fact_evidence 带 blocked=true、has_more=true、next_offset 为空",
			"evidence_offset=<offset+1>",
			"不要循环同一 offset",
			"多个 id 整批原子：任一 id 失败即整批失败、不返回部分结果，错误文本含失败 id",
			"要部分结果逐个传 id",
			"withheld=true 的 fact 行只给身份、撤回状态与原因",
			"claim_version（断言版本）或 record_version（记录/行版本），两者互斥且只允许恰好一个 ids",
			"type=fact_version",
			"historical、selection、claim_version、record_version、current_claim_version、current_record_version、claim_hash",
			"历史行按原值返回，不回退当前",
			"历史版本只供核对当时依据，不构成本轮当前前提；核验记录仍只有操作员可读",
			"next_offset",
		},
		playbooksToolName: {
			"不带 id 为列表",
			"按该意图相关词与条件匹配排序参考条目",
			"dead_end 保留供参考，不是禁用重试",
			"完整知识表",
			"id 模式按 id 读取单条详情",
			"列表首行固定 type=page",
			"when（最多 400 字符，裁剪时 when_truncated=true）",
			"status 是读面派生的 confirmed/candidate/retired",
			"source_changed/content_changed",
			"匹配行给 id、status、title、when、outcome、score、match、match_method（tags|recorded_graph）、structure_state（unspecified|matched|missing|unknown）、bindings（匹配节点 name=fact:<id>|intent:<id>，按节点名排序、逗号连接）、bindings_truncated、missing_tags、supporting_facts、source_changed/content_changed、tactic_reference",
			"普通 tags 是检索标签、不是前提",
			"required_tags 是全局条件，全部由当前上下文事实的 tags 满足才计固定条件分",
			"pattern 结构 matched 且 required_tags 全满足才计固定结构分（不按节点/边数放大），unknown/missing 不加结构分",
			"结构 matched 但缺 required_tags 时仍给 bindings，整体 match=missing",
			"confirmed 只在读时仍成立时加权（status=confirmed 且来源与内容仍受当前支持），不按回执数或存储 status 单独加权",
			"确认加权不绕过查询命中，也不把 missing/unknown 变成 matched",
			"type=playbook",
			"type=playbook_source",
			"from_facts=id 或 id@断言版本",
			"来源事实用 saker_facts 按 id 读当前断言与证据",
			"type=playbook_doc",
			"doc_offset",
			"doc_limit",
			"next_offset",
			"首次读正文不要传 doc_limit",
			"续读时把上一页 next_offset 原样填进 doc_offset",
			"content_version",
			"历史经验",
			"has_more=false 时忽略 next_cursor（可能仍是 watermark）",
		},
		changesToolName: {
			"当前窗口（epoch、seq、pending）",
			"fields（逗号分隔的改动字段名）、tx（事务）、reason（原因）",
			"fields 裁到 80 字符时带 fields_truncated=true",
			"行里的 version 是该事件写行后的记录版本（事件版本），不是当前记录的 record_version，也不是断言的 claim_version",
			"当前记录版本用 saker_facts ids 或 saker_focus 的 record_version",
			"断言版本用 saker_facts/saker_focus 的 claim_version",
			"变更行不打印字段值或 title",
			"用 saker_facts 按 id 读对应事实",
		},
		readinessToolName: {
			"首行 readiness 给 intent、target_entity_refs、premises（前提总数）",
			"顶部 notice 说明无分页/游标",
			"truncated=true 或 dropped>0",
			"改用项目面 HTTP GET $SAKER_BATTLE/intents/<id>/readiness 读全部前提",
			"integrity=not_checked 表示未校验（不是通过）",
			"字节校验用该地址加 ?verify_bytes=1",
			"claim_version 为 0 或未知省略",
			"premise_out_of_scope=true 仅跨目标前提",
			"evidence（已登记证据数）",
			"declared_evidence=N",
			"evidence_incomplete=true",
			"evidence_note",
			"review_id/verifier_run 仅在当前断言存在有效通过核验时出现",
		},
	}
	byName := toolsByName(t, newTools(nil, time.Second))
	for _, name := range readToolNames {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("missing tool %q", name)
		}
		for _, token := range want[name] {
			if !strings.Contains(tool.Description(), token) {
				t.Errorf("%s description is missing v2 contract clause %q", name, token)
			}
		}
	}
}

// TestToolDescriptionsPinTheReadContractClarifications pins the model-visible
// sentences added after the read-contract-v2 round while field names stay the
// same: goal counts come from the ledger while the goal lists are cut and
// type=limits names goals.open/goals.needs_review; board rows are an index
// rather than full fact text; temperature is a per-task reference reason (not
// truth or evidence), missing is an absent snapshot row (not an unloaded page)
// and an absent applies_to is unrecorded scope (not a tested whole host);
// declared_evidence is the whole declared-original count (not a pending count)
// and evidence=0 with declared_evidence is not "no evidence"; the note says the
// per-path gap is not recorded; readiness review
// references exist only for a valid passing proof of the current assertion and
// their absence is not a verdict; and a change row's version is the ledger
// record version, not the assertion's claim_version. Each clause is the only
// place the model hears it before reading the CLI output.
func TestToolDescriptionsPinTheReadContractClarifications(t *testing.T) {
	want := map[string][]string{
		boardToolName: {
			"counts 的 goals 行给 total/met/closed/open/needs_review（open=total-met-closed，needs_review 为账本真实总数，不是截断列表长度）",
			"list 取 open/stopped/waiting/running/done/frontier/findings/notes/goals.open/goals.needs_review",
			"$SAKER_BATTLE/focus 与 $SAKER_BATTLE/goals",
			"board 的 fact/intent 行只是索引，不含正文；摘要、claim_form、applies_to、source_ref 等用 saker_facts 或相应 API 读",
		},
		focusToolName: {
			"temperature（hot/warm/cold）来自 reasons，说明本任务为何引用该行（required/pinned/reference 为 hot，provenance/same_recorded_entity/same_recorded_scope 为 warm，其余为 cold），不代表该事实为真或已有证据",
			"missing 表示本任务引用但当前快照缺该行，不是「未加载」",
			"没有 applies_to 是作用域未记录，不是整主机已测",
		},
		factsToolName: {
			"可见的列表行与详情 head（含多 id 预览）的 evidence 是已登记证据数",
			"另给 declared_evidence=N（保留的声明原件数，不是未登记数、也不是完整声明集合；其中可能已有登记项）、evidence_incomplete=true 与 evidence_note（具体未登记项账本未记录，无法确定）",
			"evidence=0 且有 declared_evidence 不是「没有证据」",
			"不要用 evidence 与 declared_evidence 相减推断未登记数量",
			// refs are citations without registered originals, distinct from the
			// retained resolvable-file declaration set; the count is full, the
			// joined list clips at 400 runes, and withheld rows expose none.
			"缺失文件、URL、artifact 等无已登记原件的引用另给 refs_count=N 与 refs=<逗号分隔的 file:<locator>|url:<locator>|artifact:<locator>，按 wire 顺序",
			"连接后超过 400 字符时截断并给 refs_truncated=true（refs_count 仍为全量）",
			"withheld 行不输出 refs，未遮罩的 withdrawn 行（操作员/显式历史读）仍按其 refs 输出",
			"refs 不计入 evidence",
			// The CLI renders wire-derived state preferentially; legacy fallback
			// only applies to old projections, and withdrawn_at is never invented.
			"列表行与详情头的 withdrawn、confidence_state、proof_state 以读投影为准，旧投影缺这些字段才回退派生",
			"withdrawn=true 而投影没有 withdrawn_at 时留空，不推断时间",
		},
		changesToolName: {
			"行里的 version 是该事件写行后的记录版本（事件版本），不是当前记录的 record_version，也不是断言的 claim_version",
			"当前记录版本用 saker_facts ids 或 saker_focus 的 record_version",
			"断言版本用 saker_facts/saker_focus 的 claim_version",
		},
		readinessToolName: {
			"另给 declared_evidence=N（保留的声明原件数，不是未登记数、也不是完整声明集合；其中可能已有登记项）、evidence_incomplete=true、evidence_note（具体未登记项账本未记录，无法确定；可能尚未收口或保全失败）",
			"recorded 行有缺失文件/URL/artifact 等无原件引用时给 refs_count/refs/refs_truncated（同 facts 口径：逗号分隔 file:/url:/artifact:，400 字符截断；不计入 evidence；withdrawn/missing 行不输出）",
			"未确认保全的声明不计入 integrity 通过",
			"review_id/verifier_run 仅在当前断言存在有效通过核验时出现，缺失不等于未核验或未通过，这里只给核验引用，不提供核验正文",
		},
	}
	byName := toolsByName(t, newTools(nil, time.Second))
	for _, name := range readToolNames {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("missing tool %q", name)
		}
		for _, clause := range want[name] {
			if !strings.Contains(tool.Description(), clause) {
				t.Errorf("%s description is missing clarification %q", name, clause)
			}
		}
	}
}

// fullDescriptionBaseline pins the eight full-mode descriptions to the exact
// bytes the model sees. The default arm must not move accidentally:
// SAKER_READ_HELP unset or any value other than "layered" keeps these strings,
// and saker_help returns them verbatim. Update this table only for an
// intentional contract change, and together with the snapshot that records the
// same contract.
var fullDescriptionBaseline = []struct {
	name   string
	bytes  int
	sha256 string
}{
	{boardToolName, 1762, "467ba9b4f1f583de8cb48581f627fce070abba4daa675a61cc9eea487372b5be"},
	{wakeToolName, 1270, "53363b89e5a16bcb04577da4d0710e0ecff71f054948a6910696be9841877c0b"},
	{focusToolName, 2603, "552cb08720d5b754277957d8f566b79fc8874113d8c79975c2fee3a24bdaf41b"},
	{factsToolName, 7056, "b5bf8e76f575994e89b77d501529ecfd0ec1e190b2cd42858a29f46ed0904e25"},
	{changesToolName, 1431, "664d71033697097253b1191b8218b41d87df6978d7ebf9d2bfbd5d9f6af7ce21"},
	{readinessToolName, 2211, "d84d669a7403e42a156af7629fda176a4fe37b97297b2856130fd72417fdd1f7"},
	{playbooksToolName, 4680, "c2d9bf3c7fbe9c1ecfa56090081de5c17ec9833013ea5794f08887629694e7fa"},
	{kbToolName, 3536, "e1bf156ef178364f26cbac4b65e463d3990b4e654cf8407f1425a71d64f0d031"},
}

// layeredDescriptionBaseline pins the layered resident surface that Saker now
// uses by default. Exact bytes/sha for all eight tools and saker_help live in
// testdata/read-contract-layered.json; these totals are a second, cheap guard
// so a silent growth in the resident text fails even before reading the
// snapshot. Update together with the layered snapshot after an intentional
// contract change.
const (
	layeredResidentDescriptionTotal = 12253
	layeredHelpDescriptionBytes     = 390
)

// The default surface is the A arm of the A/B: eight read tools, no saker_help,
// and the full descriptions recorded above byte for byte.
func TestFullModeDescriptionsMatchTheBaseline(t *testing.T) {
	byName := toolsByName(t, newTools(nil, time.Second))
	if len(byName) != len(readToolNames) {
		t.Fatalf("registered %d tools, want %d", len(byName), len(readToolNames))
	}
	if len(fullDescriptionBaseline) != len(readToolNames) {
		t.Fatalf("baseline lists %d tools, want %d", len(fullDescriptionBaseline), len(readToolNames))
	}
	for _, want := range fullDescriptionBaseline {
		tool, ok := byName[want.name]
		if !ok {
			t.Fatalf("full mode is missing %s", want.name)
		}
		got := tool.Description()
		if len(got) != want.bytes {
			t.Errorf("%s description is %d bytes, baseline is %d", want.name, len(got), want.bytes)
		}
		sum := sha256.Sum256([]byte(got))
		if gotSHA := hex.EncodeToString(sum[:]); gotSHA != want.sha256 {
			t.Errorf("%s description sha256 = %s, baseline is %s", want.name, gotSHA, want.sha256)
		}
	}
	if _, ok := byName[helpToolName]; ok {
		t.Fatal("full mode must not register saker_help")
	}
}

// newTools is the full-mode constructor used by existing tests and callers
// that do not opt into layered help. It must ignore the ambient env: only
// Extension.Load reads SAKER_READ_HELP.
func TestNewToolsStaysFullWhenEnvIsLayered(t *testing.T) {
	t.Setenv(readHelpEnvKey, "layered")
	byName := toolsByName(t, newTools(nil, time.Second))
	if len(byName) != len(readToolNames) {
		t.Fatalf("registered %d tools, want %d", len(byName), len(readToolNames))
	}
	if _, ok := byName[helpToolName]; ok {
		t.Fatal("newTools must not register saker_help")
	}
	for _, name := range readToolNames {
		topic := strings.TrimPrefix(name, sakerToolPrefix)
		full, ok := readToolContract(topic)
		if !ok {
			t.Fatalf("no full contract for %s", name)
		}
		if got := byName[name].Description(); got != full {
			t.Fatalf("newTools %s description = %d bytes, want the full %d bytes", name, len(got), len(full))
		}
	}
}

// Layered mode is the B arm: all eight read tools carry short resident
// descriptions that point at saker_help, every schema is untouched, and the
// added saker_help carries a short description and returns the full contract.
func TestLayeredModeShortensAllDescriptionsAndAddsHelp(t *testing.T) {
	full := toolsByName(t, newTools(nil, time.Second))
	layered := toolsByName(t, newToolsForMode(nil, time.Second, readHelpModeLayered))
	if len(layered) != len(readToolNames)+1 {
		t.Fatalf("layered registered %d tools, want %d", len(layered), len(readToolNames)+1)
	}
	for _, name := range readToolNames {
		if _, ok := layered[name]; !ok {
			t.Fatalf("layered mode is missing %s", name)
		}
	}
	help, ok := layered[helpToolName]
	if !ok {
		t.Fatal("layered mode is missing saker_help")
	}
	if help.Description() != helpToolDescription {
		t.Fatalf("saker_help description = %q, want the short help description", help.Description())
	}
	for _, name := range readToolNames {
		topic := strings.TrimPrefix(name, sakerToolPrefix)
		layeredTool, ok := layered[name]
		if !ok {
			t.Fatalf("layered mode is missing %s", name)
		}
		want := readToolDescriptionForMode(topic, readHelpModeLayered)
		if got := layeredTool.Description(); got != want {
			t.Errorf("%s layered description is not the layered resident contract", name)
		}
		if layeredTool.Description() == full[name].Description() {
			t.Errorf("%s description was not shortened in layered mode", name)
		}
		if len(layeredTool.Description()) >= len(full[name].Description()) {
			t.Errorf("layered %s description is %d bytes, not shorter than full %d bytes",
				name, len(layeredTool.Description()), len(full[name].Description()))
		}
		if got, want := string(layeredTool.Definition().InputSchema.Data), string(full[name].Definition().InputSchema.Data); got != want {
			t.Errorf("%s schema changed between full and layered mode:\n got: %s\nwant: %s", name, got, want)
		}
	}
	if layered[factsToolName].Description() != factsLayeredDescription {
		t.Fatal("layered saker_facts does not use the short resident contract")
	}
	if string(help.Definition().InputSchema.Data) == "" {
		t.Fatal("saker_help has no input schema")
	}
}

// The short resident descriptions are the only contract the model sees before
// it decides to call saker_help. Each must still identify itself as read-only,
// carry the same trailer/error vocabulary, and name its own saker_help topic;
// the complete field rules stay available on demand.
func TestLayeredDescriptionsKeepResidentContract(t *testing.T) {
	layered := toolsByName(t, newToolsForMode(nil, time.Second, readHelpModeLayered))
	full := toolsByName(t, newTools(nil, time.Second))
	fullTotal, layeredTotal := 0, 0
	for _, name := range readToolNames {
		topic := strings.TrimPrefix(name, sakerToolPrefix)
		desc := layered[name].Description()
		fullTotal += len(full[name].Description())
		layeredTotal += len(desc)
		t.Logf("%s layered description: %d bytes (full %d)", name, len(desc), len(full[name].Description()))
		for _, want := range []string{
			"只读", "type=…", "truncated", "dropped", "has_more", "next_cursor",
			"错误文本", "仅 Saker 会话可用", "saker_help({topic:\"" + topic + "\"})",
		} {
			if !strings.Contains(desc, want) {
				t.Errorf("layered %s description is missing %q", name, want)
			}
		}
		for _, forbidden := range []string{"curl", "bash", "Authorization", "Bearer", "令牌", "tool.result"} {
			if strings.Contains(desc, forbidden) {
				t.Errorf("layered %s description carries %q", name, forbidden)
			}
		}
	}
	t.Logf("descriptions total: full=%d layered=%d", fullTotal, layeredTotal)
	if layeredTotal != layeredResidentDescriptionTotal {
		t.Errorf("layered descriptions total = %d bytes, baseline is %d", layeredTotal, layeredResidentDescriptionTotal)
	}
	if got := len(layered[helpToolName].Description()); got != layeredHelpDescriptionBytes {
		t.Errorf("saker_help description = %d bytes, baseline is %d", got, layeredHelpDescriptionBytes)
	}
	if layeredTotal >= fullTotal*3/5 {
		t.Errorf("layered descriptions total %d bytes, want well under full %d bytes (less than 60%%)", layeredTotal, fullTotal)
	}
}

// Moving field details on demand must not move the honesty-critical clauses
// out of the resident text: a model can misread truncated limits, withheld or
// missing rows, version axes, or playbook provenance without ever calling
// saker_help. These are the shortest resident versions of those clauses, while
// the full text keeps the complete field-by-field contract.
func TestLayeredDescriptionsKeepHonestyClauses(t *testing.T) {
	layered := toolsByName(t, newToolsForMode(nil, time.Second, readHelpModeLayered))
	want := map[string][]string{
		boardToolName: {
			"type=limits（服务端 top-N，不是显示裁剪）",
			"goals 计数是账本真实总数，不是截断列表长度",
			"fact/intent 行只是索引",
		},
		wakeToolName: {
			"intent 始终可选",
			"无 SAKER_SELF 时只跳过 focus/readiness，仍返回 board",
			"integrity=not_checked 不是通过",
			"游标属于 saker_focus、不能传回 wake",
			"truncated=true 时不续读",
		},
		focusToolName: {
			"premises_query 是项目面 HTTP 路径",
			"不是 saker_focus 的工具参数",
			"withheld=true 行不是空事实/不存在",
			"missing 不是未加载",
			"temperature 只是引用原因、不代表为真或已有证据",
			"claim_version 与 record_version 不是同一计数",
			"hot+warm（不含 cold）",
		},
		changesToolName: {
			"version 是该事件写行后的记录版本（事件版本）",
			"不是当前记录的 record_version，也不是断言的 claim_version",
			"不打印字段值或 title",
		},
		readinessToolName: {
			"premise_out_of_scope=true 仅跨目标前提",
			"integrity=not_checked 不是通过",
			"withdrawn/missing 行不是空或不存在",
			"evidence 是已登记证据数",
		},
		playbooksToolName: {
			"列表行只是索引",
			"dead_end 保留供参考、不是禁用重试",
			"召回行输出 match_method、structure_state、bindings、bindings_truncated",
			"required_tags 全满足才计固定条件分，普通 tags 只作检索标签、不是前提",
			"pattern 结构 matched 且 required_tags 全满足才计固定结构分（不按规模放大），unknown/missing 不加结构分",
			"confirmed 仅按读时仍成立的确认加权，不按回执数或存储 status",
			"source_changed/content_changed=true 表示原确认不再被当前来源/内容支持",
			"tactic_reference=true 只作打法参考、不是当前目标前提",
			"历史经验，不是当前事实或前提",
		},
		kbToolName: {
			"不是本项目的事实、前提或证据",
			"不是必做流程",
			"不要为读完整库逐页列举",
			"列表行只是摘要",
			"id 与 q/tag/limit/offset 互斥",
			"total 是匹配总数，不是本页条数",
			"无 CLI 续读参数",
			"不写入知识库",
		},
	}
	for name, clauses := range want {
		for _, clause := range clauses {
			if !strings.Contains(layered[name].Description(), clause) {
				t.Errorf("layered %s description lost honesty clause %q", name, clause)
			}
		}
	}
}

// saker_focus counts may carry premises_query. It is a project-side HTTP path
// to fetch the mounted premises, not a saker_focus argument: the model must
// not pass it to the tool, which rejects it as an unknown parameter.
func TestFocusDescriptionExplainsPremisesQueryIsAProjectHTTPPath(t *testing.T) {
	full := toolsByName(t, newTools(nil, time.Second))[focusToolName]
	layered := toolsByName(t, newToolsForMode(nil, time.Second, readHelpModeLayered))[focusToolName]
	helpResult, err := newHelpTool().Execute(context.Background(), `{"topic":"focus"}`)
	if err != nil || helpResult.IsError {
		t.Fatalf("saker_help(focus) = %v, %v", helpResult, err)
	}
	for source, text := range map[string]string{
		"full": full.Description(), "layered": layered.Description(), "help": coretool.ResultText(helpResult),
	} {
		for _, want := range []string{
			"premises_query", "项目面 HTTP 路径", "$SAKER_BATTLE", "/api",
			"不是 saker_focus 的工具参数",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s focus description is missing premises_query clause %q", source, want)
			}
		}
	}
	var schema struct {
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(full.Definition().InputSchema.Data, &schema); err != nil {
		t.Fatalf("decode focus schema: %v", err)
	}
	if _, ok := schema.Properties["premises_query"]; ok {
		t.Fatal("focus schema exposes premises_query as a tool parameter")
	}
	if _, err := focusFlags(`{"premises_query":"/api/graph?root=intent:in_1"}`); err == nil || !strings.Contains(err.Error(), "未知参数") {
		t.Fatalf("focusFlags accepted premises_query as a parameter: %v", err)
	}
}

// focus and readiness resolve an omitted intent from SAKER_SELF inside the
// CLI; when SAKER_SELF is empty the CLI errors. The resident text, schema and
// help must all say that intent is optional only under a non-empty SAKER_SELF;
// wake is different because it still returns the board and skips the sections.
func TestFocusAndReadinessIntentIsOptionalOnlyWithSakerSelf(t *testing.T) {
	full := toolsByName(t, newTools(nil, time.Second))
	layered := toolsByName(t, newToolsForMode(nil, time.Second, readHelpModeLayered))
	help := newHelpTool()
	for _, topic := range []string{focusTopic, readinessTopic} {
		name := sakerToolPrefix + topic
		helpResult, err := help.Execute(context.Background(), `{"topic":"`+topic+`"}`)
		if err != nil || helpResult.IsError {
			t.Fatalf("saker_help(%s) = %v, %v", topic, helpResult, err)
		}
		for source, text := range map[string]string{
			"full": full[name].Description(), "layered": layered[name].Description(), "help": coretool.ResultText(helpResult),
		} {
			for _, want := range []string{"仅当 SAKER_SELF 非空时可省略", "SAKER_SELF 为空时必填", "CLI 报错"} {
				if !strings.Contains(text, want) {
					t.Errorf("%s %s description is missing intent clause %q", source, name, want)
				}
			}
		}
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(full[name].Definition().InputSchema.Data, &schema); err != nil {
			t.Fatalf("decode %s schema: %v", name, err)
		}
		intentDescription := schema.Properties["intent"].Description
		for _, want := range []string{"仅当 SAKER_SELF 非空时可省略", "SAKER_SELF 为空时必填", "CLI 报错"} {
			if !strings.Contains(intentDescription, want) {
				t.Errorf("%s intent schema description is missing %q: %q", name, want, intentDescription)
			}
		}
	}
	wake := full[wakeToolName]
	for _, want := range []string{"intent 始终可选", "仍返回 board"} {
		if !strings.Contains(wake.Description(), want) {
			t.Errorf("wake description is missing %q", want)
		}
	}
	if !strings.Contains(string(wake.Definition().InputSchema.Data), "始终可选") {
		t.Error("wake intent schema does not say intent is always optional")
	}
}

// The generic pagination rule ("truncated -> smaller limit") does not hold for
// facts ids mode or playbooks id mode: those are not server-paginated and the
// list limit is ignored/rejected. Both full and layered descriptions must give
// the mode-specific recovery: list limit, multi-id split, single-id windows,
// and playbooks doc_offset beyond next_offset.
func TestDescriptionsStateModeSpecificTruncationRecovery(t *testing.T) {
	full := toolsByName(t, newTools(nil, time.Second))
	layered := toolsByName(t, newToolsForMode(nil, time.Second, readHelpModeLayered))
	help := newHelpTool()
	fullWants := map[string][]string{
		factsToolName: {
			"截断恢复按模式",
			"列表模式 truncated=true 时 next_cursor 为空、保持过滤参数换小 limit 重试",
			"ids 模式无服务端分页且忽略 limit/cursor（has_more=false、next_cursor 为空）",
			"多 id 预览 truncated=true 时拆批或逐个传 id（换 limit 无效）",
			"单 id truncated=true 时按 next_offset 用 doc_offset/doc_limit 或 evidence_offset/evidence_limit 续读，不要拆 ids",
			"多 id 批量读取的总预算上限为 5 分钟",
			"达到上限仍超时会终止 CLI，届时拆批或逐个 id 读取",
		},
		playbooksToolName: {
			"截断恢复按模式",
			"列表模式 truncated=true 时 next_cursor 为空、保持过滤参数换小 limit 重试",
			"id 模式无服务端分页（has_more=false、next_cursor 为空），不能用列表 limit/cursor 续读（同时给会报参数冲突）",
			"正文按 next_offset 续读",
			"首次读正文不要传 doc_limit",
			"续读时把上一页 next_offset 原样填进 doc_offset",
		},
	}
	layeredWants := map[string][]string{
		factsToolName: {
			"列表模式保持过滤换小 limit 重试",
			"ids 模式无服务端分页、忽略 limit/cursor",
			"多 id 预览截断则拆批/逐个读",
			"单 id 截断按 next_offset 用 doc_offset/doc_limit 或 evidence_offset/evidence_limit 续读，不要拆 ids",
			"多 id 批量总预算上限 5 分钟，达到上限仍超时须拆批或逐个读",
		},
		playbooksToolName: {
			"列表模式 truncated=true 时保持其他参数换小 limit 重试",
			"id 模式无服务端分页",
			"与列表参数（含 limit/cursor）互斥、同时给会报错，不能用列表 limit 续读",
			"正文按 next_offset 原样传 doc_offset 续读，首次省略 doc_limit",
		},
	}
	for _, name := range []string{factsToolName, playbooksToolName} {
		topic := strings.TrimPrefix(name, sakerToolPrefix)
		helpResult, err := help.Execute(context.Background(), `{"topic":"`+topic+`"}`)
		if err != nil || helpResult.IsError {
			t.Fatalf("saker_help(%s) = %v, %v", topic, helpResult, err)
		}
		for source, text := range map[string]string{
			"full": full[name].Description(), "help": coretool.ResultText(helpResult),
		} {
			for _, want := range fullWants[name] {
				if !strings.Contains(text, want) {
					t.Errorf("%s %s description is missing recovery clause %q", source, name, want)
				}
			}
		}
		for _, want := range layeredWants[name] {
			if !strings.Contains(layered[name].Description(), want) {
				t.Errorf("layered %s description is missing recovery clause %q", name, want)
			}
		}
	}
}

// A long facts --ids batch is bounded by a 5-minute total CLI budget; when the
// cap is reached the model must split the batch or read one id at a time, not
// retry the same oversized call. The full text, saker_help(facts), the layered
// resident text and the ids schema all state the cap and the recovery.
func TestFactsIDBatchTimeoutBudgetIsStatedInDescriptionHelpAndSchema(t *testing.T) {
	full := toolsByName(t, newTools(nil, time.Second))[factsToolName]
	layered := toolsByName(t, newToolsForMode(nil, time.Second, readHelpModeLayered))[factsToolName]
	helpResult, err := newHelpTool().Execute(context.Background(), `{"topic":"facts"}`)
	if err != nil || helpResult.IsError {
		t.Fatalf("saker_help(facts) = %v, %v", helpResult, err)
	}
	for source, text := range map[string]string{
		"full": full.Description(), "help": coretool.ResultText(helpResult),
	} {
		for _, want := range []string{
			"多 id 批量读取的总预算上限为 5 分钟",
			"达到上限仍超时会终止 CLI，届时拆批或逐个 id 读取",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s facts description is missing timeout-budget clause %q", source, want)
			}
		}
	}
	if !strings.Contains(layered.Description(), "多 id 批量总预算上限 5 分钟，达到上限仍超时须拆批或逐个读") {
		t.Error("layered facts description is missing the 5-minute ids batch budget recovery")
	}
	var schema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(full.Definition().InputSchema.Data, &schema); err != nil {
		t.Fatalf("decode facts schema: %v", err)
	}
	idsDescription := schema.Properties["ids"].Description
	for _, want := range []string{"多 id 批量总预算上限 5 分钟", "达到上限时拆批或逐个读取"} {
		if !strings.Contains(idsDescription, want) {
			t.Errorf("facts ids schema description is missing %q: %q", want, idsDescription)
		}
	}
}

// Layered mode changes only the description: the arguments still map to the
// same read verb flags and still run the CLI.
func TestLayeredFactsStillMapsArgumentsToTheCLI(t *testing.T) {
	var requests []commandRequest
	run := func(_ context.Context, req commandRequest) processResult {
		requests = append(requests, req)
		return processResult{stdout: "ok\n"}
	}
	tools := toolsByName(t, newToolsForMode(run, time.Second, readHelpModeLayered))
	result, err := tools[factsToolName].Execute(
		contextWithToolEnv("", "SAKER_BIN=/turn/saker"),
		`{"ids":["f_1"],"doc_offset":12,"doc_limit":40}`,
	)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if result.IsError {
		t.Fatalf("Execute failed: %s", coretool.ResultText(result))
	}
	if len(requests) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(requests))
	}
	want := []string{"facts", "--ids", "f_1", "--doc-offset", "12", "--doc-limit", "40"}
	if got := requests[0].args; !slices.Equal(got, want) {
		t.Fatalf("argv = %v, want %v", got, want)
	}
}

func TestFocusSchemaCarriesTheLayerEnum(t *testing.T) {
	definition := toolsByName(t, newTools(nil, time.Second))[focusToolName].Definition()
	var encoded map[string]any
	if err := json.Unmarshal(definition.InputSchema.Data, &encoded); err != nil {
		t.Fatalf("decode definition schema: %v", err)
	}
	properties, ok := encoded["properties"].(map[string]any)
	if !ok {
		t.Fatalf("definition properties = %#v", encoded["properties"])
	}
	layerProperty, ok := properties["layer"].(map[string]any)
	if !ok {
		t.Fatalf("definition layer property = %#v", properties["layer"])
	}
	wantEnum := []any{"hot", "warm", "cold", "focus"}
	got, ok := layerProperty["enum"].([]any)
	if !ok || !slices.Equal(got, wantEnum) {
		t.Fatalf("definition layer enum = %v, want hot/warm/cold/focus", got)
	}
	// The schema must state the default, not only the enum values: a model that
	// reads only the schema has to know omitted/focus is hot+warm and that cold
	// is the explicit continuation. Without this, "hot, warm, cold, focus" looks
	// like four peer layers and the focus index reads as "all layers".
	layerDescription, _ := layerProperty["description"].(string)
	for _, want := range []string{"省略或 focus", "hot+warm", "不含 cold", "cold 用 layer=cold"} {
		if !strings.Contains(layerDescription, want) {
			t.Errorf("definition layer description is missing %q: %q", want, layerDescription)
		}
	}

	schema := coretool.SchemaOf(focusArgs{})
	if len(schema.Required) != 0 {
		t.Fatalf("focus args must all be optional, required = %v", schema.Required)
	}
	for _, field := range []string{"intent", "layer", "limit", "cursor"} {
		if _, ok := schema.Properties.Get(field); !ok {
			t.Errorf("focus schema is missing %q", field)
		}
	}
	layer, ok := schema.Properties.Get("layer")
	if !ok || !slices.Equal(layer.Enum, wantEnum) {
		t.Fatalf("layer enum = %v, want hot/warm/cold/focus", layer.Enum)
	}
}

func TestFactsAndChangesSchemasDescribeTheirShapes(t *testing.T) {
	facts := coretool.SchemaOf(factsArgs{})
	if len(facts.Required) != 0 {
		t.Fatalf("facts args must all be optional, required = %v", facts.Required)
	}
	for _, field := range []string{"ids", "q", "kind", "intent", "limit", "cursor", "doc_offset", "doc_limit", "evidence_offset", "evidence_limit", "claim_version", "record_version"} {
		if _, ok := facts.Properties.Get(field); !ok {
			t.Errorf("facts schema is missing %q", field)
		}
	}
	ids, ok := facts.Properties.Get("ids")
	if !ok || ids.Type != "array" || ids.Items == nil || ids.Items.Type != "string" {
		t.Fatalf("facts ids schema = %#v, want array of strings", ids)
	}
	for _, field := range []string{"doc_offset", "doc_limit", "evidence_offset", "evidence_limit", "claim_version", "record_version"} {
		prop, ok := facts.Properties.Get(field)
		if !ok || prop.Type != "integer" {
			t.Errorf("facts %s schema = %#v, want integer", field, prop)
		}
	}

	changes := coretool.SchemaOf(changesArgs{})
	if len(changes.Required) != 0 {
		t.Fatalf("changes args must all be optional, required = %v", changes.Required)
	}
	since, ok := changes.Properties.Get("since")
	if !ok || since.Type != "integer" {
		t.Fatalf("changes since schema = %#v, want integer", since)
	}
}

func TestArgumentsMapToReadVerbFlags(t *testing.T) {
	cases := []struct {
		name      string
		tool      string
		arguments string
		want      []string
	}{
		{"board empty string", boardToolName, "", []string{"board"}},
		{"board object", boardToolName, `{}`, []string{"board"}},
		{"wake defaults", wakeToolName, `{}`, []string{"wake"}},
		{"wake intent", wakeToolName, `{"intent":"in_x"}`, []string{"wake", "--intent", "in_x"}},
		{"wake trimmed intent", wakeToolName, `{"intent":"  in_x  "}`, []string{"wake", "--intent", "in_x"}},
		{"focus defaults", focusToolName, `{}`, []string{"focus"}},
		{"focus example", focusToolName, `{"layer":"cold","limit":5,"cursor":"c"}`, []string{"focus", "--layer", "cold", "--limit", "5", "--cursor", "c"}},
		{"focus focus layer copy-back", focusToolName, `{"layer":"focus"}`, []string{"focus", "--layer", "focus"}},
		{"focus all flags", focusToolName, `{"intent":"in_1","layer":"hot","limit":20,"cursor":"opaque=="}`, []string{"focus", "--intent", "in_1", "--layer", "hot", "--limit", "20", "--cursor", "opaque=="}},
		{"focus blank and zero omit", focusToolName, `{"intent":"  ","layer":" ","limit":0,"cursor":""}`, []string{"focus"}},
		{"facts ids array", factsToolName, `{"ids":["a","b"]}`, []string{"facts", "--ids", "a,b"}},
		{"facts ids trimmed", factsToolName, `{"ids":[" f_1 "," f_2 "]}`, []string{"facts", "--ids", "f_1,f_2"}},
		{"facts all filters", factsToolName, `{"q":"登录","kind":"vuln","intent":"in_1","limit":7,"cursor":"cur-1"}`, []string{"facts", "--q", "登录", "--kind", "vuln", "--intent", "in_1", "--limit", "7", "--cursor", "cur-1"}},
		{"facts ids keep other flags", factsToolName, `{"ids":["f_1"],"limit":3,"cursor":"c"}`, []string{"facts", "--ids", "f_1", "--limit", "3", "--cursor", "c"}},
		{"facts doc page", factsToolName, `{"ids":["f_1"],"doc_offset":120,"doc_limit":500}`, []string{"facts", "--ids", "f_1", "--doc-offset", "120", "--doc-limit", "500"}},
		{"facts doc zero offset selects doc only", factsToolName, `{"ids":["f_1"],"doc_offset":0}`, []string{"facts", "--ids", "f_1", "--doc-offset", "0"}},
		{"facts evidence page", factsToolName, `{"ids":["f_1"],"evidence_offset":20,"evidence_limit":5}`, []string{"facts", "--ids", "f_1", "--evidence-offset", "20", "--evidence-limit", "5"}},
		{"facts both windows", factsToolName, `{"ids":["f_1"],"doc_offset":0,"doc_limit":100,"evidence_offset":0,"evidence_limit":2}`, []string{"facts", "--ids", "f_1", "--doc-offset", "0", "--doc-limit", "100", "--evidence-offset", "0", "--evidence-limit", "2"}},
		{"facts claim version", factsToolName, `{"ids":["f_1"],"claim_version":1}`, []string{"facts", "--ids", "f_1", "--claim-version", "1"}},
		{"facts record version", factsToolName, `{"ids":["f_1"],"record_version":3}`, []string{"facts", "--ids", "f_1", "--record-version", "3"}},
		{"facts version with doc window", factsToolName, `{"ids":["f_1"],"claim_version":2,"doc_offset":0}`, []string{"facts", "--ids", "f_1", "--doc-offset", "0", "--claim-version", "2"}},
		{"playbooks defaults", playbooksToolName, `{}`, []string{"playbooks"}},
		{"playbooks table filters", playbooksToolName, `{"q":"redis","tag":"auth","status":"candidate","archived":"include","limit":3,"cursor":"c"}`, []string{"playbooks", "--q", "redis", "--tag", "auth", "--status", "candidate", "--archived", "include", "--limit", "3", "--cursor", "c"}},
		{"playbooks recall", playbooksToolName, `{"intent":"in_1","q":"redis","limit":3,"cursor":"c"}`, []string{"playbooks", "--intent", "in_1", "--q", "redis", "--limit", "3", "--cursor", "c"}},
		{"playbooks detail windows", playbooksToolName, `{"id":"pb_1","doc_offset":0,"doc_limit":500}`, []string{"playbooks", "--id", "pb_1", "--doc-offset", "0", "--doc-limit", "500"}},
		{"kb defaults", kbToolName, `{}`, []string{"kb"}},
		{"kb id", kbToolName, `{"id":"kb_1"}`, []string{"kb", "--id", "kb_1"}},
		{"kb id trimmed", kbToolName, `{"id":"  kb_1  "}`, []string{"kb", "--id", "kb_1"}},
		{"kb id ignores zero list fields", kbToolName, `{"id":"kb_1","q":"  ","tag":"  ","limit":0,"offset":0}`, []string{"kb", "--id", "kb_1"}},
		{"kb blank id is list", kbToolName, `{"id":"   ","q":"kerberos"}`, []string{"kb", "--q", "kerberos"}},
		{"kb search all", kbToolName, `{"q":" kerberos relay ","tag":"ad","limit":8,"offset":12}`, []string{"kb", "--q", "kerberos relay", "--tag", "ad", "--limit", "8", "--offset", "12"}},
		{"kb search q only", kbToolName, `{"q":"smb signing"}`, []string{"kb", "--q", "smb signing"}},
		{"kb tag only", kbToolName, `{"tag":"linux,privesc"}`, []string{"kb", "--tag", "linux,privesc"}},
		{"kb list zero defaults omitted", kbToolName, `{"q":"x","limit":0,"offset":0}`, []string{"kb", "--q", "x"}},
		{"kb limit at max", kbToolName, `{"limit":20}`, []string{"kb", "--limit", "20"}},
		{"changes defaults", changesToolName, `{}`, []string{"changes"}},
		{"changes since", changesToolName, `{"since":10}`, []string{"changes", "--since", "10"}},
		{"changes explicit zero since", changesToolName, `{"since":0}`, []string{"changes", "--since", "0"}},
		{"changes full", changesToolName, `{"since":18446744073709551615,"limit":3,"cursor":"c"}`, []string{"changes", "--since", "18446744073709551615", "--limit", "3", "--cursor", "c"}},
		{"readiness defaults", readinessToolName, `{}`, []string{"readiness"}},
		{"readiness intent", readinessToolName, `{"intent":"in_self"}`, []string{"readiness", "--intent", "in_self"}},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var requests []commandRequest
			run := func(_ context.Context, req commandRequest) processResult {
				requests = append(requests, req)
				return processResult{stdout: "ok\n"}
			}
			tools := toolsByName(t, newTools(run, time.Second))
			tool, ok := tools[test.tool]
			if !ok {
				t.Fatalf("unknown tool %q", test.tool)
			}
			ctx := contextWithToolEnv("", "SAKER_BIN=/turn/saker")
			result, err := tool.Execute(ctx, test.arguments)
			if err != nil {
				t.Fatalf("Execute returned error: %v", err)
			}
			if result.IsError {
				t.Fatalf("Execute failed: %s", coretool.ResultText(result))
			}
			if len(requests) != 1 {
				t.Fatalf("runner calls = %d, want 1", len(requests))
			}
			if got := requests[0].args; !slices.Equal(got, test.want) {
				t.Fatalf("argv = %v, want %v", got, test.want)
			}
		})
	}
}

// saker_kb is optional world knowledge, not project facts or a procedure. The
// description must keep that distinction, the brief-first offset pagination
// contract, and the bounded-body fallback visible before the model calls it.
func TestKBDescriptionStatesOptionalWorldKnowledgeAndOffsetPagination(t *testing.T) {
	full := toolsByName(t, newTools(nil, time.Second))[kbToolName]
	layered := toolsByName(t, newToolsForMode(nil, time.Second, readHelpModeLayered))[kbToolName]
	helpResult, err := newHelpTool().Execute(context.Background(), `{"topic":"kb"}`)
	if err != nil || helpResult.IsError {
		t.Fatalf("saker_help(kb) = %v, %v", helpResult, err)
	}
	for source, text := range map[string]string{
		"full": full.Description(), "layered": layered.Description(), "help": coretool.ResultText(helpResult),
	} {
		for _, want := range []string{
			"GENERAL TACTICS", "只读", "不是本项目的事实、前提或证据", "不是必做流程",
			"不要为读完整库", "列表行只是摘要", "所有词都须命中", "type=kb_page",
			"total 是匹配总数，不是本页条数", "id 与 q/tag/limit/offset 互斥",
			"next_offset", "has_more=false 时到底",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s kb description is missing world-knowledge/paging clause %q", source, want)
			}
		}
	}
	for _, want := range []string{
		"省略或 0 用默认 5、最大 20", "逗号分隔多个值表示都要满足", "offset 起始偏移（非负整数；缺省 0）", "description_truncated",
		"applicability_truncated", "source_truncated", "id_truncated", "license_truncated", "q_truncated", "command_truncated",
		"has_detail=false 表示没有正文", "created_at、revision", "type=kb_command", "有正文时再给 type=kb_detail",
		"type=kb_detail（id、bytes、offset=0、returned、has_more、detail）",
		"没有 CLI 续读参数", "$API/kb?id=<id>", "$SAKER_AGENT 或 $SAKER_BATTLE", "不写入、不修改知识库",
		"next_cursor 恒为空", "truncated=true 时本页不完整",
	} {
		if !strings.Contains(full.Description(), want) {
			t.Errorf("full kb description is missing contract clause %q", want)
		}
	}
	if got := coretool.ResultText(helpResult); got != full.Description() {
		t.Errorf("saker_help(kb) = %d bytes, want the full kb contract (%d bytes)", len(got), len(full.Description()))
	}
	if !strings.Contains(layered.Description(), "limit 缺省 5 最大 20") ||
		!strings.Contains(layered.Description(), "无 cursor，next_cursor 恒为空") ||
		!strings.Contains(layered.Description(), "忽略 next_offset") ||
		!strings.Contains(layered.Description(), "无 CLI 续读参数") {
		t.Error("layered kb description lost the offset-paging or bounded-body rules")
	}
}

// The kb schema names exactly the CLI flags and says which values are exclusive
// or bounded, so the model can see the contract without a help round-trip.
func TestKBSchemaDescribesFieldsAndBounds(t *testing.T) {
	schema := coretool.SchemaOf(kbArgs{})
	if len(schema.Required) != 0 {
		t.Fatalf("kb args must all be optional, required = %v", schema.Required)
	}
	for _, field := range []string{"id", "q", "tag", "limit", "offset"} {
		if _, ok := schema.Properties.Get(field); !ok {
			t.Errorf("kb schema is missing %q", field)
		}
	}
	if _, ok := schema.Properties.Get("query"); ok {
		t.Error("kb schema exposes query instead of q")
	}
	for _, field := range []string{"id", "q", "tag"} {
		prop, ok := schema.Properties.Get(field)
		if !ok || prop.Type != "string" {
			t.Errorf("kb %s schema = %#v, want string", field, prop)
		}
	}
	for _, field := range []string{"limit", "offset"} {
		prop, ok := schema.Properties.Get(field)
		if !ok || prop.Type != "integer" {
			t.Errorf("kb %s schema = %#v, want integer", field, prop)
		}
	}
	id, _ := schema.Properties.Get("id")
	for _, want := range []string{"互斥", "完整正文"} {
		if !strings.Contains(id.Description, want) {
			t.Errorf("kb id schema description is missing %q: %q", want, id.Description)
		}
	}
	q, _ := schema.Properties.Get("q")
	if !strings.Contains(q.Description, "所有词都须命中") {
		t.Errorf("kb q schema description is missing the all-terms rule: %q", q.Description)
	}
	limit, _ := schema.Properties.Get("limit")
	if !strings.Contains(limit.Description, "最大 20") {
		t.Errorf("kb limit schema description is missing the max bound: %q", limit.Description)
	}
	offset, _ := schema.Properties.Get("offset")
	for _, want := range []string{"非负整数", "互斥"} {
		if !strings.Contains(offset.Description, want) {
			t.Errorf("kb offset schema description is missing %q: %q", want, offset.Description)
		}
	}
}

// Search rows are briefs and detail rows carry the body; the tool passes the
// CLI text through unchanged and treats an empty page and an unknown id
// differently instead of inventing a result.
func TestKBExecuteSearchPassesThroughOutputAndUnknownIDError(t *testing.T) {
	t.Run("search", func(t *testing.T) {
		stdout := "type=kb_page\tscope=kb\tmode=search\tq=kerberos relay\ttags=ad\ttotal=9\toffset=5\tlimit=5\treturned=2\thas_more=true\tnext_offset=7\n" +
			"type=kb\tid=kb_1\ttitle=Relay\taliases=\ttags=ad\tdescription=trigger\thas_detail=true\tn_commands=1\n" +
			"truncated=false\ndropped=0\nhas_more=true\nnext_cursor=\n"
		var requests []commandRequest
		run := func(_ context.Context, req commandRequest) processResult {
			requests = append(requests, req)
			return processResult{stdout: stdout}
		}
		result, err := toolsByName(t, newTools(run, time.Second))[kbToolName].Execute(
			contextWithToolEnv("", "SAKER_BIN=/turn/saker", "SAKER_AUTH=Authorization: Bearer turn-secret"),
			`{"q":"kerberos relay","tag":"ad","offset":5,"limit":5}`,
		)
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}
		if result.IsError {
			t.Fatalf("search failed: %s", coretool.ResultText(result))
		}
		if len(requests) != 1 {
			t.Fatalf("runner calls = %d, want 1", len(requests))
		}
		wantArgs := []string{"kb", "--q", "kerberos relay", "--tag", "ad", "--limit", "5", "--offset", "5"}
		if got := requests[0].args; !slices.Equal(got, wantArgs) {
			t.Fatalf("argv = %v, want %v", got, wantArgs)
		}
		if got := coretool.ResultText(result); got != stdout {
			t.Errorf("search output was changed:\ngot  %q\nwant %q", got, stdout)
		}
	})

	t.Run("empty search is not an error", func(t *testing.T) {
		stdout := "type=kb_page\tscope=kb\tmode=search\tq=no-such-term\ttags=\ttotal=0\toffset=0\tlimit=5\treturned=0\thas_more=false\tnext_offset=\n" +
			"truncated=false\ndropped=0\nhas_more=false\nnext_cursor=\n"
		run := func(context.Context, commandRequest) processResult {
			return processResult{stdout: stdout}
		}
		result, err := toolsByName(t, newTools(run, time.Second))[kbToolName].Execute(
			contextWithToolEnv("", "SAKER_BIN=/turn/saker"), `{"q":"no-such-term"}`)
		if err != nil || result.IsError {
			t.Fatalf("empty search = %v, %v", coretool.ResultText(result), err)
		}
		if got := coretool.ResultText(result); got != stdout {
			t.Errorf("empty search output was changed: %q", got)
		}
	})

	t.Run("unknown id error passes through", func(t *testing.T) {
		var requests []commandRequest
		run := func(_ context.Context, req commandRequest) processResult {
			requests = append(requests, req)
			return processResult{stderr: "error=404 知识条目不存在\n", exitCode: 1}
		}
		result, err := toolsByName(t, newTools(run, time.Second))[kbToolName].Execute(
			contextWithToolEnv("", "SAKER_BIN=/turn/saker", "SAKER_AUTH=Authorization: Bearer turn-secret"),
			`{"id":"missing_kb"}`,
		)
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}
		if result == nil || !result.IsError {
			t.Fatalf("unknown id was not an error: %#v", result)
		}
		if len(requests) != 1 || !slices.Equal(requests[0].args, []string{"kb", "--id", "missing_kb"}) {
			t.Fatalf("requests = %#v, want one kb --id missing_kb call", requests)
		}
		text := coretool.ResultText(result)
		for _, want := range []string{"saker_kb", "执行失败（exit code 1）", "stderr:", "error=404", "知识条目不存在"} {
			if !strings.Contains(text, want) {
				t.Errorf("unknown id error %q is missing %q", text, want)
			}
		}
		for _, forbidden := range []string{"type=kb_page", "type=kb_detail", "turn-secret", "Authorization: Bearer"} {
			if strings.Contains(text, forbidden) {
				t.Errorf("unknown id error fabricated or leaked %q: %q", forbidden, text)
			}
		}
	})
}

func TestInvalidArgumentsAreRejectedBeforeRunningTheCLI(t *testing.T) {
	cases := []struct {
		name      string
		tool      string
		arguments string
		want      string
	}{
		{"unknown focus field", focusToolName, `{"layers":"cold"}`, "未知参数"},
		{"premises_query is not a tool argument", focusToolName, `{"premises_query":"/api/graph?root=intent:in_1"}`, "未知参数"},
		{"unknown board field", boardToolName, `{"verbose":true}`, "未知参数"},
		{"ids wrong type", factsToolName, `{"ids":"f_1,f_2"}`, "参数 JSON 无效"},
		{"empty ids array", factsToolName, `{"ids":[]}`, "ids 不能为空数组"},
		{"empty ids array does not become a list", factsToolName, `{"ids":[],"q":"x"}`, "ids 不能为空数组"},
		{"negative limit", focusToolName, `{"limit":-1}`, "limit 必须是非负整数"},
		{"invalid layer", focusToolName, `{"layer":"warmx"}`, "layer 只能是 hot/warm/cold/focus"},
		{"empty ids element", factsToolName, `{"ids":["f_1",""]}`, "ids[1] 不能为空"},
		{"negative doc offset", factsToolName, `{"ids":["f_1"],"doc_offset":-1}`, "doc_offset 必须是非负整数"},
		{"negative doc limit", factsToolName, `{"ids":["f_1"],"doc_limit":-2}`, "doc_limit 必须是非负整数"},
		{"negative evidence offset", factsToolName, `{"ids":["f_1"],"evidence_offset":-1}`, "evidence_offset 必须是非负整数"},
		{"negative evidence limit", factsToolName, `{"ids":["f_1"],"evidence_limit":-3}`, "evidence_limit 必须是非负整数"},
		{"doc window needs one id", factsToolName, `{"ids":["f_1","f_2"],"doc_offset":0}`, "只能与恰好一个 ids 元素一起使用"},
		{"evidence window needs ids", factsToolName, `{"evidence_limit":5}`, "只能与恰好一个 ids 元素一起使用"},
		{"claim version needs one id", factsToolName, `{"ids":["f_1","f_2"],"claim_version":1}`, "只能与恰好一个 ids 元素一起使用"},
		{"record version needs one id", factsToolName, `{"record_version":1}`, "只能与恰好一个 ids 元素一起使用"},
		{"both version selectors", factsToolName, `{"ids":["f_1"],"claim_version":1,"record_version":1}`, "互斥"},
		{"zero claim version", factsToolName, `{"ids":["f_1"],"claim_version":0}`, "必须是从 1 开始的整数"},
		{"zero record version", factsToolName, `{"ids":["f_1"],"record_version":0}`, "必须是从 1 开始的整数"},
		{"negative claim version", factsToolName, `{"ids":["f_1"],"claim_version":-1}`, "参数 JSON 无效"},
		{"negative record version", factsToolName, `{"ids":["f_1"],"record_version":-1}`, "参数 JSON 无效"},
		{"playbooks doc window needs id", playbooksToolName, `{"doc_offset":0}`, "只能与 id 一起使用"},
		{"playbooks doc limit needs id", playbooksToolName, `{"doc_limit":5}`, "只能与 id 一起使用"},
		{"playbooks negative doc offset", playbooksToolName, `{"id":"pb_1","doc_offset":-1}`, "doc_offset 必须是非负整数"},
		{"playbooks negative doc limit", playbooksToolName, `{"id":"pb_1","doc_limit":-2}`, "doc_limit 必须是非负整数"},
		{"playbooks negative limit", playbooksToolName, `{"limit":-1}`, "limit 必须是非负整数"},
		{"playbooks id plus list field", playbooksToolName, `{"id":"pb_1","archived":"exclude"}`, "不能同时给列表参数"},
		{"playbooks id plus q", playbooksToolName, `{"id":"pb_1","q":"redis"}`, "不能同时给列表参数"},
		{"playbooks id plus limit", playbooksToolName, `{"id":"pb_1","limit":3}`, "不能同时给列表参数"},
		{"playbooks id plus cursor", playbooksToolName, `{"id":"pb_1","cursor":"c"}`, "不能同时给列表参数"},
		{"playbooks id plus intent", playbooksToolName, `{"id":"pb_1","intent":"in_1"}`, "不能同时给列表参数"},
		{"playbooks recall plus table filter", playbooksToolName, `{"intent":"in_1","status":"candidate"}`, "召回模式不使用"},
		{"playbooks invalid status", playbooksToolName, `{"status":"unknown"}`, "status 只能是"},
		{"playbooks invalid archived", playbooksToolName, `{"archived":"maybe"}`, "archived 只能是"},
		{"kb unknown query field", kbToolName, `{"query":"redis"}`, "未知参数"},
		{"kb unknown tags field", kbToolName, `{"tags":"ad"}`, "未知参数"},
		{"kb wrong q type", kbToolName, `{"q":["redis"]}`, "参数 JSON 无效"},
		{"kb negative limit", kbToolName, `{"limit":-1}`, "limit 必须是非负整数"},
		{"kb limit above max", kbToolName, `{"limit":21}`, "limit 不能超过 20"},
		{"kb negative offset", kbToolName, `{"offset":-1}`, "offset 必须是非负整数"},
		{"kb id plus q", kbToolName, `{"id":"kb_1","q":"redis"}`, "不能同时给列表参数"},
		{"kb id plus tag", kbToolName, `{"id":"kb_1","tag":"ad"}`, "不能同时给列表参数"},
		{"kb id plus limit", kbToolName, `{"id":"kb_1","limit":3}`, "不能同时给列表参数"},
		{"kb id plus offset", kbToolName, `{"id":"kb_1","offset":3}`, "不能同时给列表参数"},
		{"kb id plus all list fields", kbToolName, `{"id":"kb_1","q":"redis","tag":"ad","limit":3,"offset":3}`, "冲突：limit、offset、q、tag"},
		{"malformed json", factsToolName, `{`, "参数 JSON 无效"},
		{"trailing content", factsToolName, `{} {}`, "多余内容"},
		{"negative since", changesToolName, `{"since":-1}`, "参数 JSON 无效"},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			run := func(context.Context, commandRequest) processResult {
				calls++
				return processResult{stdout: "should not run\n"}
			}
			tools := toolsByName(t, newTools(run, time.Second))
			ctx := contextWithToolEnv("", "SAKER_BIN=/turn/saker", "SAKER_AUTH=Authorization: Bearer turn-secret")
			result, err := tools[test.tool].Execute(ctx, test.arguments)
			if err != nil {
				t.Fatalf("Execute returned error: %v", err)
			}
			if calls != 0 {
				t.Fatalf("CLI ran %d times for invalid arguments", calls)
			}
			if !result.IsError {
				t.Fatalf("invalid arguments were accepted: %s", coretool.ResultText(result))
			}
			text := coretool.ResultText(result)
			for _, want := range []string{"参数无效", test.want, "未读取任何数据"} {
				if !strings.Contains(text, want) {
					t.Errorf("error text %q does not contain %q", text, want)
				}
			}
			if strings.Contains(text, "turn-secret") {
				t.Fatalf("argument error leaked SAKER_AUTH: %q", text)
			}
		})
	}
}
