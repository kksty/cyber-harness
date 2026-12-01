package skills

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/chainreactors/cyber/agent/skills"
)

// TestCyberSkillDocumentMatchesGolden pins the default cyber skill document to
// the pre-split snapshot. Regenerate the snapshot only when the skill content
// changes intentionally.
func TestCyberSkillDocumentMatchesGolden(t *testing.T) {
	bundle, diagnostics := Bundle()
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %#v", diagnostics)
	}
	raw, handled, err := bundle.ReadVirtual("cyber://skills/cyber/SKILL.md")
	if err != nil || !handled {
		t.Fatalf("ReadVirtual(SKILL.md) handled=%v err=%v", handled, err)
	}
	golden, err := os.ReadFile(filepath.Join("..", "testdata", "cyber_skill_original.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if raw != string(golden) {
		t.Fatalf("cyber skill document drifted from the snapshot: got %d bytes, want %d bytes", len(raw), len(golden))
	}
	mounted, err := fs.ReadFile(FS(), "cyber/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(mounted) != string(golden) {
		t.Fatal("the mounted cyber skill document drifted from the snapshot")
	}
	// The assessment document lives outside the mounted cyber/ and scan/
	// prefixes, so the standalone path is unhandled in every mode, matching
	// the pre-split distribution.
	if _, handled, _ := bundle.ReadVirtual("cyber://skills/cyber/assessment.md"); handled {
		t.Fatal("the standalone assessment path must not be served")
	}
}

// The skill documents are spliced on \n section boundaries and go:embed embeds
// the working-tree bytes, so a CRLF checkout must fail this test instead of
// breaking the scanner extension at load time.
func TestEmbeddedSkillDocumentsHaveNoCarriageReturns(t *testing.T) {
	for _, name := range []string{skillDocument, assessmentDocument} {
		raw, err := content.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsRune(string(raw), '\r') {
			t.Fatalf("%s contains carriage returns; .gitattributes must pin *.md to LF", name)
		}
	}
}

func entryNames(entries []fs.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// The tools-only mode serves the truncated skill document and no assessment
// file; the rest of the owned tree stays readable.
func TestToolsBundleServesToolsOnlyDocument(t *testing.T) {
	bundle, diagnostics := ToolsBundle()
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %#v", diagnostics)
	}
	raw, handled, err := bundle.ReadVirtual("cyber://skills/cyber/SKILL.md")
	if err != nil || !handled {
		t.Fatalf("ReadVirtual(SKILL.md) handled=%v err=%v", handled, err)
	}
	for _, gone := range []string{"## Report Generation", "## Verification Standard", "## Evidence & Findings", "{{findings_path}}"} {
		if strings.Contains(raw, gone) {
			t.Fatalf("tools skill document still carries %q", gone)
		}
	}
	for _, want := range []string{"# Cyber ASM and Penetration Testing", "## Scan Output Consumption", "## Execution Environment", "## Tool Invocation Rules"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("tools skill document lost %q", want)
		}
	}
	if _, handled, _ := bundle.ReadVirtual("cyber://skills/cyber/assessment.md"); handled {
		t.Fatal("tools mode must not serve the assessment document")
	}
	if _, err := fs.Stat(ToolsFS(), "cyber/assessment.md"); err == nil {
		t.Fatal("the tools mount still exposes the assessment document")
	}
	// The tools mode must not change the cyber/ directory listing.
	benchmarkEntries, err := fs.ReadDir(FS(), "cyber")
	if err != nil {
		t.Fatal(err)
	}
	toolsEntries, err := fs.ReadDir(ToolsFS(), "cyber")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(entryNames(benchmarkEntries), entryNames(toolsEntries)) {
		t.Fatalf("the tools mode changed the cyber/ listing: %v vs %v", entryNames(benchmarkEntries), entryNames(toolsEntries))
	}
	mounted, err := fs.ReadFile(ToolsFS(), "cyber/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(mounted) != raw {
		t.Fatal("the tools mount and the tools bundle serve different skill documents")
	}
	for _, location := range []string{
		"cyber://skills/cyber/okf/easm/gogo.md",
		"cyber://skills/cyber/reference/report.md",
		"cyber://skills/scan/verify.md",
	} {
		if _, handled, err := bundle.ReadVirtual(location); err != nil || !handled {
			t.Fatalf("ReadVirtual(%s) handled=%v err=%v", location, handled, err)
		}
	}
}

func TestBundleProvidesCyberSkill(t *testing.T) {
	bundle, diagnostics := Bundle()
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %#v", diagnostics)
	}
	if len(bundle.Skills) != 1 {
		t.Fatalf("skills = %#v", bundle.Skills)
	}
	skill := bundle.Skills[0]
	if skill.Name != "cyber" || skill.Description == "" {
		t.Fatalf("skill = %#v", skill)
	}
	if skill.Location != "cyber://skills/cyber/SKILL.md" || skill.BaseDir != "cyber://skills/cyber" {
		t.Fatalf("location = %q base = %q", skill.Location, skill.BaseDir)
	}
	if skill.Source != skills.SourceBundle {
		t.Fatalf("source = %q", skill.Source)
	}
}

func TestReadVirtualServesSkillTree(t *testing.T) {
	bundle, _ := Bundle()
	for location, want := range map[string]string{
		"cyber://skills/cyber/SKILL.md":            "# Cyber ASM and Penetration Testing",
		"cyber://skills/cyber/okf/easm/gogo.md":    "# Gogo",
		"cyber://skills/cyber/reference/report.md": "report",
		"cyber://skills/scan/verify.md":            "verify",
	} {
		raw, handled, err := bundle.ReadVirtual(location)
		if err != nil || !handled {
			t.Fatalf("ReadVirtual(%s) handled=%v err=%v", location, handled, err)
		}
		if !strings.Contains(strings.ToLower(raw), strings.ToLower(want)) {
			t.Fatalf("ReadVirtual(%s) missing %q", location, want)
		}
	}

	if _, handled, _ := bundle.ReadVirtual("cyber://skills/cyber/okf/easm/missing.md"); handled {
		t.Fatal("missing file must fall through to later bundles")
	}
	if _, handled, _ := bundle.ReadVirtual("cyber://skills/runtime/tmux.md"); handled {
		t.Fatal("runtime shelf is not owned by this bundle")
	}
	if _, handled, _ := bundle.ReadVirtual("ioa://skills/ioa/SKILL.md"); handled {
		t.Fatal("foreign scheme must not be handled")
	}
}
