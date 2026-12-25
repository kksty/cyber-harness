package agent

import (
	"strings"
	"unicode/utf8"

	aop "github.com/chainreactors/cyber/aop"
	coretool "github.com/chainreactors/cyber/core/tool"
	"github.com/chainreactors/cyber/core/truncate"
	"google.golang.org/protobuf/proto"
)

// The event keeps the canonical result; only the model-facing projection is
// bounded. The old projection called truncate.Head (complete lines only) and
// appended a generic "Refine your query..." hint: a single-line JSON result
// larger than MaxResultSize produced an empty head, so the model received only
// the hint and lost snapshot_version/total/has_more/next_cursor, while the event
// stayed complete. The projection below keeps both the head and the tail of the
// text and marks the cut as a display cut rather than the tool's pagination or
// completion status. truncate.Head's complete-line contract is unchanged; when
// the first line alone exceeds the head budget, the head falls back to a UTF-8
// byte prefix at this delivery boundary.

const (
	// displaySeparator separates the kept head, the marker and the kept tail.
	displaySeparator = "\n\n"

	// Markers are tiered so small MaxResultSize values never spend the whole
	// budget on prose. Full and short spell out that the cut is display-only,
	// the result is incomplete, tool pagination/completion status is untouched,
	// and the omitted middle is recoverable by re-running a narrower request
	// (smaller page/limit, narrower filter, or a targeted item) ONLY when the
	// tool is read-only or safely replayable. Writes and one-shot side-effect
	// tools must not be re-run automatically, so the conditional is part of the
	// marker itself. The marker also does not point at the internal tool.result
	// event: the model has no tool that reads that event, so it must name an
	// action the model can actually take. Compact and tiny keep the conditional
	// in abbreviated form; mini says no auto-rerun unless read-only; minimal is
	// "[truncated]" for budgets too small for prose.
	displayMarkerFull    = "[truncated: display cut; head+tail kept, middle omitted; incomplete. Not tool pagination/completion status: has_more/next_cursor/total/error unchanged. If read-only/replayable, retry narrower (smaller page/limit/filter/target); else no auto-rerun.]"
	displayMarkerShort   = "[truncated: display cut only; head+tail kept, middle omitted; incomplete. Not tool pagination/completion status. If read-only/replayable, retry narrower (smaller page/limit/filter/target); else do not rerun automatically.]"
	displayMarkerCompact = "[truncated: display cut; incomplete; retry narrower only if read-only/replayable; else no auto-rerun]"
	displayMarkerTiny    = "[truncated: display cut; incomplete; narrower only if read-only/replayable]"
	displayMarkerMini    = "[truncated: incomplete; no auto-rerun unless read-only]"
	displayMarkerMinimal = "[truncated]"
)

// displayMarkerTier is one marker with the minimum content bytes it must leave.
// Tiers are tried from the most explicit to the least; a tier is only selected
// when it leaves minContent bytes for the head and tail after the marker and
// both separator slots.
type displayMarkerTier struct {
	marker     string
	minContent int
}

var displayMarkerTiers = []displayMarkerTier{
	{displayMarkerFull, 96},
	{displayMarkerShort, 64},
	{displayMarkerCompact, 32},
	{displayMarkerTiny, 16},
	{displayMarkerMini, 2},
	{displayMarkerMinimal, 1},
}

// modelToolResultMessage builds the tool message the model sees. Results that
// already fit the byte and line budget are returned with the same result
// pointer and no marker, so normal structured results remain byte-identical and
// parseable. Over-budget results are copied, never mutating the canonical
// *aop.ToolResult, and keep their metadata, term flags and non-text blocks.
func modelToolResultMessage(result *aop.ToolResult, maxBytes int) *aop.Message {
	text := coretool.ResultText(result)
	budget := maxBytes
	if budget <= 0 {
		budget = truncate.DefaultMaxBytes
	}
	if !truncate.Head(text, truncate.Options{MaxBytes: budget}).Truncated {
		return toolResultMessageFor(result)
	}

	preview := displayTruncationPreview(text, budget)
	projected := proto.CloneOf(result)
	output := make([]*aop.Content, 0, len(projected.Output))
	addedText := false
	for _, block := range projected.Output {
		if block.GetText() != nil {
			if !addedText {
				output = append(output, aop.Text(preview))
				addedText = true
			}
			continue
		}
		output = append(output, block)
	}
	projected.Output = output
	return toolResultMessageFor(projected)
}

func toolResultMessageFor(result *aop.ToolResult) *aop.Message {
	return &aop.Message{Role: "tool", Content: []*aop.Content{{Value: &aop.Content_ToolResult{ToolResult: result}}}}
}

// displayTruncationPreview assembles head, marker and tail. For budgets of at
// least len(displayMarkerMinimal) bytes the assembled text never exceeds budget:
// the head and tail budgets together occupy the bytes left after the marker and
// two separator slots, and separators are omitted for empty parts.
func displayTruncationPreview(text string, budget int) string {
	marker, remaining := selectDisplayMarker(budget)
	headBudget, tailBudget := splitDisplayBudget(remaining)
	headLines, tailLines := displayLineBudgets(text)
	head := displayHead(text, headBudget, headLines)
	tail := displayTail(text, tailBudget, tailLines)

	parts := make([]string, 0, 3)
	if head != "" {
		parts = append(parts, head)
	}
	parts = append(parts, marker)
	if tail != "" {
		parts = append(parts, tail)
	}
	return strings.Join(parts, displaySeparator)
}

// selectDisplayMarker picks the most explicit marker that still leaves its tier
// room for content. Budgets below the smallest marker with content get the
// minimal marker alone (or the marker after the last fitting tier); a positive
// budget under 11 bytes cannot hold any explicit marker, so the minimal marker
// is returned rather than an empty string.
func selectDisplayMarker(budget int) (marker string, remaining int) {
	separators := 2 * len(displaySeparator)
	for _, tier := range displayMarkerTiers {
		left := budget - len(tier.marker) - separators
		if left >= tier.minContent {
			return tier.marker, left
		}
	}
	return displayMarkerMinimal, 0
}

// splitDisplayBudget gives the tail the larger share: trailing status fields,
// pagination cursors and failure causes are the data most likely to sit at the
// end, while a quarter of the content budget still keeps the structured opening
// (e.g. snapshot_version/query or the start of an error). A single remaining
// byte goes to the tail so the preview is never empty when content fits.
func splitDisplayBudget(remaining int) (head, tail int) {
	if remaining <= 0 {
		return 0, 0
	}
	if remaining == 1 {
		return 0, 1
	}
	head = remaining / 4
	if head == 0 {
		head = 1
	}
	return head, remaining - head
}

// displayLineBudgets keeps at most truncate.DefaultMaxLines lines in total. When
// the text has more lines than that, the head and tail line budgets sum to
// DefaultMaxLines and therefore cannot overlap on a line. With fewer lines than
// the limit only the byte budgets cut the text, and those byte ranges are
// disjoint because the whole text is larger than the display budget.
func displayLineBudgets(text string) (headLines, tailLines int) {
	if displayLineCount(text) <= truncate.DefaultMaxLines {
		return truncate.DefaultMaxLines, truncate.DefaultMaxLines
	}
	headLines = truncate.DefaultMaxLines / 4
	return headLines, truncate.DefaultMaxLines - headLines
}

// displayHead uses truncate.Head for complete lines. If the first line alone is
// wider than the head budget, truncate.Head returns empty content with
// FirstLineExceedsLimit; this boundary then keeps a UTF-8 byte prefix instead of
// dropping the structured opening entirely. The same byte fallback applies when
// a later line does not fit the remaining head bytes: a single huge line (for
// example a long error reason) would otherwise be skipped entirely while the
// head window leaves part of its byte budget unused.
func displayHead(text string, maxBytes, maxLines int) string {
	if maxBytes <= 0 {
		return ""
	}
	head := truncate.Head(text, truncate.Options{MaxLines: maxLines, MaxBytes: maxBytes})
	if head.FirstLineExceedsLimit || head.Content == "" {
		return utf8Prefix(text, maxBytes)
	}
	if !head.Truncated || head.TruncatedBy != truncate.ByBytes || len(head.Content) >= maxBytes || head.OutputLines >= maxLines {
		return head.Content
	}
	lines := displaySplitLines(text)
	if head.OutputLines >= len(lines) {
		return head.Content
	}
	remaining := maxBytes - len(head.Content) - 1 // newline before the partial line
	if remaining <= 0 {
		return head.Content
	}
	prefix := utf8Prefix(lines[head.OutputLines], remaining)
	if prefix == "" {
		return head.Content
	}
	return head.Content + "\n" + prefix
}

func displayTail(text string, maxBytes, maxLines int) string {
	if maxBytes <= 0 {
		return ""
	}
	return truncate.Tail(text, truncate.Options{MaxLines: maxLines, MaxBytes: maxBytes}).Content
}

// displayLineCount matches truncate's line counting: a trailing newline does not
// create an extra line.
func displayLineCount(text string) int {
	if text == "" {
		return 0
	}
	lines := strings.Count(text, "\n") + 1
	if strings.HasSuffix(text, "\n") {
		lines--
	}
	return lines
}

// utf8Prefix returns at most maxBytes of s without splitting a UTF-8 rune.
func utf8Prefix(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// displaySplitLines mirrors truncate.splitLines so OutputLines indexes the same
// line list (a trailing newline does not create an extra line).
func displaySplitLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" && strings.HasSuffix(text, "\n") {
		lines = lines[:len(lines)-1]
	}
	return lines
}
