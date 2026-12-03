package sessionexec

import (
	"strings"
	"testing"
)

// The tool description is the only place a model learns what the three modes
// buy: the schema fields carry names, defaults and enums, but not the context
// boundary or how the result comes back. The old one-line description said
// "sync/async/fork" without stating the fork boundary, the background
// completion message or the parent-owned lifetime, so a model could not choose
// a mode from it. This pins the model-visible contract; a passing test before
// this patch would have to find none of the boundary words.
func TestSubagentToolDescriptionNamesModesAndBoundaries(t *testing.T) {
	desc := (&Tool{}).Description()
	for _, want := range []string{
		"sync", "async", "fork",
		"last complete tool batch",
		"subagent_completion",
		"children never write the parent's record",
		"sessions end with the parent session",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("tool description missing %q:\n%s", want, desc)
		}
	}
}
