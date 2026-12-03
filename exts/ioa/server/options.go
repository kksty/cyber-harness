package server

import (
	"fmt"
	"path/filepath"
	"strings"

	cfg "github.com/chainreactors/cyber/pkg/config"
	"net/url"
)

const ConfigKey = "ioa.server"

// DefaultURL is the link-time listen URL. Startup overrides use SetDefaultURL.
var DefaultURL string

// SetDefaultURL replaces the link-time listen URL and returns a restore
// function. Call only during startup, before configuration is resolved.
func SetDefaultURL(url string) func() {
	old := DefaultURL
	DefaultURL = url
	return func() { DefaultURL = old }
}

type Options struct {
	URL   string `long:"ioa-url" config:"url" json:"url" description:"IOA listen URL"`
	Token string `long:"server-token" config:"token" json:"token" description:"Server access key" default-mask:"***"`
	// DB is the standalone server's SQLite file. Empty derives ioa.db in the
	// resolved data directory; ":memory:" keeps the in-memory store.
	DB string `long:"ioa-db" config:"db" json:"db" description:"IOA server database path (default: <data-dir>/ioa.db; :memory: keeps the in-memory store)"`
}

// DatabasePath is the SQLite file the standalone server persists to. The Hub
// derives its browser store from --db; a standalone serve has no --db of its
// own, so it follows the resolved data directory instead. An explicit
// ":memory:" keeps a temporary relay from writing anything to disk.
func (o Options) DatabasePath(dataDir string) string {
	path := strings.TrimSpace(o.DB)
	if path == ":memory:" {
		return ""
	}
	if path != "" {
		return path
	}
	if dir := strings.TrimSpace(dataDir); dir != "" {
		return filepath.Join(dir, "ioa.db")
	}
	return "ioa.db"
}

func Section() cfg.Section {
	return cfg.Section{Key: ConfigKey, New: func() any { return &Options{URL: DefaultURL} }, Secrets: []string{"token"}, Validate: func(v any) error {
		value := v.(*Options)
		if value.URL != "" {
			u, err := url.Parse(value.URL)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
				return fmt.Errorf("invalid listen URL")
			}
		}
		return nil
	}}
}
