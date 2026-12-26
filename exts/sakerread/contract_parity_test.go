package sakerread

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	coretool "github.com/chainreactors/cyber/core/tool"
)

// The read contract is written in more than one place: the harness owns the
// tool arguments, their JSON schema and the model-facing description; Saker
// owns the CLI flags, the four-line trailer and the Skills/prompts that point
// the model at these tools. This file pins the harness half as a checked-in
// snapshot (`testdata/read-contract.json`) and verifies the schema <-> flag
// bridge inside the harness. `cmd/saker/read_contract_parity_test.go` reads the
// same snapshot to compare the Saker CLI flags, trailer and Skill/prompt names
// against it; a drift on either side fails one of the two tests.
//
// Baseline: default full mode (SAKER_READ_HELP unset), eight tools, facts long
// description byte-for-byte. Refresh after an intentional full-mode contract
// change with:
//
//	UPDATE_READ_CONTRACT=1 go test ./exts/sakerread -run TestReadContractSnapshotMatchesFullModeTools -count=1
//
// This also refreshes the layered resident snapshot (read-contract-layered.json).
// Then update docs/08-read-contract.md in Saker and rerun the Saker parity test.
const (
	readContractSnapshotPath        = "testdata/read-contract.json"
	readContractLayeredSnapshotPath = "testdata/read-contract-layered.json"
	readContractSchemaTag           = "saker-read-contract/1"
	readContractLayeredSchemaTag    = "saker-read-contract-layered/1"
	readContractUpdateEnv           = "UPDATE_READ_CONTRACT"
	readContractMode                = "full"
	readContractLayeredMode         = "layered"
)

// readContractToolOrder is the baseline registration order in full mode.
var readContractToolOrder = []string{
	boardToolName, wakeToolName, focusToolName, factsToolName, changesToolName, readinessToolName, playbooksToolName, kbToolName,
}

// readContractVerbByTool is the one-to-one tool -> CLI verb mapping the
// snapshot records. A swap here would send the model to the wrong read verb.
var readContractVerbByTool = map[string]string{
	boardToolName:     "board",
	wakeToolName:      "wake",
	focusToolName:     "focus",
	factsToolName:     "facts",
	changesToolName:   "changes",
	readinessToolName: "readiness",
	playbooksToolName: "playbooks",
	kbToolName:        "kb",
}

// readContractTrailerFields is the trailer contract the CLI's cliWriter.finish
// always prints (in this order). The Saker parity test checks the real
// cliWriter.finish output against these fields; this side checks that every
// tool description names all four.
var readContractTrailerFields = []string{"truncated", "dropped", "has_more", "next_cursor"}

// readContractDetailWindows are the facts single-id detail window properties.
// They are only valid with exactly one ids element; the dedicated test below
// checks each one is emitted as its own CLI flag and that the four are present
// in the schema, the snapshot and the emitted flag list.
var readContractDetailWindows = []string{"doc_offset", "doc_limit", "evidence_offset", "evidence_limit"}

// readContractVersionSelectors are the mutually exclusive historical-version
// selectors on saker_facts. They share the single-id constraint with the detail
// windows, but are not paging windows; the flags/schema check treats them
// separately so no single invocation may carry both.
var readContractVersionSelectors = []string{"claim_version", "record_version"}

// readContractPagination is the pagination capability of one tool. It is
// derived from the schema (limit/cursor arguments) and the facts detail
// windows; a change to either must show up in the snapshot and in the Saker
// Skill pagination claims checked by the cross-repo test.
type readContractPagination struct {
	ServerPaged   bool     `json:"server_paged"`
	LimitArg      bool     `json:"limit_arg"`
	CursorArg     bool     `json:"cursor_arg"`
	OffsetArg     bool     `json:"offset_arg,omitempty"`
	DetailWindows []string `json:"detail_windows,omitempty"`
}

// readContractExpectedPagination is the baseline capability table. The
// it-is-derived-from-schema checks below make sure schema and table agree;
// this table makes an accidental schema widening (for example adding a limit
// to board) a test failure instead of a silent snapshot refresh.
var readContractExpectedPagination = map[string]readContractPagination{
	boardToolName:     {ServerPaged: false, LimitArg: false, CursorArg: false},
	wakeToolName:      {ServerPaged: false, LimitArg: false, CursorArg: false},
	focusToolName:     {ServerPaged: true, LimitArg: true, CursorArg: true},
	factsToolName:     {ServerPaged: true, LimitArg: true, CursorArg: true, DetailWindows: readContractDetailWindows},
	changesToolName:   {ServerPaged: true, LimitArg: true, CursorArg: true},
	readinessToolName: {ServerPaged: false, LimitArg: false, CursorArg: false},
	playbooksToolName: {ServerPaged: true, LimitArg: true, CursorArg: true, DetailWindows: []string{"doc_offset", "doc_limit"}},
	kbToolName:        {ServerPaged: true, LimitArg: true, CursorArg: false, OffsetArg: true},
}

type readContractTrailer struct {
	Fields []string `json:"fields"`
}

type readContractTool struct {
	Name              string                 `json:"name"`
	Verb              string                 `json:"verb"`
	DescriptionBytes  int                    `json:"description_bytes"`
	DescriptionSHA256 string                 `json:"description_sha256"`
	Description       string                 `json:"description"`
	Pagination        readContractPagination `json:"pagination"`
	Required          []string               `json:"required"`
	Properties        []string               `json:"properties"`
	Flags             []string               `json:"flags"`
	Schema            json.RawMessage        `json:"schema"`
}

type readContractSnapshot struct {
	Schema  string              `json:"schema"`
	Mode    string              `json:"mode"`
	Source  string              `json:"source"`
	Trailer readContractTrailer `json:"trailer"`
	Tools   []readContractTool  `json:"tools"`
}

// readContractLayeredTool pins one short resident description from the
// SAKER_READ_HELP=layered arm. Saker now defaults to layered, so the full-only
// snapshot above cannot lock what the model sees in production; this snapshot
// is the harness-side golden for the eight short descriptions and saker_help.
type readContractLayeredTool struct {
	Name              string `json:"name"`
	Verb              string `json:"verb"`
	DescriptionBytes  int    `json:"description_bytes"`
	DescriptionSHA256 string `json:"description_sha256"`
	Description       string `json:"description"`
}

// readContractLayeredHelp pins the local saker_help tool definition mounted in
// layered mode. It returns the full-mode text of each topic; the topic enum and
// description are part of the resident layered surface.
type readContractLayeredHelp struct {
	Name              string   `json:"name"`
	DescriptionBytes  int      `json:"description_bytes"`
	DescriptionSHA256 string   `json:"description_sha256"`
	Description       string   `json:"description"`
	TopicEnum         []string `json:"topic_enum"`
}

type readContractLayeredSnapshot struct {
	Schema                        string                    `json:"schema"`
	Mode                          string                    `json:"mode"`
	Source                        string                    `json:"source"`
	ResidentDescriptionBytesTotal int                       `json:"resident_description_bytes_total"`
	Help                          readContractLayeredHelp   `json:"help"`
	Tools                         []readContractLayeredTool `json:"tools"`
}

// readContractFullTools returns the default full-mode tools as concrete
// *cliTool values. The concrete type is needed only to reach the unexported
// args struct and flags mapper; the snapshot itself is built from the public
// Name/Description/Definition surface.
func readContractFullTools(t *testing.T) []*cliTool {
	t.Helper()
	// Force the default full baseline even when the developer shell exports
	// SAKER_READ_HELP for an A/B arm.
	t.Setenv("SAKER_READ_HELP", "")
	tools := newTools(nil, time.Second)
	out := make([]*cliTool, 0, len(tools))
	for _, tool := range tools {
		concrete, ok := tool.(*cliTool)
		if !ok {
			t.Fatalf("full-mode tool %T is not *cliTool", tool)
		}
		out = append(out, concrete)
	}
	return out
}

// readContractArgsInfo describes the Go args struct behind one tool: the JSON
// field names in declaration order plus the matching reflect fields, which are
// what the sample-value generator uses to build valid argument JSON.
type readContractArgsInfo struct {
	order  []string
	fields map[string]reflect.StructField
}

func readContractArgsOf(t *testing.T, proto any) readContractArgsInfo {
	t.Helper()
	typ := reflect.TypeOf(proto)
	if typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ == nil || typ.Kind() != reflect.Struct {
		t.Fatalf("args prototype %T is not a struct", proto)
	}
	info := readContractArgsInfo{fields: map[string]reflect.StructField{}}
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		info.order = append(info.order, name)
		info.fields[name] = field
	}
	return info
}

func readContractSampleOf(t *testing.T, name string, field reflect.StructField) any {
	t.Helper()
	if name == "layer" {
		// layer is an enum string; a plain "sample" would be rejected by the
		// flag mapper and the schema enum is hot/warm/cold/focus.
		return "hot"
	}
	if name == "status" {
		// playbooks status filter; the schema enum is confirmed/candidate/retired.
		return "candidate"
	}
	if name == "archived" {
		// playbooks archive filter; the schema enum is exclude/include/only.
		return "include"
	}
	switch field.Type.Kind() {
	case reflect.String:
		return "sample"
	case reflect.Int:
		// limit: 0 means "CLI default page size" and emits no --limit flag, so
		// the sample must be positive to prove the mapping.
		return 3
	case reflect.Pointer:
		switch field.Type.Elem().Kind() {
		case reflect.Int, reflect.Uint64:
			return 1
		default:
			t.Fatalf("no sample for pointer field %q of type %s", name, field.Type)
		}
	case reflect.Slice:
		if field.Type.Elem().Kind() == reflect.String {
			return []string{"f_sample"}
		}
		t.Fatalf("no sample for slice field %q of type %s", name, field.Type)
	default:
		t.Fatalf("no sample for field %q of type %s", name, field.Type)
	}
	return nil
}

// readContractSchema decodes the tool's input schema into its property set and
// raw property definitions.
type readContractSchema struct {
	Type       string                     `json:"type"`
	Properties map[string]json.RawMessage `json:"properties"`
	Required   []string                   `json:"required"`
}

func readContractSchemaOf(t *testing.T, tool coretool.Tool) readContractSchema {
	t.Helper()
	definition := tool.Definition()
	if definition == nil || definition.InputSchema == nil {
		t.Fatalf("%s has no input schema", tool.Name())
	}
	var schema readContractSchema
	if err := json.Unmarshal(definition.InputSchema.Data, &schema); err != nil {
		t.Fatalf("%s input schema is not JSON: %v", tool.Name(), err)
	}
	if schema.Type != "object" {
		t.Fatalf("%s input schema type = %q, want object", tool.Name(), schema.Type)
	}
	return schema
}

// readContractEmittedFlags runs the tool's argument -> flag mapper and returns
// the flag names in the order emitted. Every harness flag is `--name value`;
// a flag without a value would be a new shape the cross-repo parity test does
// not model, so it fails here instead of being silently skipped.
func readContractEmittedFlags(t *testing.T, tool *cliTool, arguments string) []string {
	t.Helper()
	raw, err := tool.flags(arguments)
	if err != nil {
		t.Fatalf("%s flags(%s) failed: %v", tool.name, arguments, err)
	}
	if len(raw)%2 != 0 {
		t.Fatalf("%s flags(%s) = %v, want --name value pairs", tool.name, arguments, raw)
	}
	names := make([]string, 0, len(raw)/2)
	for i := 0; i < len(raw); i += 2 {
		if !strings.HasPrefix(raw[i], "--") {
			t.Fatalf("%s flags(%s) = %v: token %q is not a --flag", tool.name, arguments, raw, raw[i])
		}
		names = append(names, raw[i])
	}
	return names
}

func readContractFlagName(property string) string {
	// The harness arg names are snake_case and the CLI flags kebab-case; this
	// is the only mapping rule the Saker parity test assumes.
	return "--" + strings.ReplaceAll(property, "_", "-")
}

func readContractFlatten(scopes ...[]string) []string {
	var out []string
	for _, scope := range scopes {
		out = append(out, scope...)
	}
	return out
}

func readContractAllArguments(t *testing.T, info readContractArgsInfo) string {
	t.Helper()
	args := make(map[string]any, len(info.order))
	for _, name := range info.order {
		// claim_version and record_version are mutually exclusive: no single
		// invocation can carry both. The snapshot adds the alternate selector's
		// flag through readContractAllFlags below.
		if name == "record_version" {
			if _, hasClaim := info.fields["claim_version"]; hasClaim {
				continue
			}
		}
		args[name] = readContractSampleOf(t, name, info.fields[name])
	}
	payload, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal all-arguments sample: %v", err)
	}
	return string(payload)
}

// readContractWindowCompanion returns the argument a detail-window or
// historical-version flag requires on the tool that owns it. The mapper
// refuses the window alone, so a one-property sample has to carry this
// companion; the flag assertion then includes the companion's flag too.
func readContractWindowCompanion(toolName, property string) (string, any, bool) {
	if !slices.Contains(readContractDetailWindows, property) && !slices.Contains(readContractVersionSelectors, property) {
		return "", nil, false
	}
	switch toolName {
	case factsToolName:
		return "ids", []string{"f_sample"}, true
	case playbooksToolName:
		if slices.Contains(readContractVersionSelectors, property) {
			return "", nil, false
		}
		return "id", "pb_sample", true
	default:
		return "", nil, false
	}
}

func readContractSingleArgument(t *testing.T, toolName string, info readContractArgsInfo, property string) string {
	t.Helper()
	field, ok := info.fields[property]
	if !ok {
		t.Fatalf("schema property %q has no args struct field", property)
	}
	args := map[string]any{property: readContractSampleOf(t, property, field)}
	if companion, value, ok := readContractWindowCompanion(toolName, property); ok {
		args[companion] = value
	}
	payload, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal single-argument sample %q: %v", property, err)
	}
	return string(payload)
}

// readContractAllFlags returns the full supported flag set. Every property is
// emitted for the all-arguments sample except a mutually exclusive alternate
// version selector, which is emitted from its own single-id sample; this keeps
// the snapshot's flag list equal to the schema without asking the mapper to
// accept an impossible combination.
func readContractAllFlags(t *testing.T, tool *cliTool, info readContractArgsInfo) []string {
	t.Helper()
	// playbooks has three mutually exclusive input modes. The all-arguments
	// helper cannot put id and list/recall fields in one sample, so collect the
	// list/recall flags and the detail-window flags from valid mode samples.
	if tool.name == playbooksToolName {
		emitted := readContractEmittedFlags(t, tool, `{"q":"sample","tag":"sample","status":"candidate","archived":"include","limit":1,"cursor":"c"}`)
		emitted = append(emitted, readContractEmittedFlags(t, tool, `{"intent":"in_sample","q":"sample","limit":1,"cursor":"c"}`)...)
		emitted = append(emitted, readContractEmittedFlags(t, tool, `{"id":"pb_sample","doc_offset":0,"doc_limit":1}`)...)
		return slices.Compact(readContractSorted(emitted))
	}
	// kb's id mode is exclusive with every list parameter, so the all-args
	// helper cannot put id and q/tag/limit/offset in one valid sample either.
	if tool.name == kbToolName {
		emitted := readContractEmittedFlags(t, tool, `{"id":"kb_sample"}`)
		emitted = append(emitted, readContractEmittedFlags(t, tool, `{"q":"sample","tag":"sample","limit":1,"offset":1}`)...)
		return slices.Compact(readContractSorted(emitted))
	}
	emitted := readContractEmittedFlags(t, tool, readContractAllArguments(t, info))
	if tool.name == factsToolName {
		emitted = append(emitted, readContractEmittedFlags(t, tool, `{"ids":["f_sample"],"record_version":1}`)...)
	}
	return slices.Compact(readContractSorted(emitted))
}

func readContractSorted(values []string) []string {
	out := slices.Clone(values)
	sort.Strings(out)
	return out
}

// TestReadContractSchemaPropertiesMatchFlags verifies the within-harness half
// of the contract: every schema property is emitted by the flags mapper under
// the matching CLI flag, no flag is emitted outside the schema, and the Go args
// struct has exactly the schema's properties. The facts doc/evidence windows
// are covered both individually here and in
// TestReadContractFactsDetailWindows.
func TestReadContractSchemaPropertiesMatchFlags(t *testing.T) {
	tools := readContractFullTools(t)
	if len(tools) != len(readContractToolOrder) {
		t.Fatalf("full mode registered %d tools, want %d", len(tools), len(readContractToolOrder))
	}
	for _, tool := range tools {
		t.Run(tool.name, func(t *testing.T) {
			schema := readContractSchemaOf(t, tool)
			info := readContractArgsOf(t, tool.args)

			// Schema properties and Go args fields must be the same set; a
			// field missing from the schema is invisible to the model, and a
			// schema property with no field cannot be decoded.
			schemaProps := make([]string, 0, len(schema.Properties))
			for name := range schema.Properties {
				schemaProps = append(schemaProps, name)
			}
			if got, want := readContractSorted(schemaProps), readContractSorted(info.order); !slices.Equal(got, want) {
				t.Fatalf("schema properties %v != args struct JSON fields %v", got, want)
			}
			if len(schema.Required) != 0 {
				t.Fatalf("schema required = %v, want all args optional", schema.Required)
			}

			// Every property maps to exactly its own flag. Detail-window and
			// version samples carry the one-identifier companion their mapper
			// requires, so the emitted set is that companion plus the flag.
			for _, property := range info.order {
				arguments := readContractSingleArgument(t, tool.name, info, property)
				emitted := readContractEmittedFlags(t, tool, arguments)
				want := []string{readContractFlagName(property)}
				if companion, _, ok := readContractWindowCompanion(tool.name, property); ok {
					want = append([]string{"--" + strings.ReplaceAll(companion, "_", "-")}, want...)
				}
				if got, wantSorted := readContractSorted(emitted), readContractSorted(want); !slices.Equal(got, wantSorted) {
					t.Errorf("property %q emits flags %v, want %v", property, got, wantSorted)
				}
			}

			// With every property populated the mapper must emit exactly the
			// schema's flag set: no hidden extra argument and no property
			// silently dropped.
			emitted := readContractAllFlags(t, tool, info)
			want := make([]string, 0, len(info.order))
			for _, property := range info.order {
				want = append(want, readContractFlagName(property))
			}
			if got, wantSorted := readContractSorted(emitted), readContractSorted(want); !slices.Equal(got, wantSorted) {
				t.Fatalf("all-args flags %v != schema flags %v", got, wantSorted)
			}
			// No duplicate flag names (two properties collapsing to one flag
			// would make one of them unreachable).
			seen := map[string]string{}
			for _, property := range info.order {
				flag := readContractFlagName(property)
				if previous, ok := seen[flag]; ok {
					t.Errorf("properties %q and %q both map to %s", previous, property, flag)
				}
				seen[flag] = property
			}
		})
	}
}

// TestReadContractFactsDetailWindows pins the four facts single-id detail
// window properties end to end: they are in the schema as integers, each maps
// to its own CLI flag, and the mapper refuses them without exactly one id.
// The P4 single-fact paging contract depends on these four names crossing the
// harness/Saker boundary unchanged.
func TestReadContractFactsDetailWindows(t *testing.T) {
	tools := readContractFullTools(t)
	byName := map[string]*cliTool{}
	for _, tool := range tools {
		byName[tool.name] = tool
	}
	facts, ok := byName[factsToolName]
	if !ok {
		t.Fatalf("full mode has no %s", factsToolName)
	}
	schema := readContractSchemaOf(t, facts)
	for _, property := range readContractDetailWindows {
		raw, ok := schema.Properties[property]
		if !ok {
			t.Fatalf("%s schema is missing %q", factsToolName, property)
		}
		var decoded struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("%s schema property %q: %v", factsToolName, property, err)
		}
		if decoded.Type != "integer" {
			t.Errorf("%s schema property %q type = %q, want integer", factsToolName, property, decoded.Type)
		}
		arguments := fmt.Sprintf(`{"ids":["f_sample"],%q:1}`, property)
		emitted := readContractEmittedFlags(t, facts, arguments)
		want := []string{"--ids", readContractFlagName(property)}
		if got, wantSorted := readContractSorted(emitted), readContractSorted(want); !slices.Equal(got, wantSorted) {
			t.Errorf("%s %q emits flags %v, want %v", factsToolName, property, got, wantSorted)
		}
	}
	// The windows are a single-id contract: applying one to several ids would
	// give every id the same window, so the mapper must refuse rather than
	// silently truncate every record.
	for _, arguments := range []string{
		`{"ids":["f_1","f_2"],"doc_offset":1}`,
		`{"ids":["f_1","f_2"],"doc_limit":1}`,
		`{"ids":["f_1","f_2"],"evidence_offset":1}`,
		`{"ids":["f_1","f_2"],"evidence_limit":1}`,
		`{"doc_offset":1}`,
		`{"evidence_limit":1}`,
	} {
		if _, err := facts.flags(arguments); err == nil {
			t.Errorf("%s accepted %s; detail windows require exactly one ids element", factsToolName, arguments)
		}
	}
}

// playbooks has its own single-id body window. The property names are the
// same as facts doc windows, but the companion identifier is id (singular);
// the mapper must refuse either window without it.
func TestReadContractPlaybooksDetailWindows(t *testing.T) {
	tools := readContractFullTools(t)
	byName := map[string]*cliTool{}
	for _, tool := range tools {
		byName[tool.name] = tool
	}
	playbooks, ok := byName[playbooksToolName]
	if !ok {
		t.Fatalf("full mode has no %s", playbooksToolName)
	}
	schema := readContractSchemaOf(t, playbooks)
	for _, property := range []string{"doc_offset", "doc_limit"} {
		raw, ok := schema.Properties[property]
		if !ok {
			t.Fatalf("%s schema is missing %q", playbooksToolName, property)
		}
		var decoded struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("%s schema property %q: %v", playbooksToolName, property, err)
		}
		if decoded.Type != "integer" {
			t.Errorf("%s schema property %q type = %q, want integer", playbooksToolName, property, decoded.Type)
		}
		arguments := fmt.Sprintf(`{"id":"pb_sample",%q:1}`, property)
		emitted := readContractEmittedFlags(t, playbooks, arguments)
		want := []string{"--id", readContractFlagName(property)}
		if got, wantSorted := readContractSorted(emitted), readContractSorted(want); !slices.Equal(got, wantSorted) {
			t.Errorf("%s %q emits flags %v, want %v", playbooksToolName, property, got, wantSorted)
		}
	}
	for _, arguments := range []string{
		`{"doc_offset":1}`,
		`{"doc_limit":1}`,
	} {
		if _, err := playbooks.flags(arguments); err == nil {
			t.Errorf("%s accepted %s; doc windows require id", playbooksToolName, arguments)
		}
	}
}

// The two historical-version selectors are integers, each maps to its own CLI
// flag, and they are mutually exclusive single-id selectors: zero, a second id,
// both selectors or a missing id are rejected before the CLI runs.
func TestReadContractFactsVersionSelectors(t *testing.T) {
	facts := map[string]*cliTool{}
	for _, tool := range readContractFullTools(t) {
		facts[tool.name] = tool
	}
	f, ok := facts[factsToolName]
	if !ok {
		t.Fatalf("full mode has no %s", factsToolName)
	}
	schema := readContractSchemaOf(t, f)
	for _, property := range readContractVersionSelectors {
		raw, ok := schema.Properties[property]
		if !ok {
			t.Fatalf("%s schema is missing %q", factsToolName, property)
		}
		var decoded struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("%s schema property %q: %v", factsToolName, property, err)
		}
		if decoded.Type != "integer" {
			t.Errorf("%s schema property %q type = %q, want integer", factsToolName, property, decoded.Type)
		}
		arguments := fmt.Sprintf(`{"ids":["f_sample"],%q:1}`, property)
		emitted := readContractEmittedFlags(t, f, arguments)
		want := []string{"--ids", readContractFlagName(property)}
		if got, wantSorted := readContractSorted(emitted), readContractSorted(want); !slices.Equal(got, wantSorted) {
			t.Errorf("%s %q emits flags %v, want %v", factsToolName, property, got, wantSorted)
		}
	}
	for _, arguments := range []string{
		`{"ids":["f_1","f_2"],"claim_version":1}`,
		`{"ids":["f_1","f_2"],"record_version":1}`,
		`{"claim_version":1}`,
		`{"record_version":1}`,
		`{"ids":["f_1"],"claim_version":1,"record_version":1}`,
		`{"ids":["f_1"],"claim_version":0}`,
		`{"ids":["f_1"],"record_version":0}`,
	} {
		if _, err := f.flags(arguments); err == nil {
			t.Errorf("%s accepted %s; version selectors require one id, one selector and a positive version", factsToolName, arguments)
		}
	}
}

// TestReadContractPaginationCapabilities checks the snapshot's capability
// table against the schema: paged verbs carry limit+cursor, non-paged verbs
// carry neither, and facts carries the four detail windows. The Saker parity
// test relies on this table to check the Skills' "board/wake/readiness 不分页"
// claim against the real schema.
func TestReadContractPaginationCapabilities(t *testing.T) {
	tools := readContractFullTools(t)
	if len(tools) != len(readContractExpectedPagination) {
		t.Fatalf("full mode registered %d tools, want %d", len(tools), len(readContractExpectedPagination))
	}
	for _, tool := range tools {
		t.Run(tool.name, func(t *testing.T) {
			schema := readContractSchemaOf(t, tool)
			_, hasLimit := schema.Properties["limit"]
			_, hasCursor := schema.Properties["cursor"]
			_, hasOffset := schema.Properties["offset"]
			got := readContractPagination{
				ServerPaged: hasLimit && (hasCursor || hasOffset),
				LimitArg:    hasLimit,
				CursorArg:   hasCursor,
				OffsetArg:   hasOffset,
			}
			for _, window := range readContractDetailWindows {
				if _, ok := schema.Properties[window]; ok {
					got.DetailWindows = append(got.DetailWindows, window)
				}
			}
			want, ok := readContractExpectedPagination[tool.name]
			if !ok {
				t.Fatalf("no expected pagination entry for %s", tool.name)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s pagination from schema = %+v, want %+v", tool.name, got, want)
			}
		})
	}
}

// TestReadContractDescriptionsCarryTrailerFields checks the trailer contract is
// stated in every tool description: the model has to be able to tell display
// truncation (truncated/dropped) from server pagination (has_more/next_cursor)
// from the tool description alone.
func TestReadContractDescriptionsCarryTrailerFields(t *testing.T) {
	tools := readContractFullTools(t)
	for _, tool := range tools {
		for _, field := range readContractTrailerFields {
			if !strings.Contains(tool.Description(), field) {
				t.Errorf("%s description does not name trailer field %q", tool.name, field)
			}
		}
	}
}

func readContractDescriptionDigest(description string) (string, int) {
	sum := sha256.Sum256([]byte(description))
	return hex.EncodeToString(sum[:]), len(description)
}

// readContractBuildSnapshot captures the current full-mode tool surface. Every
// field is derived from the live definitions (description bytes, schema JSON,
// emitted flags, args struct) except the fixed baseline order/trailer list,
// which the tests above pin.
func readContractBuildSnapshot(t *testing.T, tools []*cliTool) readContractSnapshot {
	t.Helper()
	snapshot := readContractSnapshot{
		Schema:  readContractSchemaTag,
		Mode:    readContractMode,
		Source:  "exts/sakerread default full mode (SAKER_READ_HELP unset): tools.go descriptions + *Args JSON schema + flags mappers",
		Trailer: readContractTrailer{Fields: slices.Clone(readContractTrailerFields)},
		Tools:   make([]readContractTool, 0, len(tools)),
	}
	for _, tool := range tools {
		definition := tool.Definition()
		if definition == nil || definition.InputSchema == nil {
			t.Fatalf("%s has no definition", tool.name)
		}
		schemaBytes := definition.InputSchema.Data
		schema := readContractSchemaOf(t, tool)
		info := readContractArgsOf(t, tool.args)

		properties := make([]string, 0, len(info.order))
		properties = append(properties, info.order...)
		required := slices.Clone(schema.Required)
		if required == nil {
			required = []string{}
		}
		pagination := readContractPagination{
			ServerPaged: schema.Properties != nil && schema.Properties["limit"] != nil && (schema.Properties["cursor"] != nil || schema.Properties["offset"] != nil),
			LimitArg:    schema.Properties["limit"] != nil,
			CursorArg:   schema.Properties["cursor"] != nil,
			OffsetArg:   schema.Properties["offset"] != nil,
		}
		for _, window := range readContractDetailWindows {
			if schema.Properties[window] != nil {
				pagination.DetailWindows = append(pagination.DetailWindows, window)
			}
		}
		emitted := readContractAllFlags(t, tool, info)
		description := tool.Description()
		sha, size := readContractDescriptionDigest(description)

		snapshot.Tools = append(snapshot.Tools, readContractTool{
			Name:              tool.name,
			Verb:              tool.verb,
			DescriptionBytes:  size,
			DescriptionSHA256: sha,
			Description:       description,
			Pagination:        pagination,
			Required:          required,
			Properties:        properties,
			Flags:             emitted,
			Schema:            json.RawMessage(bytes.Clone(schemaBytes)),
		})
	}
	return snapshot
}

// TestReadContractSnapshotMatchesFullModeTools is the harness-side gold
// standard: the checked-in snapshot must equal what the default full-mode
// tools actually expose. Change the environment variable to refresh after an
// intentional contract change; otherwise a description, schema, verb or flag
// change is drift.
func TestReadContractSnapshotMatchesFullModeTools(t *testing.T) {
	tools := readContractFullTools(t)
	if len(tools) != len(readContractToolOrder) {
		t.Fatalf("full mode registered %d tools, want %d", len(tools), len(readContractToolOrder))
	}
	for i, tool := range tools {
		if tool.name != readContractToolOrder[i] {
			t.Fatalf("tool %d = %q, want %q (registration order is part of the snapshot)", i, tool.name, readContractToolOrder[i])
		}
		if verb, ok := readContractVerbByTool[tool.name]; !ok || tool.verb != verb {
			t.Fatalf("%s maps to verb %q, want %q", tool.name, tool.verb, verb)
		}
	}
	got := readContractBuildSnapshot(t, tools)
	data, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	data = append(data, '\n')

	if os.Getenv(readContractUpdateEnv) == "1" {
		if err := os.MkdirAll(filepath.Dir(readContractSnapshotPath), 0o755); err != nil {
			t.Fatalf("create testdata dir: %v", err)
		}
		if err := os.WriteFile(readContractSnapshotPath, data, 0o644); err != nil {
			t.Fatalf("write snapshot: %v", err)
		}
		t.Logf("updated %s (%d bytes); keep docs/08-read-contract.md and the Saker parity test in sync", readContractSnapshotPath, len(data))
		readContractWriteLayeredSnapshot(t)
		return
	}

	want, err := os.ReadFile(readContractSnapshotPath)
	if err != nil {
		t.Fatalf("read snapshot: %v (generate it with %s=1 go test ./exts/sakerread -run TestReadContractSnapshotMatchesFullModeTools -count=1)", err, readContractUpdateEnv)
	}
	if bytes.Equal(data, want) {
		total := 0
		for _, tool := range got.Tools {
			total += tool.DescriptionBytes
		}
		t.Logf("read contract snapshot: %d tools, descriptions %d bytes total (%d snapshot bytes)", len(got.Tools), total, len(want))
		return
	}
	t.Fatalf("full-mode read contract differs from %s:\n%s\nrefresh with %s=1 go test ./exts/sakerread -run TestReadContractSnapshotMatchesFullModeTools -count=1, then update docs/08-read-contract.md and rerun the Saker parity test",
		readContractSnapshotPath, readContractSnapshotDiff(t, want, got), readContractUpdateEnv)
}

// readContractSnapshotDiff names the changed tools so a drift report says which
// description/schema/flag changed instead of dumping a 20 KiB JSON diff.
func readContractSnapshotDiff(t *testing.T, wantBytes []byte, got readContractSnapshot) string {
	t.Helper()
	var want readContractSnapshot
	if err := json.Unmarshal(wantBytes, &want); err != nil {
		return fmt.Sprintf("checked-in snapshot is not valid JSON: %v", err)
	}
	var b strings.Builder
	if want.Schema != got.Schema || want.Mode != got.Mode || want.Source != got.Source {
		fmt.Fprintf(&b, "- header: schema/mode/source changed\n")
	}
	if !slices.Equal(want.Trailer.Fields, got.Trailer.Fields) {
		fmt.Fprintf(&b, "- trailer fields: %v -> %v\n", want.Trailer.Fields, got.Trailer.Fields)
	}
	wantByName := map[string]readContractTool{}
	for _, tool := range want.Tools {
		wantByName[tool.Name] = tool
	}
	for _, tool := range got.Tools {
		old, ok := wantByName[tool.Name]
		if !ok {
			fmt.Fprintf(&b, "- tool %s: added\n", tool.Name)
			continue
		}
		delete(wantByName, tool.Name)
		if old.Verb != tool.Verb {
			fmt.Fprintf(&b, "- tool %s: verb %q -> %q\n", tool.Name, old.Verb, tool.Verb)
		}
		if old.DescriptionSHA256 != tool.DescriptionSHA256 || old.DescriptionBytes != tool.DescriptionBytes {
			fmt.Fprintf(&b, "- tool %s: description %d B (%s) -> %d B (%s)\n",
				tool.Name, old.DescriptionBytes, old.DescriptionSHA256[:12], tool.DescriptionBytes, tool.DescriptionSHA256[:12])
		}
		if !slices.Equal(old.Properties, tool.Properties) {
			fmt.Fprintf(&b, "- tool %s: properties %v -> %v\n", tool.Name, old.Properties, tool.Properties)
		}
		if !slices.Equal(old.Flags, tool.Flags) {
			fmt.Fprintf(&b, "- tool %s: flags %v -> %v\n", tool.Name, old.Flags, tool.Flags)
		}
		if !reflect.DeepEqual(old.Pagination, tool.Pagination) {
			fmt.Fprintf(&b, "- tool %s: pagination %+v -> %+v\n", tool.Name, old.Pagination, tool.Pagination)
		}
	}
	names := make([]string, 0, len(wantByName))
	for name := range wantByName {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&b, "- tool %s: removed\n", name)
	}
	if b.Len() == 0 {
		b.WriteString("- schema or snapshot formatting changed")
	}
	return strings.TrimRight(b.String(), "\n")
}

// TestReadContractSnapshotIsSelfConsistent re-reads the checked-in file and
// validates the facts the Saker parity test consumes, independent of the live
// tool definitions: description SHA/bytes, schema property set, flag list,
// pagination table and the trailer field list. This keeps a hand-edited or
// stale snapshot from passing the cross-repo test with false data.
func TestReadContractSnapshotIsSelfConsistent(t *testing.T) {
	raw, err := os.ReadFile(readContractSnapshotPath)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var snapshot readContractSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snapshot.Schema != readContractSchemaTag {
		t.Fatalf("snapshot schema = %q, want %q", snapshot.Schema, readContractSchemaTag)
	}
	if snapshot.Mode != readContractMode {
		t.Fatalf("snapshot mode = %q, want %q", snapshot.Mode, readContractMode)
	}
	if !slices.Equal(snapshot.Trailer.Fields, readContractTrailerFields) {
		t.Fatalf("snapshot trailer fields = %v, want %v", snapshot.Trailer.Fields, readContractTrailerFields)
	}
	if len(snapshot.Tools) != len(readContractToolOrder) {
		t.Fatalf("snapshot has %d tools, want %d", len(snapshot.Tools), len(readContractToolOrder))
	}
	for i, tool := range snapshot.Tools {
		if tool.Name != readContractToolOrder[i] {
			t.Fatalf("snapshot tool %d = %q, want %q", i, tool.Name, readContractToolOrder[i])
		}
		if tool.Verb != readContractVerbByTool[tool.Name] {
			t.Fatalf("snapshot %s verb = %q, want %q", tool.Name, tool.Verb, readContractVerbByTool[tool.Name])
		}
		sha, size := readContractDescriptionDigest(tool.Description)
		if tool.DescriptionSHA256 != sha || tool.DescriptionBytes != size {
			t.Errorf("snapshot %s description digest/bytes do not match its text (recorded %d B/%s, actual %d B/%s)",
				tool.Name, tool.DescriptionBytes, tool.DescriptionSHA256, size, sha)
		}
		for _, field := range readContractTrailerFields {
			if !strings.Contains(tool.Description, field) {
				t.Errorf("snapshot %s description does not name trailer field %q", tool.Name, field)
			}
		}

		var schema readContractSchema
		if err := json.Unmarshal(tool.Schema, &schema); err != nil {
			t.Fatalf("snapshot %s schema: %v", tool.Name, err)
		}
		if schema.Type != "object" {
			t.Errorf("snapshot %s schema type = %q, want object", tool.Name, schema.Type)
		}
		schemaProps := make([]string, 0, len(schema.Properties))
		for name := range schema.Properties {
			schemaProps = append(schemaProps, name)
		}
		if got, want := readContractSorted(tool.Properties), readContractSorted(schemaProps); !slices.Equal(got, want) {
			t.Errorf("snapshot %s properties %v != schema properties %v", tool.Name, got, want)
		}
		if len(tool.Required) != 0 {
			t.Errorf("snapshot %s required = %v, want all args optional", tool.Name, tool.Required)
		}
		// Snapshot flags are sorted `--name` values and must cover exactly the
		// schema properties through the snake_case -> kebab-case rule.
		wantFlags := make([]string, 0, len(tool.Properties))
		for _, property := range tool.Properties {
			wantFlags = append(wantFlags, readContractFlagName(property))
		}
		if got, want := readContractSorted(tool.Flags), readContractSorted(wantFlags); !slices.Equal(got, want) {
			t.Errorf("snapshot %s flags %v != %v", tool.Name, got, want)
		}

		wantPagination, ok := readContractExpectedPagination[tool.Name]
		if !ok {
			t.Fatalf("no expected pagination for %s", tool.Name)
		}
		if !reflect.DeepEqual(tool.Pagination, wantPagination) {
			t.Errorf("snapshot %s pagination = %+v, want %+v", tool.Name, tool.Pagination, wantPagination)
		}
	}
}

// TestReadContractSnapshotFocusLayerEnumIncludesFocus guards the snapshot half
// of the focus default-layer contract. The Saker parity test compares this enum
// against the CLI's `switch layerName`, and the harness treats omitted/focus as
// the hot+warm index with cold as the explicit continuation. A snapshot that
// still listed only hot/warm/cold would let a CLI that rejects the copy-back
// `layer=focus` pass the cross-repo check, and the schema description is the
// only place a schema-only reader learns what the omitted layer means.
func TestReadContractSnapshotFocusLayerEnumIncludesFocus(t *testing.T) {
	raw, err := os.ReadFile(readContractSnapshotPath)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var snapshot readContractSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	for _, tool := range snapshot.Tools {
		if tool.Verb != "focus" {
			continue
		}
		var schema readContractSchema
		if err := json.Unmarshal(tool.Schema, &schema); err != nil {
			t.Fatalf("snapshot %s schema: %v", tool.Name, err)
		}
		rawLayer, ok := schema.Properties["layer"]
		if !ok {
			t.Fatalf("snapshot %s schema has no layer property", tool.Name)
		}
		var layer struct {
			Type        string   `json:"type"`
			Enum        []string `json:"enum"`
			Description string   `json:"description"`
		}
		if err := json.Unmarshal(rawLayer, &layer); err != nil {
			t.Fatalf("snapshot %s layer property: %v", tool.Name, err)
		}
		if layer.Type != "string" {
			t.Errorf("snapshot %s layer type = %q, want string", tool.Name, layer.Type)
		}
		if want := []string{"hot", "warm", "cold", "focus"}; !slices.Equal(layer.Enum, want) {
			t.Errorf("snapshot %s layer enum = %v, want %v", tool.Name, layer.Enum, want)
		}
		for _, want := range []string{"省略或 focus", "hot+warm", "不含 cold", "cold 用 layer=cold"} {
			if !strings.Contains(layer.Description, want) {
				t.Errorf("snapshot %s layer description is missing %q: %q", tool.Name, want, layer.Description)
			}
		}
		return
	}
	t.Fatalf("snapshot has no focus tool")
}

// TestReadContractHelpMirrorsFullDescriptions ties the layered A/B arm's
// saker_help to the same contract the full snapshot records: the default full
// mode exposes no saker_help; layered mode adds exactly one; its topic enum is
// the registered read verbs; and each topic returns the full-mode description
// byte-for-byte, so the short resident descriptions can never point at a
// second, drifting copy. Every read tool has a shorter resident description in
// layered mode; every schema stays identical.
func TestReadContractHelpMirrorsFullDescriptions(t *testing.T) {
	full := readContractFullTools(t)
	for _, tool := range full {
		if tool.name == helpToolName {
			t.Fatalf("full mode exposes %s; only the layered A/B arm may add it", helpToolName)
		}
	}
	layered := newToolsForMode(nil, time.Second, readHelpModeLayered)
	if len(layered) != len(full)+1 {
		t.Fatalf("layered mode registers %d tools, want %d (full + %s)", len(layered), len(full)+1, helpToolName)
	}
	layeredByName := map[string]coretool.Tool{}
	for _, tool := range layered {
		layeredByName[tool.Name()] = tool
	}
	help, ok := layeredByName[helpToolName]
	if !ok {
		t.Fatalf("layered mode is missing %s", helpToolName)
	}
	helpDefinition := help.Definition()
	if helpDefinition == nil || helpDefinition.InputSchema == nil {
		t.Fatalf("%s has no definition", helpToolName)
	}
	var helpSchema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(helpDefinition.InputSchema.Data, &helpSchema); err != nil {
		t.Fatalf("decode %s schema: %v", helpToolName, err)
	}
	if !slices.Equal(helpSchema.Required, []string{"topic"}) {
		t.Errorf("%s required = %v, want [topic]", helpToolName, helpSchema.Required)
	}
	wantTopics := make([]string, 0, len(full))
	for _, tool := range full {
		wantTopics = append(wantTopics, tool.verb)
	}
	if got := helpSchema.Properties["topic"].Enum; !slices.Equal(got, wantTopics) {
		t.Errorf("%s topic enum = %v, want the %d registered read verbs %v", helpToolName, got, len(wantTopics), wantTopics)
	}

	for _, tool := range full {
		layeredTool, ok := layeredByName[tool.name]
		if !ok {
			t.Fatalf("layered mode is missing %s", tool.name)
		}
		// Every read tool has a short resident description in layered mode;
		// saker_help returns the full text checked above.
		if layeredTool.Description() == tool.Description() {
			t.Errorf("layered %s description equals full; the resident text must be shortened", tool.name)
		}
		if len(layeredTool.Description()) >= len(tool.Description()) {
			t.Errorf("layered %s description = %d B, want shorter than full %d B", tool.name, len(layeredTool.Description()), len(tool.Description()))
		}
		// The schema must not change with the help mode: the on-demand text
		// cannot widen or drop arguments.
		var fullSchema, layeredSchema any
		if err := json.Unmarshal(tool.Definition().InputSchema.Data, &fullSchema); err != nil {
			t.Fatalf("%s full schema: %v", tool.name, err)
		}
		if err := json.Unmarshal(layeredTool.Definition().InputSchema.Data, &layeredSchema); err != nil {
			t.Fatalf("%s layered schema: %v", tool.name, err)
		}
		if !reflect.DeepEqual(fullSchema, layeredSchema) {
			t.Errorf("%s schema changed between full and layered mode", tool.name)
		}
		// saker_help(topic=verb) must return exactly the full description.
		result, err := help.Execute(context.Background(), fmt.Sprintf(`{"topic":%q}`, tool.verb))
		if err != nil {
			t.Fatalf("%s(%s) returned error: %v", helpToolName, tool.verb, err)
		}
		if result == nil || result.IsError {
			t.Fatalf("%s(%s) failed: %#v", helpToolName, tool.verb, result)
		}
		if got := coretool.ResultText(result); got != tool.Description() {
			t.Errorf("%s(%s) = %d B, want the full %s description %d B", helpToolName, tool.verb, len(got), tool.name, len(tool.Description()))
		}
	}
}

// readContractBuildLayeredSnapshot captures the complete SAKER_READ_HELP=layered
// resident surface: the eight short tool descriptions in registration order and
// the local saker_help definition (description plus topic enum). It is separate
// from the full snapshot because the full-mode loader must keep its "full"
// baseline, while layered is now the Saker default and needs its own golden.
func readContractBuildLayeredSnapshot(t *testing.T) readContractLayeredSnapshot {
	t.Helper()
	tools := newToolsForMode(nil, time.Second, readHelpModeLayered)
	byName := make(map[string]coretool.Tool, len(tools))
	for _, tool := range tools {
		byName[tool.Name()] = tool
	}
	if len(byName) != len(readContractToolOrder)+1 {
		t.Fatalf("layered mode registers %d tools, want %d read tools + %s", len(byName), len(readContractToolOrder), helpToolName)
	}
	help, ok := byName[helpToolName]
	if !ok {
		t.Fatalf("layered mode is missing %s", helpToolName)
	}
	helpDefinition := help.Definition()
	if helpDefinition == nil || helpDefinition.InputSchema == nil {
		t.Fatalf("%s has no definition", helpToolName)
	}
	var helpSchema struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(helpDefinition.InputSchema.Data, &helpSchema); err != nil {
		t.Fatalf("decode %s schema: %v", helpToolName, err)
	}
	topics := helpSchema.Properties["topic"].Enum
	if !slices.Equal(topics, readToolTopics) {
		t.Fatalf("%s topic enum = %v, want %v", helpToolName, topics, readToolTopics)
	}
	helpDescription := help.Description()
	helpSHA, helpSize := readContractDescriptionDigest(helpDescription)
	snapshot := readContractLayeredSnapshot{
		Schema: readContractLayeredSchemaTag,
		Mode:   readContractLayeredMode,
		Source: "exts/sakerread SAKER_READ_HELP=layered: eight short resident descriptions + saker_help (help returns the full-mode descriptions)",
		Help: readContractLayeredHelp{
			Name:              helpToolName,
			DescriptionBytes:  helpSize,
			DescriptionSHA256: helpSHA,
			Description:       helpDescription,
			TopicEnum:         slices.Clone(topics),
		},
		Tools: make([]readContractLayeredTool, 0, len(readContractToolOrder)),
	}
	for _, name := range readContractToolOrder {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("layered mode is missing %s", name)
		}
		verb, ok := readContractVerbByTool[name]
		if !ok || verb == "" {
			t.Fatalf("no verb mapping for %s", name)
		}
		description := tool.Description()
		sha, size := readContractDescriptionDigest(description)
		snapshot.Tools = append(snapshot.Tools, readContractLayeredTool{
			Name:              name,
			Verb:              verb,
			DescriptionBytes:  size,
			DescriptionSHA256: sha,
			Description:       description,
		})
		snapshot.ResidentDescriptionBytesTotal += size
	}
	return snapshot
}

func readContractWriteLayeredSnapshot(t *testing.T) {
	t.Helper()
	data, err := json.MarshalIndent(readContractBuildLayeredSnapshot(t), "", "  ")
	if err != nil {
		t.Fatalf("marshal layered snapshot: %v", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(readContractLayeredSnapshotPath), 0o755); err != nil {
		t.Fatalf("create testdata dir: %v", err)
	}
	if err := os.WriteFile(readContractLayeredSnapshotPath, data, 0o644); err != nil {
		t.Fatalf("write layered snapshot: %v", err)
	}
	t.Logf("updated %s (%d bytes)", readContractLayeredSnapshotPath, len(data))
}

// TestReadContractLayeredSnapshotMatchesLayeredTools is the harness-side golden
// for the default Saker layered surface. The full snapshot alone cannot lock
// the short resident descriptions or saker_help; this test fails on any drift
// and refreshes together with the full snapshot via UPDATE_READ_CONTRACT=1.
func TestReadContractLayeredSnapshotMatchesLayeredTools(t *testing.T) {
	got := readContractBuildLayeredSnapshot(t)
	data, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatalf("marshal layered snapshot: %v", err)
	}
	data = append(data, '\n')
	if os.Getenv(readContractUpdateEnv) == "1" {
		readContractWriteLayeredSnapshot(t)
		return
	}
	want, err := os.ReadFile(readContractLayeredSnapshotPath)
	if err != nil {
		t.Fatalf("read layered snapshot: %v (generate it with %s=1 go test ./exts/sakerread -run TestReadContractLayeredSnapshotMatchesLayeredTools -count=1)", err, readContractUpdateEnv)
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("layered read contract differs from %s; refresh with %s=1 go test ./exts/sakerread -run 'TestReadContract(Layered)?SnapshotMatches' -count=1, then update the Saker layered parity guard",
			readContractLayeredSnapshotPath, readContractUpdateEnv)
	}
	t.Logf("layered read contract snapshot: %d tools, %d resident bytes + saker_help %d bytes (%d snapshot bytes)",
		len(got.Tools), got.ResidentDescriptionBytesTotal, got.Help.DescriptionBytes, len(want))
}

// TestReadContractLayeredSnapshotIsSelfConsistent validates the layered golden
// without relying on live constructors, so a hand-edited or stale snapshot
// cannot pass the cross-repo guard with false data.
func TestReadContractLayeredSnapshotIsSelfConsistent(t *testing.T) {
	raw, err := os.ReadFile(readContractLayeredSnapshotPath)
	if err != nil {
		t.Fatalf("read layered snapshot: %v", err)
	}
	var snapshot readContractLayeredSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatalf("decode layered snapshot: %v", err)
	}
	if snapshot.Schema != readContractLayeredSchemaTag {
		t.Fatalf("layered snapshot schema = %q, want %q", snapshot.Schema, readContractLayeredSchemaTag)
	}
	if snapshot.Mode != readContractLayeredMode {
		t.Fatalf("layered snapshot mode = %q, want %q", snapshot.Mode, readContractLayeredMode)
	}
	if len(snapshot.Tools) != len(readContractToolOrder) {
		t.Fatalf("layered snapshot has %d tools, want %d", len(snapshot.Tools), len(readContractToolOrder))
	}
	total := 0
	for i, tool := range snapshot.Tools {
		if tool.Name != readContractToolOrder[i] {
			t.Fatalf("layered snapshot tool %d = %q, want %q", i, tool.Name, readContractToolOrder[i])
		}
		if tool.Verb != readContractVerbByTool[tool.Name] {
			t.Fatalf("layered snapshot %s verb = %q, want %q", tool.Name, tool.Verb, readContractVerbByTool[tool.Name])
		}
		sha, size := readContractDescriptionDigest(tool.Description)
		if tool.DescriptionSHA256 != sha || tool.DescriptionBytes != size {
			t.Errorf("layered snapshot %s description digest/bytes do not match its text (recorded %d B/%s, actual %d B/%s)",
				tool.Name, tool.DescriptionBytes, tool.DescriptionSHA256, size, sha)
		}
		if tool.Description == "" {
			t.Errorf("layered snapshot %s has an empty description", tool.Name)
		}
		total += size
	}
	if snapshot.ResidentDescriptionBytesTotal != total {
		t.Errorf("layered snapshot resident total = %d, want %d from tool texts", snapshot.ResidentDescriptionBytesTotal, total)
	}
	if snapshot.Help.Name != helpToolName {
		t.Errorf("layered snapshot help name = %q, want %q", snapshot.Help.Name, helpToolName)
	}
	if !slices.Equal(snapshot.Help.TopicEnum, readToolTopics) {
		t.Errorf("layered snapshot help topic enum = %v, want %v", snapshot.Help.TopicEnum, readToolTopics)
	}
	helpSHA, helpSize := readContractDescriptionDigest(snapshot.Help.Description)
	if snapshot.Help.DescriptionSHA256 != helpSHA || snapshot.Help.DescriptionBytes != helpSize {
		t.Errorf("layered snapshot help description digest/bytes do not match its text (recorded %d B/%s, actual %d B/%s)",
			snapshot.Help.DescriptionBytes, snapshot.Help.DescriptionSHA256, helpSize, helpSHA)
	}
}
