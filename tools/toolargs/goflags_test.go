package toolargs

import (
	"reflect"
	"testing"
)

func TestGoFlagsParserAcceptsSlashDevicePathsAsValues(t *testing.T) {
	var opts struct {
		Output       string   `short:"o" long:"output"`
		Dictionaries []string `long:"dict"`
		Templates    []string `short:"t" long:"templates"`
		ListFile     string   `short:"l" long:"list"`
		Debug        bool     `long:"debug"`
	}
	parser := NewGoFlagsParser("test", &opts)
	args := []string{
		"-o", "/dev/stderr",
		"--dict", "/dev/fd/812",
		"-t", "/dev/fd/813",
		"-l", "-",
		"--debug",
	}
	remaining, err := parser.ParseArgs(args)
	if err != nil {
		t.Fatalf("ParseArgs(%v): %v", args, err)
	}
	if len(remaining) != 0 {
		t.Fatalf("remaining args = %v, want none", remaining)
	}
	if opts.Output != "/dev/stderr" {
		t.Errorf("Output = %q, want /dev/stderr", opts.Output)
	}
	if !reflect.DeepEqual(opts.Dictionaries, []string{"/dev/fd/812"}) {
		t.Errorf("Dictionaries = %#v, want [/dev/fd/812]", opts.Dictionaries)
	}
	if !reflect.DeepEqual(opts.Templates, []string{"/dev/fd/813"}) {
		t.Errorf("Templates = %#v, want [/dev/fd/813]", opts.Templates)
	}
	if opts.ListFile != "-" {
		t.Errorf("ListFile = %q, want -", opts.ListFile)
	}
	if !opts.Debug {
		t.Error("Debug = false, want true")
	}
}

func TestGoFlagsParserKeepsAttachedSlashValues(t *testing.T) {
	var opts struct {
		Output       string   `short:"o" long:"output"`
		Dictionaries []string `long:"dict"`
	}
	parser := NewGoFlagsParser("test", &opts)
	if _, err := parser.ParseArgs([]string{"--output=/dev/stdout", "--dict=/dev/fd/812", "--dict", "/dev/fd/813"}); err != nil {
		t.Fatalf("ParseArgs: %v", err)
	}
	if opts.Output != "/dev/stdout" {
		t.Errorf("Output = %q, want /dev/stdout", opts.Output)
	}
	if want := []string{"/dev/fd/812", "/dev/fd/813"}; !reflect.DeepEqual(opts.Dictionaries, want) {
		t.Errorf("Dictionaries = %#v, want %#v", opts.Dictionaries, want)
	}
}

func TestGoFlagsParserStillRejectsDashOptionAsSeparateValue(t *testing.T) {
	var opts struct {
		Output string `short:"o" long:"output"`
		Debug  bool   `long:"debug"`
	}
	parser := NewGoFlagsParser("test", &opts)
	if _, err := parser.ParseArgs([]string{"-o", "--debug"}); err == nil {
		t.Fatal("ParseArgs(-o --debug) succeeded; option-shaped values must still be rejected")
	}
}
