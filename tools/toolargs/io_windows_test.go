//go:build windows

package toolargs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsPosixDevicePathsAreNotAnchoredUnderWorkDir(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/dev/null", os.DevNull},
		{"/dev/stdout", "/dev/stdout"},
		{"/dev/stderr", "/dev/stderr"},
		{"/dev/fd/812", "/dev/fd/812"},
		{"nested/out.txt", filepath.Join(dir, "nested", "out.txt")},
	} {
		if got := ResolvePath(tc.path, dir); got != tc.want {
			t.Errorf("ResolvePath(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
	if IsStreamInputPath("/dev/fd/812", false) != true {
		t.Fatal("Windows /dev/fd/812 must stay classified as an FD path")
	}
	if IsStreamInputPath("/dev/null", false) {
		t.Fatal("Windows /dev/null must stay usable as a regular input/output path")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("path resolution created workDir entries: %v, %v", entries, err)
	}
}
