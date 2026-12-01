// Package skills embeds the cybersecurity skill tree owned by the scanner
// extension: the cyber skill, its OKF tool concepts, and the scan workflow
// documents. The content is contributed as a skills.Bundle and mounted for
// virtual reads by the owning extension, so hosts without the scanner carry
// none of it.
package skills

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/chainreactors/cyber/agent/skills"
)

//go:embed all:*
var content embed.FS

const (
	skillDocument = "cyber/SKILL.md"
	// The assessment sections sit outside the mounted cyber/ and scan/
	// directories, so no mode serves them as a standalone document.
	assessmentDocument = "cyber-assessment.md"
	executionBoundary  = "## Execution Environment\n"
	rulesBoundary      = "## Tool Invocation Rules\n"
	assessmentBoundary = "## Verification Standard\n"
)

// mode selects how the split cyber skill documents are served.
type mode int

const (
	// benchmarkMode serves the full cyber skill document: the assessment
	// sections are spliced back into SKILL.md.
	benchmarkMode mode = iota
	// toolsMode serves the tools-only skill document.
	toolsMode
)

// Bundle returns the scanner skill contribution with the full cyber skill
// document, plus virtual reads under cyber://skills/cyber/ and
// cyber://skills/scan/.
func Bundle() (skills.Bundle, []skills.Diagnostic) {
	return bundleFor(benchmarkMode)
}

// ToolsBundle returns the scanner skill contribution with the tools-only
// cyber skill document: the benchmark assessment sections are not part of the
// skill body, and the assessment document is not served.
func ToolsBundle() (skills.Bundle, []skills.Diagnostic) {
	return bundleFor(toolsMode)
}

// FS returns the embedded tree for virtual file mounts with the full cyber
// skill document.
func FS() fs.FS { return fsFor(benchmarkMode) }

// ToolsFS returns the embedded tree for virtual file mounts with the
// tools-only cyber skill document.
func ToolsFS() fs.FS { return fsFor(toolsMode) }

func bundleFor(m mode) (skills.Bundle, []skills.Diagnostic) {
	raw, err := content.ReadFile(skillDocument)
	if err != nil {
		return skills.Bundle{}, []skills.Diagnostic{{Path: skillDocument, Message: err.Error()}}
	}
	fm, _ := skills.ParseFrontmatter(string(raw))
	if fm.Description == "" {
		return skills.Bundle{}, []skills.Diagnostic{{Path: skillDocument, Message: "description is required"}}
	}
	skill := skills.Skill{
		Name:        fm.Name,
		Description: fm.Description,
		Internal:    fm.Internal,
		Source:      skills.SourceBundle,
		Location:    "cyber://skills/cyber/SKILL.md",
		BaseDir:     "cyber://skills/cyber",
	}
	return skills.Bundle{
		Skills:      []skills.Skill{skill},
		ReadVirtual: func(location string) (string, bool, error) { return readVirtual(m, location) },
	}, nil
}

// readVirtual serves the embedded tree for the mode. A miss inside the owned
// prefixes is reported as unhandled so later bundles can claim the same
// namespace (the ioa bundle serves additional documents under
// cyber://skills/cyber/).
func readVirtual(m mode, location string) (string, bool, error) {
	var rel string
	switch {
	case strings.HasPrefix(location, "cyber://skills/cyber/"):
		rel = "cyber/" + strings.TrimPrefix(location, "cyber://skills/cyber/")
	case strings.HasPrefix(location, "cyber://skills/scan/"):
		rel = "scan/" + strings.TrimPrefix(location, "cyber://skills/scan/")
	default:
		return "", false, nil
	}
	if rel == skillDocument && m == benchmarkMode {
		document, err := assembleSkill()
		if err != nil {
			return "", true, err
		}
		return document, true, nil
	}
	data, err := content.ReadFile(rel)
	if err == nil {
		return string(data), true, nil
	}
	return "", false, nil
}

// fsFor returns the embedded tree view for the mode: the mode-dependent
// documents are resolved the same way as the bundle's virtual reads.
func fsFor(m mode) fs.FS { return modeFS{mode: m} }

// modeFS serves the embedded tree with the mode-dependent skill documents.
type modeFS struct {
	mode mode
}

func (m modeFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if name == skillDocument && m.mode == benchmarkMode {
		document, err := assembleSkill()
		if err != nil {
			return nil, &fs.PathError{Op: "open", Path: name, Err: err}
		}
		return newDocumentFile(name, document), nil
	}
	return content.Open(name)
}

// assembleSkill rebuilds the full cyber skill document: the assessment
// sections are spliced back into the positions that the execution-environment
// and tool-rules section headers mark in the tools-only file.
func assembleSkill() (string, error) {
	rawSkill, err := content.ReadFile(skillDocument)
	if err != nil {
		return "", err
	}
	rawAssessment, err := content.ReadFile(assessmentDocument)
	if err != nil {
		return "", err
	}
	skill, assessment := string(rawSkill), string(rawAssessment)
	execution := strings.Index(skill, executionBoundary)
	rules := strings.Index(skill, rulesBoundary)
	verification := strings.Index(assessment, assessmentBoundary)
	if execution < 0 || rules < 0 || execution > rules || verification < 0 {
		return "", fmt.Errorf("cyber skill split is inconsistent: SKILL.md or assessment.md is missing a section header")
	}
	var out strings.Builder
	out.WriteString(skill[:execution])
	out.WriteString(assessment[:verification])
	out.WriteString(skill[execution:rules])
	out.WriteString(assessment[verification:])
	out.WriteString(skill[rules:])
	return out.String(), nil
}

// documentFile is a read-only fs.File over an assembled document.
type documentFile struct {
	name   string
	data   []byte
	offset int64
}

func newDocumentFile(name, document string) *documentFile {
	return &documentFile{name: name, data: []byte(document)}
}

func (f *documentFile) Stat() (fs.FileInfo, error) { return documentInfo{f}, nil }
func (f *documentFile) Close() error               { return nil }

func (f *documentFile) Read(p []byte) (int, error) {
	if f.offset >= int64(len(f.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.data[f.offset:])
	f.offset += int64(n)
	return n, nil
}

// documentInfo describes one assembled document as a regular file.
type documentInfo struct {
	file *documentFile
}

func (i documentInfo) Name() string       { return path.Base(i.file.name) }
func (i documentInfo) Size() int64        { return int64(len(i.file.data)) }
func (i documentInfo) Mode() fs.FileMode  { return 0o444 }
func (i documentInfo) ModTime() time.Time { return time.Time{} }
func (i documentInfo) IsDir() bool        { return false }
func (i documentInfo) Sys() any           { return nil }
