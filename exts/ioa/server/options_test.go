package server

import (
	"path/filepath"
	"testing"
)

// The standalone serve must persist by default: a relay that forgets messages
// and cursors on restart is a silent gap for the peers using it. The Hub derives
// its store from --db; serve follows the resolved data directory instead, and an
// explicit path or ":memory:" still wins.
func TestOptionsDatabasePath(t *testing.T) {
	dataDir := t.TempDir()
	explicit := filepath.Join(t.TempDir(), "relay.db")
	cases := []struct {
		name    string
		db      string
		dataDir string
		want    string
	}{
		{"explicit path wins", explicit, dataDir, explicit},
		{"data dir default", "", dataDir, filepath.Join(dataDir, "ioa.db")},
		{"explicit memory", ":memory:", dataDir, ""},
		{"no data dir", "", "", "ioa.db"},
		{"blank explicit values", "  ", "  ", "ioa.db"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Options{DB: tc.db}.DatabasePath(tc.dataDir)
			if got != tc.want {
				t.Fatalf("DatabasePath(%q, %q) = %q, want %q", tc.db, tc.dataDir, got, tc.want)
			}
		})
	}
}
