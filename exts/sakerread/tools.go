package sakerread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	aop "github.com/chainreactors/cyber/aop"
	coretool "github.com/chainreactors/cyber/core/tool"
)

const (
	sakerToolPrefix = "saker_"

	// The topic names are the CLI read verbs and the saker_help topic values;
	// each tool name is the prefix plus its topic so the two cannot drift.
	boardTopic     = "board"
	wakeTopic      = "wake"
	focusTopic     = "focus"
	factsTopic     = "facts"
	changesTopic   = "changes"
	readinessTopic = "readiness"
	playbooksTopic = "playbooks"
	kbTopic        = "kb"

	boardToolName     = sakerToolPrefix + boardTopic
	wakeToolName      = sakerToolPrefix + wakeTopic
	focusToolName     = sakerToolPrefix + focusTopic
	factsToolName     = sakerToolPrefix + factsTopic
	changesToolName   = sakerToolPrefix + changesTopic
	readinessToolName = sakerToolPrefix + readinessTopic
	playbooksToolName = sakerToolPrefix + playbooksTopic
	kbToolName        = sakerToolPrefix + kbTopic

	helpToolName = "saker_help"
)

// readToolNames lists the eight Saker read-only CLI verbs in registration
// order. saker_help is deliberately not in this list: it is a local contract
// lookup that never runs the CLI or reads the ledger, and it is registered only
// in layered mode.
var readToolNames = []string{
	boardToolName, wakeToolName, focusToolName, factsToolName, changesToolName, readinessToolName, playbooksToolName, kbToolName,
}

// readToolTopics are the eight saker_help topic values in fixed order; each is
// the read tool name without the saker_ prefix.
var readToolTopics = []string{
	boardTopic, wakeTopic, focusTopic, factsTopic, changesTopic, readinessTopic, playbooksTopic, kbTopic,
}

// The output guides are shared so every tool states the same trailer contract
// the CLI writes: the four lines are always present, and the two pairs answer
// different questions. The model must retry a clipped segment with a smaller
// page instead of following an empty cursor, and may continue a complete page
// with the opaque cursor. Whether to continue is decided by has_more alone: a
// cursor that is still printed while has_more=false is a watermark, not an
// invitation to read another page.
const (
	paginatedOutputGuide = "返回 Saker 只读 CLI 文本：每行 type=…，末尾固定四行 trailer：truncated=…、dropped=…、has_more=…、next_cursor=…。truncated/dropped 是显示预算裁剪，has_more/next_cursor 是服务端分页：truncated=true 时 next_cursor 为空、保持其他参数换小 limit 重试；未截断且 has_more=true 时 next_cursor 原样给 cursor；has_more=false 时忽略 next_cursor（可能只是 watermark）。"

	nonPagedOutputGuide = "返回 Saker 只读 CLI 文本：每行 type=…，末尾固定四行 trailer：truncated=…、dropped=…、has_more=…、next_cursor=…。truncated/dropped 是显示预算裁剪；不分页，has_more=false、next_cursor 为空，不能续读。"

	wakeOutputGuide = "返回 Saker 只读 CLI 文本：各段每行 type=…，末尾固定四行 trailer：truncated=…、dropped=…、has_more=…、next_cursor=…。truncated/dropped 是显示预算裁剪，各段独立预算；被裁剪段落后写 type=notice section=<board|focus|readiness> dropped=<N>，按 section 用对应读工具重读。has_more/next_cursor 来自 focus 段分页（wake 自身无 limit/cursor，游标属于 saker_focus，不能传回 wake）：truncated=true 时不续读；未截断且 has_more=true 时把 next_cursor 原样作为 saker_focus 的 cursor。"

	factsOutputGuide = "返回 Saker 只读 CLI 文本：每行 type=…，末尾固定四行 trailer：truncated=…、dropped=…、has_more=…、next_cursor=…。truncated/dropped 是显示预算裁剪，has_more/next_cursor 是服务端分页。截断恢复按模式：列表模式 truncated=true 时 next_cursor 为空、保持过滤参数换小 limit 重试；未截断且 has_more=true 时 next_cursor 原样给 cursor；has_more=false 时忽略 next_cursor（可能仍是 watermark）。ids 模式无服务端分页且忽略 limit/cursor（has_more=false、next_cursor 为空）：多 id 预览 truncated=true 时拆批或逐个传 id（换 limit 无效）；单 id truncated=true 时按 next_offset 用 doc_offset/doc_limit 或 evidence_offset/evidence_limit 续读，不要拆 ids。多 id 批量读取的总预算上限为 5 分钟；达到上限仍超时会终止 CLI，届时拆批或逐个 id 读取。"

	playbooksOutputGuide = "返回 Saker 只读 CLI 文本：每行 type=…，末尾固定四行 trailer：truncated=…、dropped=…、has_more=…、next_cursor=…。truncated/dropped 是显示预算裁剪，has_more/next_cursor 是服务端分页。截断恢复按模式：列表模式 truncated=true 时 next_cursor 为空、保持过滤参数换小 limit 重试；未截断且 has_more=true 时 next_cursor 原样给 cursor；has_more=false 时忽略 next_cursor（可能仍是 watermark）。id 模式无服务端分页（has_more=false、next_cursor 为空），不能用列表 limit/cursor 续读（同时给会报参数冲突）；正文按 next_offset 续读：首次读正文不要传 doc_limit，续读时把上一页 next_offset 原样填进 doc_offset，不要自行估算或用逐小段试探；元数据、来源与标签仍返回。"

	kbOutputGuide = "返回 Saker 只读 CLI 文本：每行 type=…，末尾固定四行 trailer：truncated=…、dropped=…、has_more=…、next_cursor=…。truncated/dropped 是显示预算裁剪，不等于服务端分页：列表模式 truncated=true 时本页不完整，不要当作全部，保持 offset 换小 limit 重试或改用 HTTP；列表模式 has_more/next_offset 是服务端分页，next_cursor 恒为空，未截断且 has_more=true 时把 next_offset 原样作为 offset 续读，has_more=false 时到底、忽略 next_offset。id 模式的 has_more 表示正文超出本页预算未完整展示（next_cursor 为空，没有 CLI 续读参数），改用 HTTP 读全文。"

	errorGuide = "非 0 退出返回错误文本（含退出码与 CLI stderr 原因）；缺 Saker 环境、超时或取消也返回明确错误文本，不要当成空结果。仅 Saker 会话可用。"
)

const (
	boardToolDescription = "读取 Saker 账本 board（只读，无参数，不分页）：项目状态、计数与列表。" +
		nonPagedOutputGuide +
		"首部 project 含 generated_at；counts 的 goals 行给 total/met/closed/open/needs_review（open=total-met-closed，needs_review 为账本真实总数，不是截断列表长度）；counts 后按可用性给 capacity（free 未设上限时省略）、coordination、run_attention、progress；随后列表行，frontier 另含 premise_out_of_scope、eval_pass（有判定才出现）、eval_reason、last_stop、declared。" +
		"列表是服务端有界摘要：done 最多 10 行、其余每类最多 20 行；被裁剪的列表输出 type=limits list=<list> shown=<n> total=<m> cut=true，list 取 open/stopped/waiting/running/done/frontier/findings/notes/goals.open/goals.needs_review（未裁剪不输出）。limits 是服务端 top-N、不是显示裁剪，truncated=true 才是显示裁剪。" +
		"看到 limits 或 truncated 时不要当作全部：完整枚举用 HTTP API $SAKER_BATTLE/intents、$SAKER_BATTLE/facts、$SAKER_BATTLE/changes、$SAKER_BATTLE/graph（limit/cursor 分页）、$SAKER_BATTLE/focus 与 $SAKER_BATTLE/goals；明细续读 saker_facts/saker_changes/saker_focus。board 的 fact/intent 行只是索引，不含正文；摘要、claim_form、applies_to、source_ref 等用 saker_facts 或相应 API 读。" +
		errorGuide

	wakeToolDescription = "读取 Saker 唤醒摘要：一次返回 board、focus、readiness 三段（以 ## board/focus/readiness 分段）。只读，本身不分页（无 limit/cursor）；intent 始终可选，省略用 SAKER_SELF；无 SAKER_SELF 时只跳过 focus/readiness 段并给提示，仍返回 board。focus 段是默认焦点层（hot+warm，不含 cold；要看 cold 用 saker_focus layer=cold）；readiness 段同 saker_readiness（含顶部 notice；native 不校验原件字节，需校验用 HTTP ?verify_bytes=1）。" +
		wakeOutputGuide +
		errorGuide

	focusToolDescription = "读取 Saker 当前意图焦点页：事实按 hot/warm/cold 分层，给计数与游标。只读，分页。参数：intent（仅当 SAKER_SELF 非空时可省略，省略用 SAKER_SELF；SAKER_SELF 为空时必填，缺省会由 CLI 报错）；layer（hot/warm/cold/focus；省略或 focus=hot+warm 焦点索引、不含 cold，cold 用 layer=cold；输出 layer=focus 可照抄回传）；limit；cursor（上一页 next_cursor 原样传回）。" +
		paginatedOutputGuide +
		"首行 counts 给各层计数、total 与快照 epoch、seq（0 表示该层无行，不是数据缺失）；total 为当前 layer 行数（focus=hot+warm，cold=cold），非三层之和。counts 行的 premises_query 是项目面 HTTP 路径（以 /api 开头；去掉前导 /api 后接 $SAKER_BATTLE，例如 premises_query=/api/graph?root=... 时项目面读法是 GET $SAKER_BATTLE/graph?root=...），不是 saker_focus 的工具参数，schema 没有该参数、传入会按未知参数拒绝；本工具只接受 intent/layer/limit/cursor。行给身份、withdrawn、missing、temperature、reasons；可见行再给 claim_version（断言版本；为 0 或未知时省略，省略不是 0 版本）、record_version（该行在快照里的记录/行修订版本；缺失时省略）、title、summary（最多 240 字符，裁剪时末尾追加省略号并标 summary_truncated=true）、applies_to、observed_at、effective_at。temperature（hot/warm/cold）来自 reasons，说明本任务为何引用该行（required/pinned/reference 为 hot，provenance/same_recorded_entity/same_recorded_scope 为 warm，其余为 cold），不代表该事实为真或已有证据；missing 表示本任务引用但当前快照缺该行，不是「未加载」；没有 applies_to 是作用域未记录，不是整主机已测。withheld=true 的行只给身份、状态、temperature、reasons、withheld_reason、withheld_note，不给 title/summary/claim_version/record_version/applies_to/时间，不是空事实或不存在。" +
		errorGuide

	factsToolDescription = "读取 Saker 事实（只读）。不带 ids 时列表（q、kind、intent 过滤，limit、cursor 分页）；带 ids 时按 id 读详情（fact_meta 元数据、fact_doc 正文、fact_evidence 证据 id）；ids 模式忽略列表参数，trailer 的 has_more=false、next_cursor 为空；ids 不能是空数组（报错），读列表请省略 ids。单 id 详情用 doc_offset/doc_limit（正文字节窗口）、evidence_offset/evidence_limit（证据 id 窗口）。" +
		"ids 模式可按显式版本读历史：加 claim_version（断言版本）或 record_version（记录/行版本），两者互斥且只允许恰好一个 ids；0、负数、非整数或同时给会报错。省略或给当前版本时仍走当前投影：会话对当前已撤回/更正的记录仍返回 withheld，不展示正文；claim_version 小于当前断言时读该断言在历史中的最后一行（含当时标题等），record_version 小于当前记录时读该精确记录行（可读当前断言被撤回/更正前的正文）。历史结果先输出 type=fact_version 行（fact、historical、selection、claim_version、record_version、current_claim_version、current_record_version、claim_hash；给了哪个选择器就带对应的 requested_*），再给所选版本的 fact/evidence 与原有详情；selected 的 claim_version/record_version 不是 current_*。历史行按原值返回，不回退当前、不用当前改写；未知版本 404 并说明，不把当前值填进未知。历史版本只供核对当时依据，不构成本轮当前前提；核验记录仍只有操作员可读。" +
		"列表首行固定 type=page，给 scope=facts、q/kind/intent、total、epoch、seq（零结果也输出，total=0）。列表行带 claim_version（断言版本）；summary 最多 80 字符，裁剪时 summary_truncated=true；列表行与详情头另给 confidence_state（not_recorded|declared|legacy_unrecorded）、proof 与 proof_state。ids 详情头在 claim_version 旁另给 record_version（当前记录/行修订版本；取事实详情顶层 version，不是快照 epoch/seq，也不是 claim_version）。可见的列表行与详情 head（含多 id 预览）的 evidence 是已登记证据数；若该行保留未确认全部登记的可解析文件声明路径集合（不含缺失文件/URL/artifact 引用），另给 declared_evidence=N（保留的声明原件数，不是未登记数、也不是完整声明集合；其中可能已有登记项）、evidence_incomplete=true 与 evidence_note（具体未登记项账本未记录，无法确定）；列表/详情头不返回声明路径或正文，未登记证据不进入证据窗口。evidence=0 且有 declared_evidence 不是「没有证据」；不要用 evidence 与 declared_evidence 相减推断未登记数量；声明原件未登记完可能尚未收口或保全失败。缺失文件、URL、artifact 等无已登记原件的引用另给 refs_count=N 与 refs=<逗号分隔的 file:<locator>|url:<locator>|artifact:<locator>，按 wire 顺序；连接后超过 400 字符时截断并给 refs_truncated=true（refs_count 仍为全量）；无 refs 不输出；withheld 行不输出 refs，未遮罩的 withdrawn 行（操作员/显式历史读）仍按其 refs 输出；refs 不计入 evidence，不是「没有证据」，也不是完整保全的证明。列表行与详情头的 withdrawn、confidence_state、proof_state 以读投影为准，旧投影缺这些字段才回退派生；withdrawn=true 而投影没有 withdrawn_at 时留空，不推断时间。续读以 has_more 为准：has_more=false 时忽略 next_cursor（可能仍是 watermark），不要续读。" +
		"单个 id 默认自动分页到预算内：按 next_offset 传 doc_offset 或 evidence_offset；只带 doc 返回正文窗口、只带 evidence 返回证据窗口，同给时都返回；元数据与 fact_meta 始终返回；offset/next_offset 分别是正文（已归一换行/制表符）字节偏移与证据 id 条数偏移，limit 是上限。fact_meta 给完整摘要（最多 400 字符，裁剪时 summary_truncated=true）、claim_form 空=未声明（不默认 observation）、applies_to（kind:value 或空）、entity_ref、observed_at/effective_at（空=未提供）、source_ref、severity、可选 severity_basis（非空才输出；最多 500 字符，说明定级依据或为何未定级；输出超过 400 字符时裁剪并给 severity_basis_truncated=true，完整值走 HTTP）、tags；时间为空不是 0 或当前时间。fact_meta 在 refs 非空时末尾追加同一组 refs_count/refs/refs_truncated（列表行同口径）。" +
		"显式传任一 evidence 参数时，fact_evidence 后给 type=evidence 行（证据元数据；当前会话不可见时 unavailable=true，不暴露隐藏原件）；放不下时 type=notice 说明只给部分证据，改用更小 evidence 窗口或 HTTP；默认自动页只给证据 id。" +
		"单条证据超预算时 fact_evidence 带 blocked=true、has_more=true、next_offset 为空：该阻塞证据未展示，需 HTTP 或读原件；若 offset+1 后还有证据，用 evidence_offset=<offset+1> 续读，不要循环同一 offset；没有后续则不再续读。" +
		"默认读取当前版本，续读核对 fact 行的 claim_version（断言版本），变化时从 offset=0 重读；record_version 是当前记录版本，claim_version 是断言版本，两者不是同一计数。显式版本读取不改变默认当前语义：历史结果带 historical=true，当前版本的 fact 行仍按当前遮罩处理。withheld=true 的 fact 行只给身份、撤回状态与原因，不是空事实或不存在，也没有字段窗口。" +
		"多个 id 整批原子：任一 id 失败即整批失败、不返回部分结果，错误文本含失败 id；要部分结果逐个传 id。多个 id 只给有界预览，读完须单独传该 id；多 id 预览截断按后文 ids 模式拆批/逐个读；单 id 记录本身超预算时不建议拆 ids，用字段窗口续读或 HTTP/原件。" +
		factsOutputGuide +
		errorGuide

	changesToolDescription = "读取 Saker 变更页：先给当前窗口（epoch、seq、pending），再给 watermark 之后的变更。只读，分页。参数可选：since（非负 watermark，省略从头）、limit、cursor（原样传回 next_cursor）。" +
		paginatedOutputGuide +
		"每行 change 另含（有值才出现）fields（逗号分隔的改动字段名）、tx（事务）、reason（原因）；fields 裁到 80 字符时带 fields_truncated=true。行里的 version 是该事件写行后的记录版本（事件版本），不是当前记录的 record_version，也不是断言的 claim_version；当前记录版本用 saker_facts ids 或 saker_focus 的 record_version，断言版本用 saker_facts/saker_focus 的 claim_version。变更行不打印字段值或 title：要看值或标题，用 saker_facts 按 id 读对应事实（或 HTTP）。" +
		errorGuide

	readinessToolDescription = "读取 Saker 当前意图的前提就绪情况：每个 premise 的状态、完整性与原因。只读，不分页；intent（仅当 SAKER_SELF 非空时可省略，省略用 SAKER_SELF；SAKER_SELF 为空时必填，缺省会由 CLI 报错）。" +
		nonPagedOutputGuide +
		"首行 readiness 给 intent、target_entity_refs、premises（前提总数）；随后顶部 notice 说明无分页/游标：truncated=true 或 dropped>0 时内容不完整，不要据此断言全部前提，改用项目面 HTTP GET $SAKER_BATTLE/intents/<id>/readiness 读全部前提。native 不校验原件字节：带已登记证据时 integrity=not_checked 表示未校验（不是通过），字节校验用该地址加 ?verify_bytes=1 或读原件。premise 行给 id、status、integrity、evidence（已登记证据数）、title、observed_at/effective_at、entity_ref、scope、reason、notice；claim_version 为 0 或未知省略，premise_out_of_scope=true 仅跨目标前提；若保留未确认全部登记的可解析文件声明路径集合（不含缺失文件/URL/artifact 引用），另给 declared_evidence=N（保留的声明原件数，不是未登记数、也不是完整声明集合；其中可能已有登记项）、evidence_incomplete=true、evidence_note（具体未登记项账本未记录，无法确定；可能尚未收口或保全失败）；未确认保全的声明不计入 integrity 通过；recorded 行有缺失文件/URL/artifact 等无原件引用时给 refs_count/refs/refs_truncated（同 facts 口径：逗号分隔 file:/url:/artifact:，400 字符截断；不计入 evidence；withdrawn/missing 行不输出）；review_id/verifier_run 仅在当前断言存在有效通过核验时出现，缺失不等于未核验或未通过，这里只给核验引用，不提供核验正文。" +
		errorGuide

	playbooksToolDescription = "读取 Saker 战场知识（打法，只读）。不带 id 为列表：带 intent 时按该意图相关词与条件匹配排序参考条目（不召回 archived、retired；dead_end 保留供参考，不是禁用重试；score/match/missing_tags 只是检索信号，不是系统推荐、优先级或必须采用的下一步），可选 q、limit、cursor；不带 intent 时读完整知识表，可选 q、tag（trim + 忽略大小写精确匹配）、status（confirmed|candidate|retired）、archived（exclude|include|only，缺省 exclude）、limit、cursor。id 模式按 id 读取单条详情，与列表参数（intent/q/tag/status/archived/limit/cursor）互斥、同时给会报错，不能用列表 limit 续读；列表行只是索引，正文和来源用 id 读。" +
		playbooksOutputGuide +
		"列表首行固定 type=page，给 scope=playbooks、mode=table|recall、过滤条件、total、epoch、seq（零结果也输出，total=0）。知识表行给 id、status、archived、title、when（最多 400 字符，裁剪时 when_truncated=true）、outcome、origin、intent_id、updated_at、content_version、tags、source_changed/content_changed；匹配行给 id、status、title、when、outcome、score、match、match_method（tags|recorded_graph）、structure_state（unspecified|matched|missing|unknown）、bindings（匹配节点 name=fact:<id>|intent:<id>，按节点名排序、逗号连接）、bindings_truncated、missing_tags、supporting_facts、source_changed/content_changed、tactic_reference（当前 intent 的来源事实跨目标时为 true，只作打法参考，不是当前目标前提；score/match 只是检索排序信号，不是推荐或优先级）。普通 tags 是检索标签、不是前提；required_tags 是全局条件，全部由当前上下文事实的 tags 满足才计固定条件分，缺失仍列 missing_tags、不硬过滤，普通 tags 只参与检索与 tag 过滤。pattern 结构 matched 且 required_tags 全满足才计固定结构分（不按节点/边数放大），unknown/missing 不加结构分；结构 matched 但缺 required_tags 时仍给 bindings，整体 match=missing；bindings 只在 structure_state=matched 时非空。confirmed 只在读时仍成立时加权（status=confirmed 且来源与内容仍受当前支持），不按回执数或存储 status 单独加权；确认加权不绕过查询命中，也不把 missing/unknown 变成 matched。status 是读面派生的 confirmed/candidate/retired；source_changed/content_changed 为 true 表示原确认不再被当前来源/内容支持。" +
		"id 详情给 type=playbook（知识文本与标签、intent_id、updated_at、content_version、tags、required_tags）、type=playbook_source（from_facts=id 或 id@断言版本，不带 @ 表示未绑定；from_facts_count/from_facts_truncated；source_changed/content_changed 及 source_change/content_change；来源事实用 saker_facts 按 id 读当前断言与证据）、type=playbook_doc（bytes/offset/returned/has_more/next_offset/doc）。标签、来源与变化原因被裁剪时随对应 *_truncated；结构化 pattern、确认/整理历史不在本读面。正文是归一换行/制表符后的字节窗口；单 id 默认自动装页到预算内，按 next_offset 传 doc_offset 续读，doc_limit 省略或 0 自动适配预算；续读核对 content_version，变化从 offset=0 重读，不拼接跨内容窗口。正文未展示不是空正文；notice 给续读偏移。" +
		"打法正文和来源是历史经验，不是本轮已确认事实、不是当前前提或证据，读取后按现场核对；dead_end 只表示先前未走通的参考，不是禁用重试，也不证明当前目标不可达。" +
		errorGuide

	kbToolDescription = "读取 Saker 世界知识（GENERAL TACTICS 通用打法经验，只读）。这是可选的参考经验：不是本项目的事实、前提或证据（项目事实用 saker_facts），不是必做流程，也不是基础教程；是否查询、是否适用、是否采纳由你按当前目标与现场证据判断，采用前先在目标上验证。本工具只读查询，不写入、不修改知识库。可查询当前已发布条目，不要为读完整库而逐页列举；可用 q/tag 收窄，先看摘要，正文用 id 单条读取。" +
		"参数：id 按 id 读取单条完整正文与命令；id 与 q/tag/limit/offset 互斥、同时给会报错；不带 id 为搜索/列表：q 检索词（按空白/标点拆词，所有词都须命中；省略或空表示不按词过滤），tag 标签精确过滤（忽略大小写；逗号分隔多个值表示都要满足），limit 每页条数（正整数；省略或 0 用默认 5、最大 20），offset 起始偏移（非负整数；缺省 0）。" +
		"列表行只是摘要（id、title、description、aliases、tags、applicability、source、source_refs、license、updated_at、has_detail、n_commands），不含正文和命令；description 是触发场景摘要。id/description/applicability/source/source_refs/q/command 为长字段（最多 400 字符），title/aliases/tags/license 为短字段（最多 80 字符），裁剪时分别带 id_truncated、title_truncated、description_truncated、applicability_truncated、source_truncated、source_refs_truncated、license_truncated、aliases_truncated、tags_truncated、q_truncated、command_truncated=true；裁剪值不是全值，完整来源或适用条件用 id 或 HTTP 取；has_detail=false 表示没有正文，n_commands 是命令数。列表首行固定 type=kb_page，给 scope=kb、mode=list|search、q、tags、total、offset、limit、returned、has_more、next_offset：total 是匹配总数，不是本页条数（零结果也输出 total=0），returned 是本页行数；用 total/offset/returned/has_more 判断是否读完，不要用「本页是否满 limit」。" +
		"id 模式先给 type=kb（在摘要字段外加 created_at、revision），有命令时给 type=kb_command（index、command），有正文时再给 type=kb_detail（id、bytes、offset=0、returned、has_more、detail）；detail 是归一空白后的完整正文。detail 的 has_more=true 或 notice 说明正文（或命令）超出本页预算未完整展示，没有 CLI 续读参数，不要收窄试探；改用 HTTP GET $API/kb?id=<id>（$API 即 $SAKER_AGENT 或 $SAKER_BATTLE）读全文。列表搜索也可用 HTTP GET $API/kb?q=…&tags=…&limit=…&offset=…。" +
		kbOutputGuide +
		errorGuide
)

// layeredOutputGuide is the shared resident trailer/error contract for the
// short descriptions used when SAKER_READ_HELP=layered. It keeps the four
// trailer fields and the "errors are not empty results" rule in one place
// instead of repeating them in eight descriptions; saker_help(topic) returns
// the full tool-specific text, including paging rules that differ by tool.
const layeredOutputGuide = "返回 Saker 只读 CLI 文本：每行 type=…，末尾固定四行 trailer：truncated=…、dropped=…、has_more=…、next_cursor=…。truncated/dropped 是显示预算裁剪，has_more/next_cursor 是服务端分页；仅 Saker 会话可用，缺环境、超时、取消或非 0 退出返回错误文本（含退出码与 stderr），不是空结果。"

const boardLayeredDescription = "读取 Saker 账本 board（只读，无参数，不分页）：项目状态、计数与列表。列表是服务端有界摘要（done 最多 10 行、其余每类最多 20 行），被裁剪列表给 type=limits（服务端 top-N，不是显示裁剪）；完整枚举走项目面 HTTP（$SAKER_BATTLE 的 intents/facts/changes/graph/focus/goals）。goals 计数是账本真实总数，不是截断列表长度；fact/intent 行只是索引，摘要与正文用 saker_facts；字段与计数口径见 saker_help({topic:\"board\"})。" + layeredOutputGuide

const wakeLayeredDescription = "读取 Saker 唤醒摘要（只读）：返回 board、focus、readiness 三段。intent 始终可选，省略用 SAKER_SELF；无 SAKER_SELF 时只跳过 focus/readiness，仍返回 board。wake 无 limit/cursor；被裁剪段给 type=notice section=<board|focus|readiness> dropped=<N>，按 section 用对应读工具重读。focus 段默认 hot+warm（cold 用 saker_focus layer=cold）；readiness 的 integrity=not_checked 不是通过（字节校验用 HTTP ?verify_bytes=1）。has_more/next_cursor 来自 focus 段分页，游标属于 saker_focus、不能传回 wake：truncated=true 时不续读；未截断且 has_more=true 时作为 saker_focus 的 cursor 传回。完整契约见 saker_help({topic:\"wake\"})。" + layeredOutputGuide

const focusLayeredDescription = "读取 Saker 当前意图焦点页（只读，分页）：事实按 hot/warm/cold 分层，给计数与游标。intent 仅当 SAKER_SELF 非空时可省略（省略用 SAKER_SELF）；SAKER_SELF 为空时必填，缺省会由 CLI 报错。layer 省略或 focus=hot+warm（不含 cold），cold 用 layer=cold；limit；cursor 原样传回 next_cursor（truncated=true 时换小 limit 重试，next_cursor 为空；未截断且 has_more=true 时续读；has_more=false 时忽略）。counts 行的 premises_query 是项目面 HTTP 路径（以 /api 开头；去掉 /api 后接 $SAKER_BATTLE），不是 saker_focus 的工具参数，schema 无此参数、传入会被拒绝。withheld=true 行不是空事实/不存在，missing 不是未加载，temperature 只是引用原因、不代表为真或已有证据；claim_version 与 record_version 不是同一计数。字段与完整规则见 saker_help({topic:\"focus\"})。" + layeredOutputGuide

// factsLayeredDescription is the short always-resident contract used when
// SAKER_READ_HELP=layered. It keeps the honesty-critical semantics: what the
// tool reads, how list mode differs from ids mode, how one id's detail windows
// continue with next_offset, that several ids only get bounded previews and
// fail atomically, that every read is the current version and claim_version
// must be checked across pages, what withheld rows mean, that undisplayed
// content is not absent, that a declared-path set not confirmed fully
// registered is not "no evidence" (and its size is not a pending count), and
// that errors are not empty results. It also states that a single id is
// auto-paged to the page budget, so the model does not have to guess a small
// window, and puts the saker_help pointer (with the edge cases that call for
// it) before the details. Do not cut these safety clauses to shorten it.
const factsLayeredDescription = "读取 Saker 事实（只读）。遇 blocked 等边界查 saker_help({topic:\"facts\"})。不带 ids 列表（q/kind/intent，limit/cursor 分页）：首行 type=page 含 total/epoch/seq，零结果也有；行带 claim_version（断言版本），ids 头另给 record_version（当前记录版本）；summary 80 字符、裁剪时 summary_truncated=true；列表行与详情头给 confidence_state（not_recorded|declared|legacy_unrecorded）、proof、proof_state；fact_meta 的 claim_form 空=未声明；evidence 是已登记证据数；有未确认全部登记的可解析文件声明路径集合（不含缺失/URL/artifact 引用）时另给 declared_evidence（保留的声明原件数，不是未登记数、也不是完整声明集合）与 evidence_incomplete、evidence_note；具体未登记项账本未记录、无法确定，不要相减猜缺失项；evidence=0 且有 declared_evidence 不是「没有证据」。缺失文件/URL/artifact 等无原件引用另给 refs_count/refs（逗号分隔 file:/url:/artifact:，400 字符截断给 refs_truncated）、不计入 evidence，withheld 行不给、未遮罩的 withdrawn 行仍给；列表行与详情头（含多 id 预览）的 withdrawn/confidence_state/proof_state 以读投影为准。带 ids 详情（fact_meta、fact_doc、fact_evidence），无服务端分页；ids 不能是空数组（报错），读列表省略 ids。" +
	"单 id 可按 claim_version 或 record_version 显式读历史（互斥；0/负数/非整数报错）：先给 type=fact_version（historical、selection、所选 claim_version/record_version、current_claim_version/current_record_version、claim_hash），再给所选版本的原值 fact/evidence。当前或当前版本仍走当前遮罩（withheld），历史版本 404/未知不回退当前；历史版本不构成本轮当前前提，核验记录仍仅操作员可读。" +
	"单 id 默认自动装页到预算内，无需猜小窗口；doc_offset/doc_limit 读正文窗口，evidence_offset/evidence_limit 读证据窗口；只给 doc 回正文、只给 evidence 回证据；元数据始终回；按 next_offset 续读；显式证据窗口给 type=evidence 行，默认只给证据 id。" +
	"读取当前版本，跨页核对 claim_version，变化时 offset=0 重读。" +
	"blocked=true 证据未展示（has_more=true、next_offset 空），该条走 HTTP/原件；notice 说还有后续时用 evidence_offset=<offset+1> 续读，不要循环同一 offset。" +
	"多 id 整批原子：任一 id 失败整批失败、错误文本含失败 id；要部分结果逐个传；多 id 只给有界预览，读完单独传该 id；整页截断时拆批/逐个读。" +
	"withheld=true 的行只给身份、撤回状态与原因，不是空事实；未展示内容仍然存在，错误文本不是空结果；仅 Saker 会话可用。" +
	"输出 type=… 行与 trailer（truncated/dropped/has_more/next_cursor）：truncated=true 时 next_cursor 空；列表模式保持过滤换小 limit 重试；ids 模式无服务端分页、忽略 limit/cursor：多 id 预览截断则拆批/逐个读，单 id 截断按 next_offset 用 doc_offset/doc_limit 或 evidence_offset/evidence_limit 续读，不要拆 ids；未截断且 has_more=true 时 next_cursor 原样给 cursor；has_more=false 时忽略 next_cursor。多 id 批量总预算上限 5 分钟，达到上限仍超时须拆批或逐个读。"

const changesLayeredDescription = "读取 Saker 变更页（只读，分页）：先给当前窗口（epoch、seq、pending），再给 watermark 之后的变更。参数可选：since（非负 watermark，省略从头）、limit、cursor（原样传回 next_cursor）。truncated=true 时换小 limit 重试（next_cursor 为空）；未截断且 has_more=true 时传 cursor；has_more=false 时忽略 next_cursor。变更行给 fields、tx、reason，不打印字段值或 title；要看值或标题用 saker_facts 按 id 读。version 是该事件写行后的记录版本（事件版本），不是当前记录的 record_version，也不是断言的 claim_version。字段语义见 saker_help({topic:\"changes\"})。" + layeredOutputGuide

const readinessLayeredDescription = "读取 Saker 当前意图的前提就绪情况（只读，不分页）：每个 premise 的状态、完整性与原因。intent 仅当 SAKER_SELF 非空时可省略（省略用 SAKER_SELF）；SAKER_SELF 为空时必填，缺省会由 CLI 报错。truncated=true 或 dropped>0 时内容不完整，不要据此断言全部前提，改用项目面 HTTP GET $SAKER_BATTLE/intents/<id>/readiness 读全部前提；native 的 integrity=not_checked 不是通过，字节校验用同地址加 ?verify_bytes=1 或读原件。withdrawn/missing 行不是空或不存在，premise_out_of_scope=true 仅跨目标前提，evidence 是已登记证据数。字段与证据口径见 saker_help({topic:\"readiness\"})。" + layeredOutputGuide

const playbooksLayeredDescription = "读取 Saker 战场知识（打法，只读）。不带 id 为列表（带 intent 时按相关词与条件匹配排序参考条目，不是推荐或必做下一步；不召回 archived、retired；dead_end 保留供参考、不是禁用重试；否则读知识表；列表行只是索引）：列表模式 truncated=true 时保持其他参数换小 limit 重试（next_cursor 为空）；未截断且 has_more=true 时传 cursor；has_more=false 时忽略 next_cursor。id 模式按 id 读单条详情，与列表参数（含 limit/cursor）互斥、同时给会报错，不能用列表 limit 续读；id 模式无服务端分页（has_more=false、next_cursor 为空），正文按 next_offset 原样传 doc_offset 续读，首次省略 doc_limit，不要自行估算或逐小段试探。正文与来源是历史经验，不是当前事实或前提；source_changed/content_changed=true 表示原确认不再被当前来源/内容支持，tactic_reference=true 只作打法参考、不是当前目标前提；召回行输出 match_method、structure_state、bindings、bindings_truncated；required_tags 全满足才计固定条件分，普通 tags 只作检索标签、不是前提；pattern 结构 matched 且 required_tags 全满足才计固定结构分（不按规模放大），unknown/missing 不加结构分；confirmed 仅按读时仍成立的确认加权，不按回执数或存储 status；完整字段与规则见 saker_help({topic:\"playbooks\"})。" + layeredOutputGuide

const kbLayeredDescription = "读取 Saker 世界知识（GENERAL TACTICS 通用打法经验，只读）。可选参考：不是本项目的事实、前提或证据，不是必做流程；是否查询、是否适用、是否采纳由你按当前目标与现场证据判断，采用前先在目标上验证。可检索当前已发布条目，不要为读完整库逐页列举。不带 id 为搜索/列表（q 所有词都须命中、tag 精确过滤、limit 缺省 5 最大 20、offset 非负；列表行只是摘要，不含正文/命令）；带 id 读单条完整正文与命令，id 与 q/tag/limit/offset 互斥、同时给会报错。列表首行 type=kb_page 给 total/offset/limit/returned/has_more/next_offset（无 cursor，next_cursor 恒为空）：total 是匹配总数，不是本页条数；truncated=true 时保持 offset 换小 limit 重试；未截断且 has_more=true 时把 next_offset 原样作为 offset 续读；has_more=false 时到底、忽略 next_offset。字段裁剪时带对应 *_truncated=true，裁剪值不是全值，完整来源或适用条件用 id 或 HTTP 取。id 模式给 type=kb/type=kb_command/type=kb_detail；正文 has_more=true 或 notice 表示超出本页预算，无 CLI 续读参数，改用 HTTP GET $API/kb?id=<id> 读全文。本工具只读查询，不写入知识库；完整字段与规则见 saker_help({topic:\"kb\"})。" + layeredOutputGuide

type boardArgs struct{}

type wakeArgs struct {
	Intent string `json:"intent,omitempty" jsonschema:"description=意图 id；始终可选，省略时用当前会话意图（SAKER_SELF）；无 SAKER_SELF 时只跳过 focus/readiness 段"`
}

type focusArgs struct {
	Intent string `json:"intent,omitempty" jsonschema:"description=意图 id；仅当 SAKER_SELF 非空时可省略（省略用 SAKER_SELF）；SAKER_SELF 为空时必填，缺省会由 CLI 报错"`
	Layer  string `json:"layer,omitempty" jsonschema:"description=焦点分层，可选 hot、warm、cold、focus；省略或 focus 表示 hot+warm 焦点索引（不含 cold），cold 用 layer=cold,enum=hot,enum=warm,enum=cold,enum=focus"`
	Limit  int    `json:"limit,omitempty" jsonschema:"description=每页条数（正整数）；省略或 0 用 CLI 默认页大小"`
	Cursor string `json:"cursor,omitempty" jsonschema:"description=上一页的 next_cursor，原样传回以续读下一页；仅 has_more=true 时续读，has_more=false 时忽略"`
}

type factsArgs struct {
	IDs            []string `json:"ids,omitempty" jsonschema:"description=事实 id 的字符串数组；传入时按 id 逐个读取详情，此时忽略 q/kind/intent/limit/cursor；空数组报错，读列表请省略 ids；任一 id 失败整批失败；多 id 批量总预算上限 5 分钟，达到上限时拆批或逐个读取"`
	Q              string   `json:"q,omitempty" jsonschema:"description=关键词过滤"`
	Kind           string   `json:"kind,omitempty" jsonschema:"description=事实类型过滤"`
	Intent         string   `json:"intent,omitempty" jsonschema:"description=来源意图 id"`
	Limit          int      `json:"limit,omitempty" jsonschema:"description=每页条数（正整数，仅列表模式）；省略或 0 用 CLI 默认页大小；ids 模式忽略 limit"`
	Cursor         string   `json:"cursor,omitempty" jsonschema:"description=上一页的 next_cursor，原样传回以续读下一页（仅列表模式）；仅 has_more=true 时续读，has_more=false 时忽略；ids 模式忽略 cursor"`
	DocOffset      *int     `json:"doc_offset,omitempty" jsonschema:"description=单个 id 的正文起始字节偏移（非负整数；仅与恰好一个 ids 元素一起用；带任一 doc 参数只返回正文窗口）"`
	DocLimit       *int     `json:"doc_limit,omitempty" jsonschema:"description=单个 id 本次返回正文字节上限（非负整数；0 表示按页面预算自动；实际可能更小）"`
	EvidenceOffset *int     `json:"evidence_offset,omitempty" jsonschema:"description=单个 id 的证据 id 列表起始下标（非负整数；仅与恰好一个 ids 元素一起用；带任一 evidence 参数只返回证据窗口并输出 type=evidence 行）"`
	EvidenceLimit  *int     `json:"evidence_limit,omitempty" jsonschema:"description=单个 id 本次返回证据 id 个数上限（非负整数；0 表示按页面预算自动；实际可能更小；显式窗口输出 type=evidence 行）"`
	ClaimVersion   *uint64  `json:"claim_version,omitempty" jsonschema:"description=按断言版本读取历史版本（从 1 开始；仅与恰好一个 ids 元素一起用；与 record_version 互斥；省略读当前；0/负数/非整数报错；当前断言版本仍走当前遮罩，未知版本 404 不回退）"`
	RecordVersion  *uint64  `json:"record_version,omitempty" jsonschema:"description=按记录/行版本读取历史版本（从 1 开始；仅与恰好一个 ids 元素一起用；与 claim_version 互斥；省略读当前；0/负数/非整数报错；当前记录版本仍走当前遮罩，未知版本 404 不回退）"`
}

type changesArgs struct {
	Since  *uint64 `json:"since,omitempty" jsonschema:"description=非负整数 watermark（seq）；只看该 watermark 之后的变更，省略表示从头读取"`
	Limit  int     `json:"limit,omitempty" jsonschema:"description=每页条数（正整数）；省略或 0 用 CLI 默认页大小"`
	Cursor string  `json:"cursor,omitempty" jsonschema:"description=上一页的 next_cursor，原样传回以续读下一页；仅 has_more=true 时续读，has_more=false 时忽略"`
}

type readinessArgs struct {
	Intent string `json:"intent,omitempty" jsonschema:"description=意图 id；仅当 SAKER_SELF 非空时可省略（省略用 SAKER_SELF）；SAKER_SELF 为空时必填，缺省会由 CLI 报错"`
}

type playbooksArgs struct {
	ID        string `json:"id,omitempty" jsonschema:"description=单条打法 id；传入时按该条读取详情，与列表参数（含 limit/cursor）互斥、同时给会报错；正文截断用 doc_offset 按 next_offset 续读"`
	Intent    string `json:"intent,omitempty" jsonschema:"description=匹配排序意图 id；非空时按该意图相关词与条件匹配排序参考条目（不是推荐；不使用 tag/status/archived）；省略时读完整知识表"`
	Q         string `json:"q,omitempty" jsonschema:"description=关键词过滤"`
	Tag       string `json:"tag,omitempty" jsonschema:"description=标签过滤（仅知识表模式）"`
	Status    string `json:"status,omitempty" jsonschema:"description=知识表状态过滤；省略为全部,enum=confirmed,enum=candidate,enum=retired"`
	Archived  string `json:"archived,omitempty" jsonschema:"description=知识表归档过滤；省略为 exclude,enum=exclude,enum=include,enum=only"`
	Limit     int    `json:"limit,omitempty" jsonschema:"description=每页条数（正整数，仅列表模式）；省略或 0 用 CLI 默认页大小；id 模式不能传 limit（与 id 互斥）"`
	Cursor    string `json:"cursor,omitempty" jsonschema:"description=上一页的 next_cursor，原样传回以续读下一页（仅列表模式）；仅 has_more=true 时续读，has_more=false 时忽略；id 模式不能传 cursor"`
	DocOffset *int   `json:"doc_offset,omitempty" jsonschema:"description=单个 id 的正文起始字节偏移；续读时原样填上一页 next_offset，不要自行估算；首次省略；元数据、来源与标签仍返回，只改变正文窗口"`
	DocLimit  *int   `json:"doc_limit,omitempty" jsonschema:"description=单个 id 本次返回正文字节上限（非负整数；通常省略，0 表示按页面预算自动；实际可能更小）"`
}

type kbArgs struct {
	ID     string `json:"id,omitempty" jsonschema:"description=单条世界知识 id；传入时按 id 读取完整正文与命令，与 q/tag/limit/offset 互斥、同时给会报错"`
	Q      string `json:"q,omitempty" jsonschema:"description=检索词；按空白/标点拆词，所有词都须命中；省略或空表示不按词过滤（可配合 tag 列举）"`
	Tag    string `json:"tag,omitempty" jsonschema:"description=标签精确过滤（忽略大小写；多个值用逗号分隔表示都要满足）"`
	Limit  int    `json:"limit,omitempty" jsonschema:"description=每页条数（正整数，最大 20）；省略或 0 用 CLI 默认 5；id 模式不能传 limit（与 id 互斥）"`
	Offset int    `json:"offset,omitempty" jsonschema:"description=起始偏移（非负整数）；省略或 0 从第一条开始；id 模式不能传 offset（与 id 互斥）"`
}

// cliTool is one Saker read verb exposed as a model tool. Arguments are decoded
// strictly into the verb's own struct, then mapped to flags; execution happens
// at the shared executor boundary.
type cliTool struct {
	name        string
	description string
	verb        string
	args        any
	flags       func(string) ([]string, error)
	exec        *executor
}

func (t *cliTool) Name() string        { return t.name }
func (t *cliTool) Description() string { return t.description }

func (t *cliTool) Definition() *aop.ToolDefinition {
	return coretool.Def(t.name, t.description, t.args)
}

func (t *cliTool) Execute(ctx context.Context, arguments string) (*aop.ToolResult, error) {
	flags, err := t.flags(arguments)
	if err != nil {
		return invalidArgumentsResult(t.name, err), nil
	}
	return t.exec.execute(ctx, t.name, t.verb, flags), nil
}

func newTools(run commandRunner, timeout time.Duration) []coretool.Tool {
	return newToolsForMode(run, timeout, readHelpModeFull)
}

// readToolDescriptionForMode returns the resident description for one topic in
// the requested help mode. Full returns the complete contract (also served by
// saker_help); layered returns the short resident text that points at
// saker_help(topic) for the complete one. Schemas and CLI mapping do not vary
// with the mode.
func readToolDescriptionForMode(topic string, mode readHelpMode) string {
	if mode == readHelpModeLayered {
		switch topic {
		case boardTopic:
			return boardLayeredDescription
		case wakeTopic:
			return wakeLayeredDescription
		case focusTopic:
			return focusLayeredDescription
		case factsTopic:
			return factsLayeredDescription
		case changesTopic:
			return changesLayeredDescription
		case readinessTopic:
			return readinessLayeredDescription
		case playbooksTopic:
			return playbooksLayeredDescription
		case kbTopic:
			return kbLayeredDescription
		}
	}
	contract, _ := readToolContract(topic)
	return contract
}

// newToolsForMode builds the model-facing read surface for one help mode. Full
// keeps every long description; layered gives every read tool a short resident
// description plus the local saker_help lookup that returns the corresponding
// full text. Fields, schemas and CLI behavior are identical in both modes.
func newToolsForMode(run commandRunner, timeout time.Duration, mode readHelpMode) []coretool.Tool {
	exec := newExecutor(run, timeout)
	layered := mode == readHelpModeLayered
	tools := []coretool.Tool{
		newTool(boardToolName, readToolDescriptionForMode(boardTopic, mode), boardTopic, boardArgs{}, boardFlags, exec),
		newTool(wakeToolName, readToolDescriptionForMode(wakeTopic, mode), wakeTopic, wakeArgs{}, wakeFlags, exec),
		newTool(focusToolName, readToolDescriptionForMode(focusTopic, mode), focusTopic, focusArgs{}, focusFlags, exec),
		newTool(factsToolName, readToolDescriptionForMode(factsTopic, mode), factsTopic, factsArgs{}, factsFlags, exec),
		newTool(changesToolName, readToolDescriptionForMode(changesTopic, mode), changesTopic, changesArgs{}, changesFlags, exec),
		newTool(readinessToolName, readToolDescriptionForMode(readinessTopic, mode), readinessTopic, readinessArgs{}, readinessFlags, exec),
		newTool(playbooksToolName, readToolDescriptionForMode(playbooksTopic, mode), playbooksTopic, playbooksArgs{}, playbooksFlags, exec),
		newTool(kbToolName, readToolDescriptionForMode(kbTopic, mode), kbTopic, kbArgs{}, kbFlags, exec),
	}
	if layered {
		tools = append(tools, newHelpTool())
	}
	return tools
}

func newTool(name, description, verb string, args any, flags func(string) ([]string, error), exec *executor) *cliTool {
	return &cliTool{name: name, description: description, verb: verb, args: args, flags: flags, exec: exec}
}

// decodeArgs decodes the model's JSON arguments strictly: unknown fields are
// rejected because an ignored filter (for example a misspelled "layers") would
// silently return unfiltered ledger data. Empty arguments mean "all defaults",
// which is how a no-argument call can arrive from some transports.
func decodeArgs[T any](arguments string) (T, error) {
	var args T
	if strings.TrimSpace(arguments) == "" {
		return args, nil
	}
	decoder := json.NewDecoder(strings.NewReader(arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return args, argumentError(err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return args, errors.New("参数 JSON 之后有多余内容")
	}
	return args, nil
}

func argumentError(err error) error {
	if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return fmt.Errorf("未知参数 %s", field)
	}
	return fmt.Errorf("参数 JSON 无效：%v", err)
}

// invalidArgumentsResult gives every tool the same argument-error shape: the
// tool name, the cause, and the fact that no data was read. saker_help uses it
// too, so a missing or unknown topic cannot look like an empty contract.
func invalidArgumentsResult(tool string, err error) *aop.ToolResult {
	return coretool.ErrorResult(fmt.Sprintf("%s 参数无效：%v。本次未读取任何数据。\n", tool, err))
}

func boardFlags(arguments string) ([]string, error) {
	if _, err := decodeArgs[boardArgs](arguments); err != nil {
		return nil, err
	}
	return nil, nil
}

func wakeFlags(arguments string) ([]string, error) {
	args, err := decodeArgs[wakeArgs](arguments)
	if err != nil {
		return nil, err
	}
	var flags []string
	if intent := strings.TrimSpace(args.Intent); intent != "" {
		flags = append(flags, "--intent", intent)
	}
	return flags, nil
}

func focusFlags(arguments string) ([]string, error) {
	args, err := decodeArgs[focusArgs](arguments)
	if err != nil {
		return nil, err
	}
	var flags []string
	if intent := strings.TrimSpace(args.Intent); intent != "" {
		flags = append(flags, "--intent", intent)
	}
	if layer := strings.TrimSpace(args.Layer); layer != "" {
		switch layer {
		case "hot", "warm", "cold", "focus":
			flags = append(flags, "--layer", layer)
		default:
			return nil, fmt.Errorf("layer 只能是 hot/warm/cold/focus，收到 %q", args.Layer)
		}
	}
	flags, err = appendLimit(flags, args.Limit)
	if err != nil {
		return nil, err
	}
	if args.Cursor != "" {
		flags = append(flags, "--cursor", args.Cursor)
	}
	return flags, nil
}

// appendFactDetailFlags maps the single-id detail windows. The flags are only
// valid with exactly one id: one record has its own offsets, so applying them
// to several ids would silently give every id the same window. A caller with
// several ids reads them one at a time (or pages the list) instead.
func appendFactDetailFlags(flags []string, args factsArgs) ([]string, error) {
	if args.ClaimVersion != nil && args.RecordVersion != nil {
		return nil, fmt.Errorf("claim_version 与 record_version 互斥，只能给一个")
	}
	if args.DocOffset == nil && args.DocLimit == nil && args.EvidenceOffset == nil && args.EvidenceLimit == nil &&
		args.ClaimVersion == nil && args.RecordVersion == nil {
		return flags, nil
	}
	if len(args.IDs) != 1 {
		return nil, fmt.Errorf("doc_offset/doc_limit/evidence_offset/evidence_limit/claim_version/record_version 只能与恰好一个 ids 元素一起使用；多个 id 请逐个读取")
	}
	appendValue := func(name, flag string, value *int) error {
		if value == nil {
			return nil
		}
		if *value < 0 {
			return fmt.Errorf("%s 必须是非负整数，收到 %d", name, *value)
		}
		flags = append(flags, flag, strconv.Itoa(*value))
		return nil
	}
	if err := appendValue("doc_offset", "--doc-offset", args.DocOffset); err != nil {
		return nil, err
	}
	if err := appendValue("doc_limit", "--doc-limit", args.DocLimit); err != nil {
		return nil, err
	}
	if err := appendValue("evidence_offset", "--evidence-offset", args.EvidenceOffset); err != nil {
		return nil, err
	}
	if err := appendValue("evidence_limit", "--evidence-limit", args.EvidenceLimit); err != nil {
		return nil, err
	}
	appendVersion := func(name, flag string, value *uint64) error {
		if value == nil {
			return nil
		}
		if *value == 0 {
			return fmt.Errorf("%s 必须是从 1 开始的整数，收到 0", name)
		}
		flags = append(flags, flag, strconv.FormatUint(*value, 10))
		return nil
	}
	if err := appendVersion("claim_version", "--claim-version", args.ClaimVersion); err != nil {
		return nil, err
	}
	if err := appendVersion("record_version", "--record-version", args.RecordVersion); err != nil {
		return nil, err
	}
	return flags, nil
}

func factsFlags(arguments string) ([]string, error) {
	args, err := decodeArgs[factsArgs](arguments)
	if err != nil {
		return nil, err
	}
	var flags []string
	if args.IDs != nil {
		if len(args.IDs) == 0 {
			return nil, fmt.Errorf("ids 不能为空数组；要读事实列表请省略 ids")
		}
		ids := make([]string, 0, len(args.IDs))
		for index, id := range args.IDs {
			id = strings.TrimSpace(id)
			if id == "" {
				return nil, fmt.Errorf("ids[%d] 不能为空", index)
			}
			ids = append(ids, id)
		}
		flags = append(flags, "--ids", strings.Join(ids, ","))
	}
	if q := strings.TrimSpace(args.Q); q != "" {
		flags = append(flags, "--q", q)
	}
	if kind := strings.TrimSpace(args.Kind); kind != "" {
		flags = append(flags, "--kind", kind)
	}
	if intent := strings.TrimSpace(args.Intent); intent != "" {
		flags = append(flags, "--intent", intent)
	}
	flags, err = appendLimit(flags, args.Limit)
	if err != nil {
		return nil, err
	}
	if args.Cursor != "" {
		flags = append(flags, "--cursor", args.Cursor)
	}
	flags, err = appendFactDetailFlags(flags, args)
	if err != nil {
		return nil, err
	}
	return flags, nil
}

func changesFlags(arguments string) ([]string, error) {
	args, err := decodeArgs[changesArgs](arguments)
	if err != nil {
		return nil, err
	}
	var flags []string
	if args.Since != nil {
		flags = append(flags, "--since", strconv.FormatUint(*args.Since, 10))
	}
	flags, err = appendLimit(flags, args.Limit)
	if err != nil {
		return nil, err
	}
	if args.Cursor != "" {
		flags = append(flags, "--cursor", args.Cursor)
	}
	return flags, nil
}

func readinessFlags(arguments string) ([]string, error) {
	args, err := decodeArgs[readinessArgs](arguments)
	if err != nil {
		return nil, err
	}
	var flags []string
	if intent := strings.TrimSpace(args.Intent); intent != "" {
		flags = append(flags, "--intent", intent)
	}
	return flags, nil
}

func playbooksFlags(arguments string) ([]string, error) {
	args, err := decodeArgs[playbooksArgs](arguments)
	if err != nil {
		return nil, err
	}
	idValue := strings.TrimSpace(args.ID)
	intentValue := strings.TrimSpace(args.Intent)
	qValue := strings.TrimSpace(args.Q)
	tagValue := strings.TrimSpace(args.Tag)
	statusValue := strings.TrimSpace(args.Status)
	archivedValue := strings.TrimSpace(args.Archived)
	cursorValue := strings.TrimSpace(args.Cursor)
	if idValue != "" {
		var conflicts []string
		for name, value := range map[string]string{
			"intent": intentValue, "q": qValue, "tag": tagValue,
			"status": statusValue, "archived": archivedValue, "cursor": cursorValue,
		} {
			if value != "" {
				conflicts = append(conflicts, name)
			}
		}
		if args.Limit != 0 {
			conflicts = append(conflicts, "limit")
		}
		if len(conflicts) > 0 {
			sort.Strings(conflicts)
			return nil, fmt.Errorf("id 读取详情时不能同时给列表参数（冲突：%s）", strings.Join(conflicts, "、"))
		}
	}
	if intentValue != "" {
		var conflicts []string
		for name, value := range map[string]string{"tag": tagValue, "status": statusValue, "archived": archivedValue} {
			if value != "" {
				conflicts = append(conflicts, name)
			}
		}
		if len(conflicts) > 0 {
			sort.Strings(conflicts)
			return nil, fmt.Errorf("intent 召回模式不使用 tag/status/archived（冲突：%s）", strings.Join(conflicts, "、"))
		}
	}
	switch statusValue {
	case "", "confirmed", "candidate", "retired":
	default:
		return nil, fmt.Errorf("status 只能是 confirmed/candidate/retired，收到 %q", statusValue)
	}
	switch archivedValue {
	case "", "exclude", "include", "only":
	default:
		return nil, fmt.Errorf("archived 只能是 exclude/include/only，收到 %q", archivedValue)
	}
	var flags []string
	if idValue != "" {
		flags = append(flags, "--id", idValue)
	}
	if intentValue != "" {
		flags = append(flags, "--intent", intentValue)
	}
	if qValue != "" {
		flags = append(flags, "--q", qValue)
	}
	if tagValue != "" {
		flags = append(flags, "--tag", tagValue)
	}
	if statusValue != "" {
		flags = append(flags, "--status", statusValue)
	}
	if archivedValue != "" {
		flags = append(flags, "--archived", archivedValue)
	}
	flags, err = appendLimit(flags, args.Limit)
	if err != nil {
		return nil, err
	}
	if cursorValue != "" {
		flags = append(flags, "--cursor", cursorValue)
	}
	if args.DocOffset != nil || args.DocLimit != nil {
		if idValue == "" {
			return nil, fmt.Errorf("doc_offset/doc_limit 只能与 id 一起使用")
		}
	}
	appendValue := func(name, flag string, value *int) error {
		if value == nil {
			return nil
		}
		if *value < 0 {
			return fmt.Errorf("%s 必须是非负整数，收到 %d", name, *value)
		}
		flags = append(flags, flag, strconv.Itoa(*value))
		return nil
	}
	if err := appendValue("doc_offset", "--doc-offset", args.DocOffset); err != nil {
		return nil, err
	}
	if err := appendValue("doc_limit", "--doc-limit", args.DocLimit); err != nil {
		return nil, err
	}
	return flags, nil
}

const kbMaxLimit = 20

func kbFlags(arguments string) ([]string, error) {
	args, err := decodeArgs[kbArgs](arguments)
	if err != nil {
		return nil, err
	}
	idValue := strings.TrimSpace(args.ID)
	qValue := strings.TrimSpace(args.Q)
	tagValue := strings.TrimSpace(args.Tag)
	if idValue != "" {
		var conflicts []string
		for name, value := range map[string]string{"q": qValue, "tag": tagValue} {
			if value != "" {
				conflicts = append(conflicts, name)
			}
		}
		if args.Limit != 0 {
			conflicts = append(conflicts, "limit")
		}
		if args.Offset != 0 {
			conflicts = append(conflicts, "offset")
		}
		if len(conflicts) > 0 {
			sort.Strings(conflicts)
			return nil, fmt.Errorf("id 读取详情时不能同时给列表参数（冲突：%s）", strings.Join(conflicts, "、"))
		}
		return []string{"--id", idValue}, nil
	}
	if args.Limit < 0 {
		return nil, fmt.Errorf("limit 必须是非负整数，收到 %d", args.Limit)
	}
	if args.Limit > kbMaxLimit {
		return nil, fmt.Errorf("limit 不能超过 %d，收到 %d", kbMaxLimit, args.Limit)
	}
	if args.Offset < 0 {
		return nil, fmt.Errorf("offset 必须是非负整数，收到 %d", args.Offset)
	}
	var flags []string
	if qValue != "" {
		flags = append(flags, "--q", qValue)
	}
	if tagValue != "" {
		flags = append(flags, "--tag", tagValue)
	}
	flags, err = appendLimit(flags, args.Limit)
	if err != nil {
		return nil, err
	}
	if args.Offset > 0 {
		flags = append(flags, "--offset", strconv.Itoa(args.Offset))
	}
	return flags, nil
}

// appendLimit maps limit to --limit when positive; 0 means the CLI default page
// size, and negative values are rejected before spawning the CLI.
func appendLimit(flags []string, limit int) ([]string, error) {
	if limit < 0 {
		return nil, fmt.Errorf("limit 必须是非负整数，收到 %d", limit)
	}
	if limit > 0 {
		flags = append(flags, "--limit", strconv.Itoa(limit))
	}
	return flags, nil
}
