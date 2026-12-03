package main

import (
	"path/filepath"
	"testing"
)

// The hub used to build its browser IOA server without a database, so every
// space, message and per-recipient cursor lived in memory and a restart was a
// silent message gap. The wiring must keep a file-backed hub's IOA store next to
// its own database, and an explicitly in-memory hub in memory. This fails on the
// previous constructor for the file-backed cases (Database was always empty).
func TestIOADatabaseFollowsTheHubDatabase(t *testing.T) {
	for _, c := range []struct {
		name string
		db   string
		want string
	}{
		{"empty is memory", "", ""},
		{"explicit memory", ":memory:", ""},
		{"sqlite memory uri", "file::memory:?cache=shared", ""},
		{"file db", filepath.Join("data", "cyber-harness.db"), filepath.Join("data", "ioa.db")},
		{"relative file db", "cyber-harness.db", "ioa.db"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ioaDatabase(c.db); got != c.want {
				t.Fatalf("ioaDatabase(%q) = %q, want %q", c.db, got, c.want)
			}
		})
	}
}