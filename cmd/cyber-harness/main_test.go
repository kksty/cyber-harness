package main

import (
	"path/filepath"
	"strings"
	"testing"

	flags "github.com/jessevdk/go-flags"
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
		{"memory mode dsn", "file:memdb1?mode=memory&cache=shared", ""},
		{"file db", filepath.Join("data", "cyber-harness.db"), filepath.Join("data", "ioa.db")},
		{"relative file db", "cyber-harness.db", "ioa.db"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ioaDatabase(c.db, ""); got != c.want {
				t.Fatalf("ioaDatabase(%q) = %q, want %q", c.db, got, c.want)
			}
		})
	}
}

// Two hubs in one directory used to share the single sibling ioa.db. Only the
// default cyber-harness.db keeps the historical name; any other hub database
// gets its own sibling so restarting one hub cannot expose or overwrite the
// other's IOA messages.
func TestIOADatabaseIsolatesHubsInTheSameDirectory(t *testing.T) {
	dir := t.TempDir()
	a := ioaDatabase(filepath.Join(dir, "hub-a.db"), "")
	b := ioaDatabase(filepath.Join(dir, "hub-b.db"), "")
	if a == b {
		t.Fatalf("two hubs in one directory share %q", a)
	}
	if a != filepath.Join(dir, "hub-a.ioa.db") || b != filepath.Join(dir, "hub-b.ioa.db") {
		t.Fatalf("derived paths = %q and %q, want hub-a.ioa.db and hub-b.ioa.db", a, b)
	}
	defaultHub := ioaDatabase(filepath.Join(dir, "cyber-harness.db"), "")
	if defaultHub != filepath.Join(dir, "ioa.db") {
		t.Fatalf("default hub IOA store = %q, want legacy ioa.db", defaultHub)
	}
	if defaultHub == a || defaultHub == b {
		t.Fatalf("default hub shares its IOA store with a named hub: %q", defaultHub)
	}
	// Restarting the same hub resolves the same file, which is what keeps the
	// messages across a process restart.
	if again := ioaDatabase(filepath.Join(dir, "hub-a.db"), ""); again != a {
		t.Fatalf("restart path = %q, want %q", again, a)
	}
}

// SQLite file: DSNs carry a URI prefix and query parameters. Deriving the
// sibling from the raw DSN silently produced paths like "file:data/ioa.db" or
// put the query into the filename, so the store did not reopen across restarts.
func TestIOADatabaseHandlesFileDSN(t *testing.T) {
	absDir := t.TempDir()
	cases := []struct {
		name string
		dsn  string
		want string
	}{
		{"default absolute hub file dsn", "file:" + filepath.ToSlash(filepath.Join(absDir, "cyber-harness.db")) + "?cache=shared&mode=rwc", filepath.Join(absDir, "ioa.db")},
		{"named absolute hub file dsn", "file:" + filepath.ToSlash(filepath.Join(absDir, "hub-a.db")) + "?cache=shared", filepath.Join(absDir, "hub-a.ioa.db")},
		{"relative file dsn", "file:data/hub-b.db?cache=shared", filepath.Join("data", "hub-b.ioa.db")},
		{"relative default file dsn", "file:data/cyber-harness.db?mode=rwc", filepath.Join("data", "ioa.db")},
		{"uri form", "file:///" + filepath.ToSlash(strings.TrimPrefix(filepath.Join(absDir, "hub-c.db"), string(filepath.Separator))), filepath.Join(absDir, "hub-c.ioa.db")},
		{"escaped space", "file:" + filepath.ToSlash(strings.ReplaceAll(filepath.Join(absDir, "my hub.db"), " ", "%20")) + "?cache=shared", filepath.Join(absDir, "my hub.ioa.db")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ioaDatabase(c.dsn, ""); got != c.want {
				t.Fatalf("ioaDatabase(%q) = %q, want %q", c.dsn, got, c.want)
			}
		})
	}
}

// An explicit --ioa-db wins over both the legacy default and the derived
// per-hub name, so an operator can place the store on another volume.
func TestIOADatabaseUsesExplicitIOADB(t *testing.T) {
	for _, c := range []struct {
		name     string
		hubDB    string
		explicit string
		want     string
	}{
		{"overrides named hub", filepath.Join("data", "hub-a.db"), filepath.Join("state", "ioa.db"), filepath.Join("state", "ioa.db")},
		{"overrides default hub", "cyber-harness.db", "custom.db", "custom.db"},
		{"blank explicit falls back", filepath.Join("data", "hub-a.db"), "   ", filepath.Join("data", "hub-a.ioa.db")},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ioaDatabase(c.hubDB, c.explicit); got != c.want {
				t.Fatalf("ioaDatabase(%q, %q) = %q, want %q", c.hubDB, c.explicit, got, c.want)
			}
		})
	}
}

// The flag must actually be wired into the hub's own option set, not only in
// the helper.
func TestIOADBOptionIsExposed(t *testing.T) {
	var opts options
	parser := flags.NewParser(&opts, flags.Default&^flags.PrintErrors)
	if _, err := parser.ParseArgs([]string{"--ioa-db", filepath.Join("state", "ioa.db")}); err != nil {
		t.Fatalf("parse --ioa-db: %v", err)
	}
	if opts.IOADB != filepath.Join("state", "ioa.db") {
		t.Fatalf("--ioa-db = %q", opts.IOADB)
	}
}
