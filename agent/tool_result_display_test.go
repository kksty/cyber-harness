package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/chainreactors/cyber/agent/provider"
	aop "github.com/chainreactors/cyber/aop"
	coretool "github.com/chainreactors/cyber/core/tool"
	"github.com/chainreactors/cyber/core/truncate"
)

// The tests in this file cover the model-facing tool result display contract:
//
//  1. a result within the byte and line budget is delivered unchanged and stays
//     parseable JSON;
//  2. an over-budget result keeps both its head and its tail inside the display
//     budget, and the cut is an explicit display cut rather than a claim about
//     the tool's pagination or completion state;
//  3. error causes stay visible whether they open or close the output;
//  4. tiny budgets never produce an empty model message or invent zero/false
//     values for information that was truncated away;
//  5. the tool.result event keeps the complete original while the model request
//     receives only the bounded projection, and the original result object is
//     not mutated.

// e1SnapshotVersion, e1QueryScope, e1Item and e1Envelope mirror the synthetic
// document_contract_check page payload from
// .tmp/wt-harness/tools/doccontract/contract_test.go TestE_HarnessDisplayTruncation.
// Field order is deliberate: snapshot_version and query open the payload while
// total/has_more/next_cursor trail it, so a head-only projection drops every
// paging field. The compact single-line JSON is exactly 5007 bytes.
type e1SnapshotVersion struct {
	Epoch string `json:"epoch"`
	Seq   int    `json:"seq"`
}

type e1QueryScope struct {
	DocumentIDs        []string `json:"document_ids,omitempty"`
	Query              string   `json:"query,omitempty"`
	ReferencedRevision *int     `json:"referenced_revision"`
	RequestedLimit     int      `json:"requested_limit"`
	EffectiveLimit     int      `json:"effective_limit"`
}

type e1Item struct {
	DocumentID         string `json:"document_id"`
	ReferencedRevision *int   `json:"referenced_revision"`
	CurrentRevision    int    `json:"current_revision"`
	SourceRef          string `json:"source_ref"`
}

type e1Envelope struct {
	SnapshotVersion e1SnapshotVersion `json:"snapshot_version"`
	Query           e1QueryScope      `json:"query"`
	Items           []e1Item          `json:"items"`
	Total           int               `json:"total"`
	Shown           int               `json:"shown"`
	HasMore         bool              `json:"has_more"`
	NextCursor      string            `json:"next_cursor,omitempty"`
	Incomplete      bool              `json:"incomplete,omitempty"`
	Notice          string            `json:"notice,omitempty"`
}

type e1CursorPayload struct {
	Epoch              string   `json:"epoch"`
	Seq                int      `json:"seq"`
	Identity           string   `json:"identity"`
	DocumentIDs        []string `json:"document_ids,omitempty"`
	Query              string   `json:"query,omitempty"`
	ReferencedRevision *int     `json:"referenced_revision,omitempty"`
	Offset             int      `json:"offset"`
}

func e1ResultJSON(t *testing.T) string {
	t.Helper()
	ref := 1
	cursorPayload, err := json.Marshal(e1CursorPayload{
		Epoch: "sample", Seq: 0, Identity: "A", Query: "runbook-long-",
		ReferencedRevision: &ref, Offset: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	longTail := strings.Repeat("x", 48)
	items := make([]e1Item, 0, 20)
	for i := 1; i <= 20; i++ {
		id := fmt.Sprintf("runbook-long-%03d-%s", i, longTail)
		rev := 1
		items = append(items, e1Item{
			DocumentID: id, ReferencedRevision: &rev, CurrentRevision: 1,
			SourceRef: fmt.Sprintf("sample/doc/%s/revisions/%d", id, 1),
		})
	}
	raw, err := json.Marshal(e1Envelope{
		SnapshotVersion: e1SnapshotVersion{Epoch: "sample", Seq: 0},
		Query: e1QueryScope{
			Query: "runbook-long-", ReferencedRevision: &ref,
			RequestedLimit: 20, EffectiveLimit: 20,
		},
		Items: items, Total: 25, Shown: 20, HasMore: true,
		NextCursor: base64.RawURLEncoding.EncodeToString(cursorPayload),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func hasDisplayMarker(text string) bool {
	return strings.Contains(text, "[truncated") || strings.Contains(text, "display cut")
}

// splitDisplayAroundMarker strips the kept head and tail from a projected text.
func splitDisplayAroundMarker(model string) (head, marker, tail string, ok bool) {
	for _, candidate := range []string{
		displayMarkerFull, displayMarkerShort, displayMarkerCompact,
		displayMarkerTiny, displayMarkerMini, displayMarkerMinimal,
	} {
		before, after, found := strings.Cut(model, candidate)
		if !found {
			continue
		}
		return strings.TrimSuffix(before, displaySeparator),
			candidate,
			strings.TrimPrefix(after, displaySeparator), true
	}
	return "", "", "", false
}

func TestModelToolResultNormalResultUnchanged(t *testing.T) {
	raw := `{"snapshot_version":{"epoch":"sample","seq":0},"total":25,"has_more":true,"next_cursor":"c-1","query":{"query":"runbook-long-"}}`
	original := coretool.TextResult(raw)
	message := modelToolResultMessage(original, 512)
	projected := provider.MessageToolResult(message)
	if projected != original {
		t.Fatal("result within the display budget was copied; normal delivery must stay unchanged")
	}
	if got := coretool.ResultText(projected); got != raw || !json.Valid([]byte(got)) {
		t.Fatalf("normal result text changed or is not valid JSON: %q", got)
	}
	if message.Role != "tool" || len(message.Content) != 1 || message.Content[0].GetToolResult() != original {
		t.Fatalf("normal message shape changed: %+v", message)
	}

	// A real empty page is data, not unknown: it must also pass through untouched.
	emptyRaw := `{"snapshot_version":{"epoch":"sample","seq":0},"items":[],"total":0,"has_more":false}`
	emptyResult := coretool.TextResult(emptyRaw)
	if got := coretool.ResultText(provider.MessageToolResult(modelToolResultMessage(emptyResult, 512))); got != emptyRaw || !json.Valid([]byte(got)) {
		t.Fatalf("empty page was rewritten: %q", got)
	}

	// Exactly at the byte budget and at the 2000-line limit: still untouched.
	atBudget := strings.Repeat("x", 512)
	atBudgetResult := coretool.TextResult(atBudget)
	if got := provider.MessageToolResult(modelToolResultMessage(atBudgetResult, 512)); got != atBudgetResult || coretool.ResultText(got) != atBudget {
		t.Fatal("result exactly at the byte budget was altered")
	}
	lines := make([]string, truncate.DefaultMaxLines)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%04d", i)
	}
	atLines := strings.Join(lines, "\n")
	atLinesResult := coretool.TextResult(atLines)
	if got := provider.MessageToolResult(modelToolResultMessage(atLinesResult, DefaultMaxResultSize)); got != atLinesResult || coretool.ResultText(got) != atLines {
		t.Fatal("result at the line limit was altered")
	}

	// maxBytes <= 0 falls back to the default 50 KB display budget.
	overDefault := coretool.TextResult(strings.Repeat("x", DefaultMaxResultSize+100))
	model := coretool.ResultText(provider.MessageToolResult(modelToolResultMessage(overDefault, 0)))
	if len(model) > DefaultMaxResultSize || !hasDisplayMarker(model) {
		t.Fatalf("default budget not applied: len=%d marker=%v", len(model), hasDisplayMarker(model))
	}
}

func TestModelToolResultKeepsHeadAndTailForSingleLineJSON(t *testing.T) {
	raw := e1ResultJSON(t)
	if len(raw) != 5007 || strings.Contains(raw, "\n") {
		t.Fatalf("E1 fixture precondition: len=%d newline=%v", len(raw), strings.Contains(raw, "\n"))
	}
	original := coretool.TextResult(raw)
	model := coretool.ResultText(provider.MessageToolResult(modelToolResultMessage(original, 512)))
	t.Logf("single-line JSON: raw=%d bytes model=%d bytes marker=%d bytes", len(raw), len(model), len(displayMarkerFull))
	if len(model) > 512 {
		t.Fatalf("model text %d bytes exceeds MaxResultSize=512", len(model))
	}
	for _, need := range []string{`"snapshot_version"`, `"total":25`, `"has_more"`, `"next_cursor"`, `"query"`} {
		if !strings.Contains(model, need) {
			t.Errorf("model text lost contract field %s: %q", need, model)
		}
	}
	if !strings.Contains(model, displayMarkerFull) {
		t.Errorf("model text lacks the full display truncation marker: %q", model)
	}
	lower := strings.ToLower(model)
	for _, want := range []string{
		"display cut", "incomplete",
		"not tool pagination/completion status",
		"if read-only/replayable, retry narrower",
		"smaller page/limit/filter/target", "else no auto-rerun",
	} {
		if !strings.Contains(lower, want) {
			t.Errorf("marker does not state %q: %q", want, model)
		}
	}
	for _, forbidden := range []string{"tool.result", "event"} {
		if strings.Contains(lower, forbidden) {
			t.Errorf("marker leaks the internal %q reference without a model-readable path: %q", forbidden, model)
		}
	}
	if json.Valid([]byte(model)) {
		t.Error("truncated model text must not parse as complete JSON")
	}
	if strings.Contains(model, "Refine your query") {
		t.Error("old misleading guidance marker was kept")
	}
	for _, fabricated := range []string{`"total":0`, `"has_more":false`, `"items":[]`, `"next_cursor":""`} {
		if strings.Contains(model, fabricated) {
			t.Errorf("truncation fabricated %s: %q", fabricated, model)
		}
	}
	if coretool.ResultText(original) != raw {
		t.Fatal("canonical result mutated")
	}
	head, _, tail, ok := splitDisplayAroundMarker(model)
	if !ok || head == "" || tail == "" {
		t.Fatalf("expected non-empty head and tail around a display marker: %q", model)
	}
	if !strings.HasPrefix(model, raw[:20]) || !strings.HasSuffix(model, raw[len(raw)-20:]) {
		t.Fatalf("projection does not keep the raw head and tail: %q", model)
	}
	t.Logf("single-line JSON projection: head=%d bytes tail=%d bytes", len(head), len(tail))
}

// The display marker sits in the model's context, so it must name an action
// the model can actually take, and it must be safe for every tool that can
// produce a result. Re-running narrower is only safe when the tool is
// read-only or safely replayable; for a write or one-shot side-effect tool the
// model must not rerun automatically. The complete original exists only in the
// internal tool.result event and no model-facing tool reads it; pointing at
// that event is a dead end. Every tier that has room for advice must carry the
// read-only/replayable condition without promising a nonexistent tool or
// event reader.
func TestDisplayTruncationMarkersGiveConditionalRecoveryWithoutInternalEvent(t *testing.T) {
	all := []string{
		displayMarkerFull, displayMarkerShort, displayMarkerCompact,
		displayMarkerTiny, displayMarkerMini, displayMarkerMinimal,
	}
	for _, marker := range all {
		lower := strings.ToLower(marker)
		for _, forbidden := range []string{"tool.result", "event", "see event"} {
			if strings.Contains(lower, forbidden) {
				t.Errorf("display marker %q leaks internal reference %q", marker, forbidden)
			}
		}
	}
	for _, marker := range []string{displayMarkerFull, displayMarkerShort, displayMarkerCompact, displayMarkerTiny, displayMarkerMini} {
		if !strings.Contains(strings.ToLower(marker), "read-only") {
			t.Errorf("display marker %q does not qualify recovery by read-only/replayable", marker)
		}
		if strings.Contains(marker, "Re-run narrower") {
			t.Errorf("display marker %q still gives unconditional rerun advice", marker)
		}
	}
	for _, marker := range []string{displayMarkerFull, displayMarkerShort} {
		for _, want := range []string{"If read-only/replayable", "smaller page/limit/filter/target", "middle omitted"} {
			if !strings.Contains(marker, want) {
				t.Errorf("display marker %q does not tell the model how to recover (%q)", marker, want)
			}
		}
	}
	for _, marker := range []string{displayMarkerFull, displayMarkerShort, displayMarkerCompact} {
		if !strings.Contains(marker, "no auto-rerun") && !strings.Contains(marker, "do not rerun automatically") {
			t.Errorf("display marker %q does not say writes must not rerun automatically", marker)
		}
	}
	for _, marker := range []string{displayMarkerCompact, displayMarkerTiny} {
		if !strings.Contains(marker, "only if read-only/replayable") {
			t.Errorf("display marker %q lacks the conditional-only recovery wording", marker)
		}
	}
	if !strings.Contains(displayMarkerMini, "no auto-rerun unless read-only") {
		t.Errorf("mini display marker %q lost the no-auto-rerun safety", displayMarkerMini)
	}

	// Keep the tier thresholds compatible with the explicit markers: normal
	// budgets still get the explanatory text, tiny budgets get a short marker.
	for _, tc := range []struct {
		budget int
		want   string
	}{
		{512, displayMarkerFull},
		{312, displayMarkerShort},
		{256, displayMarkerCompact},
		{128, displayMarkerTiny},
		{96, displayMarkerTiny},
		{64, displayMarkerMini},
		{32, displayMarkerMinimal},
	} {
		if got, _ := selectDisplayMarker(tc.budget); got != tc.want {
			t.Errorf("selectDisplayMarker(%d) = %q, want %q", tc.budget, got, tc.want)
		}
	}
}

func TestModelToolResultKeepsHeadAndTailForMultilineText(t *testing.T) {
	lines := make([]string, 0, 80)
	for i := 0; i < 80; i++ {
		lines = append(lines, fmt.Sprintf("row-%03d-%s", i, strings.Repeat("x", 30)))
	}
	raw := strings.Join(lines, "\n")
	original := coretool.TextResult(raw)
	model := coretool.ResultText(provider.MessageToolResult(modelToolResultMessage(original, 512)))
	t.Logf("multiline: raw=%d bytes model=%d bytes", len(raw), len(model))
	if len(model) > 512 || !hasDisplayMarker(model) {
		t.Fatalf("multiline projection not bounded/marked: len=%d model=%q", len(model), model)
	}
	if !strings.Contains(model, "row-000-") || !strings.Contains(model, "row-079-") {
		t.Errorf("head or tail row missing: %q", model)
	}
	if strings.Contains(model, "row-040-") {
		t.Errorf("middle row kept; head and tail are not bounded: %q", model)
	}
	head, _, tail, ok := splitDisplayAroundMarker(model)
	if !ok || head == "" || tail == "" {
		t.Fatalf("missing head/tail around marker: %q", model)
	}
	if !strings.HasPrefix(head, "row-000-") || !strings.HasSuffix(tail, lines[len(lines)-1]) {
		t.Fatalf("head/tail boundaries wrong: head=%q tail=%q", head, tail)
	}
	if coretool.ResultText(original) != raw {
		t.Fatal("canonical result mutated")
	}

	// A first line wider than the head budget keeps a UTF-8 byte prefix instead
	// of truncate.Head's empty FirstLineExceedsLimit result.
	wideFirst := strings.Repeat("A", 1000) + "\nsecond line\nthird line"
	wideModel := coretool.ResultText(provider.MessageToolResult(modelToolResultMessage(coretool.TextResult(wideFirst), 512)))
	if len(wideModel) > 512 || !hasDisplayMarker(wideModel) {
		t.Fatalf("wide-first-line projection not bounded/marked: len=%d", len(wideModel))
	}
	wideHead, _, wideTail, ok := splitDisplayAroundMarker(wideModel)
	if !ok || wideHead == "" || strings.Trim(wideHead, "A") != "" {
		t.Fatalf("wide first line was not kept as a byte prefix in the head: %q", wideModel)
	}
	if !strings.HasSuffix(wideTail, "third line") {
		t.Fatalf("tail line missing: %q", wideModel)
	}
}

func TestModelToolResultDisplayTruncationStaysOnUTF8Boundaries(t *testing.T) {
	raw := strings.Repeat("中", 200) // 600 bytes, one line
	model := coretool.ResultText(provider.MessageToolResult(modelToolResultMessage(coretool.TextResult(raw), 128)))
	t.Logf("utf8: raw=%d bytes model=%d bytes", len(raw), len(model))
	if len(model) > 128 || !hasDisplayMarker(model) {
		t.Fatalf("UTF-8 projection not bounded/marked: len=%d model=%q", len(model), model)
	}
	if !utf8.ValidString(model) {
		t.Fatalf("projection split a UTF-8 rune: %q", model)
	}
	head, _, tail, ok := splitDisplayAroundMarker(model)
	if !ok || head == "" || tail == "" || !utf8.ValidString(head) || !utf8.ValidString(tail) {
		t.Fatalf("head/tail missing or invalid UTF-8: head=%q tail=%q", head, tail)
	}
}

func TestModelToolResultLineLimitKeepsNonOverlappingHeadAndTail(t *testing.T) {
	const totalLines = truncate.DefaultMaxLines + 1
	lines := make([]string, totalLines)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%04d", i)
	}
	raw := strings.Join(lines, "\n")
	if len(raw) > DefaultMaxResultSize {
		t.Fatalf("fixture precondition: %d bytes exceeds default budget %d", len(raw), DefaultMaxResultSize)
	}
	original := coretool.TextResult(raw)
	model := coretool.ResultText(provider.MessageToolResult(modelToolResultMessage(original, DefaultMaxResultSize)))
	t.Logf("line limit: raw=%d lines/%d bytes model=%d bytes", totalLines, len(raw), len(model))
	if len(model) > DefaultMaxResultSize || !strings.Contains(model, displayMarkerFull) {
		t.Fatalf("line-limit projection not bounded/marked: len=%d model=%q", len(model), model)
	}
	head, _, tail, ok := splitDisplayAroundMarker(model)
	if !ok || head == "" || tail == "" {
		t.Fatalf("missing head/tail around marker: head=%q tail=%q", head, tail)
	}
	headLines := strings.Split(head, "\n")
	tailLines := strings.Split(tail, "\n")
	if got := len(headLines) + len(tailLines); got > truncate.DefaultMaxLines {
		t.Fatalf("head+tail kept %d lines, exceeding the %d-line budget", got, truncate.DefaultMaxLines)
	}
	if headLines[0] != "line-0000" || tailLines[len(tailLines)-1] != fmt.Sprintf("line-%04d", totalLines-1) {
		t.Fatalf("first/last line lost: head first=%q tail last=%q", headLines[0], tailLines[len(tailLines)-1])
	}
	headLast, err := strconv.Atoi(strings.TrimPrefix(headLines[len(headLines)-1], "line-"))
	if err != nil {
		t.Fatal(err)
	}
	tailFirst, err := strconv.Atoi(strings.TrimPrefix(tailLines[0], "line-"))
	if err != nil {
		t.Fatal(err)
	}
	if headLast >= tailFirst {
		t.Fatalf("head last line %d overlaps tail first line %d", headLast, tailFirst)
	}
	omitted := fmt.Sprintf("line-%04d", headLast+1)
	if strings.Contains(model, omitted) {
		t.Fatalf("omitted middle line %s was kept; head and tail overlap or leak", omitted)
	}
	if coretool.ResultText(original) != raw {
		t.Fatal("canonical result mutated")
	}

	// Exactly 2000 lines stays untouched (line truncation only starts above the limit).
	raw2000 := strings.Join(lines[:truncate.DefaultMaxLines], "\n")
	if got := coretool.ResultText(provider.MessageToolResult(modelToolResultMessage(coretool.TextResult(raw2000), DefaultMaxResultSize))); got != raw2000 {
		t.Fatal("result at exactly 2000 lines was altered")
	}
}

func TestModelToolResultErrorCauseVisibleAtHeadAndTail(t *testing.T) {
	filler := strings.Repeat("filler output line\n", 120)
	cause := "permission denied: read correct.txt before retrying"
	for _, tc := range []struct {
		name, text, want string
		budget           int
	}{
		{"head-256", cause + "\n" + filler, "permission denied", 256},
		{"head-512", cause + "\n" + filler, cause, 512},
		{"tail-256", filler + "missing.txt: " + cause, cause, 256},
		{"tail-512", filler + "missing.txt: " + cause, cause, 512},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := &aop.ToolResult{
				CallId: "failed", Name: "read", IsError: true, Terminate: true, DurationMs: 7,
				Output: []*aop.Content{aop.Text(tc.text), aop.Image("image/png", []byte("image"))},
			}
			projected := provider.MessageToolResult(modelToolResultMessage(original, tc.budget))
			model := coretool.ResultText(projected)
			t.Logf("%s: raw=%d model=%d", tc.name, len(tc.text), len(model))
			if !strings.Contains(model, tc.want) {
				t.Fatalf("error cause %q not visible: %q", tc.want, model)
			}
			if len(model) > tc.budget || !hasDisplayMarker(model) {
				t.Fatalf("error projection not bounded/marked: len=%d budget=%d model=%q", len(model), tc.budget, model)
			}
			if !projected.IsError || projected.CallId != "failed" || projected.Name != "read" ||
				projected.DurationMs != 7 || !projected.Terminate {
				t.Fatalf("result metadata lost: %+v", projected)
			}
			if projected == original {
				t.Fatal("truncated error projection must be a copy")
			}
			if !coretool.ResultHasImages(projected) || len(projected.Output) != 2 || projected.Output[1].GetMedia() == nil {
				t.Fatalf("media block lost or reordered: %+v", projected.Output)
			}
			if coretool.ResultText(original) != tc.text {
				t.Fatal("canonical error result mutated")
			}
		})
	}
}

// A single huge line in the middle (a long error reason, a minified JSON body)
// must still be represented at both boundaries. Complete-line-only windows used
// to skip that line entirely in the head and tail, leaving only the short
// surrounding lines while the byte budget went unused.
func TestModelToolResultHugeMiddleLineKeepsPrefixAndSuffix(t *testing.T) {
	reason := "上游暂不可用，请稍后重试。" + strings.Repeat("原因填充", 5000) + "末尾原因：本次未返回任何条目。"
	text := "check_document_references 读取失败\n" +
		"失败环节(stage): service.call\n" +
		"错误码(code): http_503\n" +
		"原因(reason): " + reason + "\n" +
		"未知: snapshot_version, requested, items, total, has_more"
	original := &aop.ToolResult{
		CallId: "c", Name: "check_document_references", IsError: true, Terminate: true,
		Output: []*aop.Content{aop.Text(text)},
	}
	const budget = 2048
	projected := provider.MessageToolResult(modelToolResultMessage(original, budget))
	model := coretool.ResultText(projected)
	if len(model) > budget {
		t.Fatalf("model text %d bytes exceeds budget %d", len(model), budget)
	}
	if !hasDisplayMarker(model) {
		t.Fatalf("no display marker: %q", model)
	}
	for _, want := range []string{
		"错误码(code): http_503",  // head keeps the short lines
		"原因(reason): 上游暂不可用",   // head keeps the prefix of the huge line
		"末尾原因：本次未返回任何条目。",      // tail keeps the suffix of the huge line
		"未知: snapshot_version", // tail keeps the trailing short line
	} {
		if !strings.Contains(model, want) {
			t.Fatalf("missing %q in projection (%d bytes):\n%s", want, len(model), model)
		}
	}
	if coretool.ResultText(original) != text {
		t.Fatal("canonical error result mutated")
	}
}

func TestModelToolResultTinyBudgetKeepsContentAndMetadata(t *testing.T) {
	raw := e1ResultJSON(t)
	for _, budget := range []int{32, 64} {
		for _, isError := range []bool{false, true} {
			t.Run(fmt.Sprintf("budget-%d-error-%v", budget, isError), func(t *testing.T) {
				original := coretool.TextResult(raw)
				if isError {
					original = &aop.ToolResult{
						CallId: "c", Name: "n", DurationMs: 3, IsError: true, Terminate: true,
						Output: []*aop.Content{aop.Text("error: cursor mismatch; " + raw), aop.Image("image/png", []byte("i"))},
					}
				}
				originalText := coretool.ResultText(original)
				projected := provider.MessageToolResult(modelToolResultMessage(original, budget))
				model := coretool.ResultText(projected)
				t.Logf("budget=%d error=%v: raw=%d model=%d marker=%s", budget, isError, len(originalText), len(model), model)
				if model == "" {
					t.Fatal("tiny budget produced empty model text")
				}
				if len(model) > budget {
					t.Fatalf("tiny-budget model text %d bytes exceeds budget %d", len(model), budget)
				}
				if !hasDisplayMarker(model) {
					t.Fatalf("tiny budget lacks an explicit truncation marker: %q", model)
				}
				head, _, tail, ok := splitDisplayAroundMarker(model)
				if !ok || head == "" || tail == "" {
					t.Fatalf("tiny budget dropped head or tail content: %q", model)
				}
				if json.Valid([]byte(model)) {
					t.Fatalf("tiny-budget model text parsed as complete JSON: %q", model)
				}
				for _, fabricated := range []string{`"total":0`, `"has_more":false`, `"items":[]`, `"next_cursor":""`} {
					if strings.Contains(model, fabricated) {
						t.Fatalf("tiny budget fabricated %s: %q", fabricated, model)
					}
				}
				if isError {
					if !projected.IsError || !projected.Terminate || projected.CallId != "c" || projected.Name != "n" ||
						projected.DurationMs != 3 || !coretool.ResultHasImages(projected) {
						t.Fatalf("tiny-budget error lost metadata/media: %+v", projected)
					}
				}
				if coretool.ResultText(original) != originalText {
					t.Fatal("canonical result mutated")
				}
			})
		}
	}
}

func TestModelToolResultDisplayBudgetIsStrict(t *testing.T) {
	raw := e1ResultJSON(t)
	for _, budget := range []int{512, 312, 256, 235, 128, 117, 96, 95, 64, 60, 32, 16, 11} {
		t.Run(strconv.Itoa(budget), func(t *testing.T) {
			original := coretool.TextResult(raw)
			model := coretool.ResultText(provider.MessageToolResult(modelToolResultMessage(original, budget)))
			t.Logf("budget=%d model=%d bytes", budget, len(model))
			if model == "" {
				t.Fatal("truncated model text is empty")
			}
			if budget >= len(displayMarkerMinimal) && len(model) > budget {
				t.Fatalf("model text %d bytes exceeds display budget %d", len(model), budget)
			}
			if !hasDisplayMarker(model) {
				t.Fatalf("no explicit display truncation marker: %q", model)
			}
			if json.Valid([]byte(model)) {
				t.Fatalf("truncated text parsed as complete JSON: %q", model)
			}
			if coretool.ResultText(original) != raw {
				t.Fatal("canonical result mutated")
			}
			for _, fabricated := range []string{`"total":0`, `"has_more":false`, `"items":[]`, `"next_cursor":""`} {
				if strings.Contains(model, fabricated) {
					t.Fatalf("truncation fabricated %s: %q", fabricated, model)
				}
			}
		})
	}
}

// TestRunEmitsCompleteToolResultEventAndProjectsModelText runs the real loop:
// the tool.result event must carry the complete 5007-byte result, while the
// model request receives only the bounded projection and the original result
// object is not mutated by the projection.
func TestRunEmitsCompleteToolResultEventAndProjectsModelText(t *testing.T) {
	raw := e1ResultJSON(t)
	var eventResult *aop.ToolResult
	var modelText string
	turn := 0
	llm := &callbackProvider{fn: func(_ context.Context, req *provider.ChatCompletionRequest) (*provider.ChatCompletionResponse, error) {
		turn++
		if turn == 1 {
			return chatResponse(ChatMessage{
				Role: "assistant",
				ToolCalls: []ToolCall{{
					ID: "call-1", Type: "function",
					Function: FunctionCall{Name: "echo", Arguments: `{"value":"x"}`},
				}},
			}), nil
		}
		last := req.Messages[len(req.Messages)-1]
		if result := provider.MessageToolResult(last); result != nil {
			modelText = coretool.ResultText(result)
		}
		return chatResponse(NewTextMessage("assistant", "done")), nil
	}}
	result, err := NewAgent(Config{
		Loop: StandardLoop{}, Provider: llm, Model: "test", MaxResultSize: 512,
		Tools: newTestTools(t, &recordingTool{name: "echo", output: raw}),
		Bus: testBus(func(event *aop.Event) {
			if tr := event.GetToolResult(); tr != nil {
				eventResult = tr
			}
		}),
	}).Run(context.Background(), TextInput("use echo"))
	if err != nil || result == nil {
		t.Fatalf("Run() result=%+v err=%v", result, err)
	}
	if eventResult == nil {
		t.Fatal("tool.result event was not emitted")
	}
	eventText := coretool.ResultText(eventResult)
	t.Logf("loop: raw=%d event=%d model=%d", len(raw), len(eventText), len(modelText))
	if eventText != raw || len(eventText) != 5007 {
		t.Fatalf("event lost the complete result: event=%d raw=%d", len(eventText), len(raw))
	}
	if coretool.ResultText(eventResult) != raw {
		t.Fatal("model projection mutated the result object referenced by the event")
	}
	if modelText == "" || len(modelText) > 512 {
		t.Fatalf("model request text not bounded by MaxResultSize=512: len=%d", len(modelText))
	}
	if !hasDisplayMarker(modelText) || !strings.Contains(modelText, `"next_cursor"`) {
		t.Fatalf("model request did not receive a marked, field-preserving projection: %q", modelText)
	}
	if modelText == raw {
		t.Fatal("model request received the unbounded raw result")
	}
}
