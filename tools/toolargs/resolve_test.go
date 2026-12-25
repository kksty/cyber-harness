package toolargs

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/chainreactors/cyber/core/operation"
)

func TestResolveRelativePathsRewritesFileFlagValuesOnly(t *testing.T) {
	dir := t.TempDir()
	fileFlags := map[string]bool{"-f": true, "--file": true}
	valueFlags := map[string]bool{"-f": true, "--file": true, "-o": true, "--output": true}
	args := []string{
		"-f", "targets.jsonl",
		"-f=raw/result.jsonl",
		"--output", "jl",
		"--file", "out/result.jsonl",
		"-f", "-",
		"-f", "/dev/stdout",
		"-o", "raw/literal.jsonl",
		"--", "-f", "after-double-dash.jsonl",
	}
	original := append([]string(nil), args...)
	got := ResolveRelativePaths(args, fileFlags, valueFlags, dir)
	want := []string{
		"-f", filepath.Join(dir, "targets.jsonl"),
		"-f=" + filepath.Join(dir, "raw", "result.jsonl"),
		"--output", "jl",
		"--file", filepath.Join(dir, "out", "result.jsonl"),
		"-f", "-",
		"-f", "/dev/stdout",
		"-o", "raw/literal.jsonl",
		"--", "-f", "after-double-dash.jsonl",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolveRelativePaths() = %#v, want %#v", got, want)
	}
	if !reflect.DeepEqual(args, original) {
		t.Fatalf("ResolveRelativePaths mutated its input: %#v", args)
	}
}

func TestResolveRelativePathsSkipsValuesOfOtherValueFlags(t *testing.T) {
	dir := t.TempDir()
	args := []string{"--header", "-f", "-f", "targets.jsonl", "--header=-f", "-f", "other.jsonl"}
	fileFlags := map[string]bool{"-f": true}
	valueFlags := map[string]bool{"-f": true, "--header": true}

	got := ResolveRelativePaths(args, fileFlags, valueFlags, dir)
	want := []string{
		"--header", "-f",
		"-f", filepath.Join(dir, "targets.jsonl"),
		"--header=-f",
		"-f", filepath.Join(dir, "other.jsonl"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolveRelativePaths() = %#v, want %#v", got, want)
	}
}

func TestResolveRelativeExistingPathsKeepsLiteralsMissingAndDirectories(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "custom.txt")
	if err := os.WriteFile(existing, []byte("admin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o755); err != nil {
		t.Fatal(err)
	}
	fileFlags := map[string]bool{"--dict": true}
	valueFlags := map[string]bool{"--dict": true}
	args := []string{
		"--dict", "custom.txt",
		"--dict=missing.txt",
		"--dict", "folder",
		"--dict", "default",
		"--dict", "https://example.test/dict",
		"--dict", "-",
		"--dict", "/dev/fd/812",
	}

	got := ResolveRelativeExistingPaths(args, fileFlags, valueFlags, dir)
	want := []string{
		"--dict", existing,
		"--dict=missing.txt",
		"--dict", "folder",
		"--dict", "default",
		"--dict", "https://example.test/dict",
		"--dict", "-",
		"--dict", "/dev/fd/812",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolveRelativeExistingPaths() = %#v, want %#v", got, want)
	}
}

func TestResolvePathKeepsStreamsAndNullDeviceOutOfWorkDir(t *testing.T) {
	dir := t.TempDir()
	if got := ResolvePath("/dev/null", dir); got != os.DevNull {
		t.Fatalf("ResolvePath(/dev/null) = %q, want %q", got, os.DevNull)
	}
	if got := ResolveExistingPath("/dev/null", dir); got != os.DevNull {
		t.Fatalf("ResolveExistingPath(/dev/null) = %q, want %q", got, os.DevNull)
	}
	for _, value := range []string{"/dev/stdin", "/dev/stdout", "/dev/stderr", "/dev/fd/812", "-", "https://example.test/a", filepath.Join(dir, "absolute.txt")} {
		if got := ResolvePath(value, dir); got != value {
			t.Errorf("ResolvePath(%q) = %q, want unchanged", value, got)
		}
	}
	if got, want := ResolvePath("nested/file.txt", dir), filepath.Join(dir, "nested", "file.txt"); got != want {
		t.Fatalf("ResolvePath(relative) = %q, want %q", got, want)
	}
}

func TestExecutionDirPrefersExecutionThenContextThenFallback(t *testing.T) {
	root := t.TempDir()
	fallback := filepath.Join(root, "fallback")
	base := Base{WorkDir: fallback}
	ctx := operation.ContextWithInvocation(context.Background(), operation.Invocation{WorkDir: filepath.Join(root, "context")})
	executionDir := filepath.Join(root, "execution")

	if got := base.ExecutionDir(ctx, executionDir); got != executionDir {
		t.Fatalf("ExecutionDir(execution) = %q, want %q", got, executionDir)
	}
	if got := base.ExecutionDir(ctx, ""); got != filepath.Join(root, "context") {
		t.Fatalf("ExecutionDir(context) = %q, want %q", got, filepath.Join(root, "context"))
	}
	if got := base.ExecutionDir(context.Background(), ""); got != fallback {
		t.Fatalf("ExecutionDir(fallback) = %q, want %q", got, fallback)
	}
}
