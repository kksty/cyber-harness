package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/chainreactors/cyber/core/extension"
	"github.com/chainreactors/cyber/core/telemetry"
	ioaserver "github.com/chainreactors/cyber/exts/ioa/server"
	webext "github.com/chainreactors/cyber/exts/web"
	"github.com/chainreactors/cyber/pkg/cli/configuration"
	cfg "github.com/chainreactors/cyber/pkg/config"
	webpkg "github.com/chainreactors/cyber/pkg/web"
	managementapi "github.com/chainreactors/cyber/pkg/web/api"
	webhost "github.com/chainreactors/cyber/pkg/web/host"
	webservice "github.com/chainreactors/cyber/pkg/web/service"
	ioaservice "github.com/chainreactors/cyber/tools/ioa/server"
	webstatic "github.com/chainreactors/cyber/web"
	flags "github.com/jessevdk/go-flags"
)

type options struct {
	MaxScans        int    `long:"max-scans" default:"3" description:"Maximum concurrent remote scans"`
	ScanTimeout     int    `long:"scan-timeout" default:"600" description:"Maximum scan runtime in seconds"`
	Addr            string `long:"addr" default:"127.0.0.1:8080" description:"HTTP listen address"`
	DB              string `long:"db" default:"cyber-harness.db" description:"SQLite database path"`
	IOADB           string `long:"ioa-db" description:"SQLite database for the browser IOA store (default: derived from --db)"`
	Token           string `long:"token" description:"Access key (auto-generated if empty)"`
	cfg.LLMOptions  `group:"Shared model settings"`
	cfg.MiscOptions `group:"Options"`
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "cyber-harness: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	codec := webhost.SharedConfigCodec()
	if handled, err := configuration.Run(ctx, args, configuration.Host{Name: "cyber-harness", Sections: codec.Sections, Out: stdout, Err: stderr}); handled {
		return err
	}
	var opts options
	parser := flags.NewParser(&opts, flags.Default&^flags.PrintErrors)
	parser.Name = "cyber-harness"
	parser.Usage = "[OPTIONS]\n\nProfile-neutral Web Hub. Connect cyber-scan, cyber-audit or custom AOP nodes."
	configuration.RegisterHelp(parser)
	parser.SubcommandsOptional = true
	rest, err := parser.ParseArgs(args)
	if err != nil {
		var flagErr *flags.Error
		if errors.As(err, &flagErr) && flagErr.Type == flags.ErrHelp {
			parser.WriteHelp(stdout)
			return nil
		}
		return err
	}
	if len(rest) != 0 {
		return fmt.Errorf("unexpected arguments: %v", rest)
	}
	if opts.Version {
		_, err := fmt.Fprintf(stdout, "cyber-harness v%s\n", cfg.Version)
		return err
	}
	ioaStore := ioaDatabase(opts.DB, opts.IOADB)
	explicit := cfg.Option{LLMOptions: opts.LLMOptions, MiscOptions: opts.MiscOptions, Sections: codec.Sections}
	cfg.CaptureExplicitFlags(&explicit, parser)
	option := explicit
	if _, err := cfg.ResolveRuntimeConfig(&option); err != nil {
		return err
	}
	if option.Snapshot != nil {
		for _, message := range option.Snapshot.Diagnostics {
			fmt.Fprintln(stderr, message)
		}
	}
	store := &webhost.FileConfigStore{Explicit: opts.ConfigFile, Runtime: &option, Overrides: &explicit, Codec: codec}
	key := opts.Token
	if key == "" {
		key = rand.Text()
	}
	static, err := fs.Sub(webstatic.FS, "static")
	if err != nil {
		return err
	}
	logger := telemetry.GlobalLogger(telemetry.LogConfig{Debug: opts.Debug, Quiet: opts.Quiet, Output: stderr, Color: !opts.NoColor})
	return webhost.Serve(ctx, webhost.Config{
		Addr: opts.Addr, Static: static, Logger: logger,
		Management: webext.Config{
			Product: "cyber-harness", Profiles: []webpkg.Profile{{ID: "cyber-scan", Title: "Cyber Scan"}, {ID: "cyber-audit", Title: "Cyber Audit"}},
			Manifest: []webpkg.Capability{{ID: "ioa", Title: "IOA", APIRoutes: []string{"/ioa/nodes", "/ioa/spaces", "/ioa/messages"}, UIContribs: []string{"ioa-console", "ioa-mentions"}}},
			Database: opts.DB, AccessKey: key, ConfigStore: store,
			ConfigAPI: managementapi.ConfigOptions{Sections: codec.Sections}, RuntimeLLM: store.RuntimeLLM,
			Scans: &webservice.ScanServiceConfig{MaxConcurrent: opts.MaxScans, ScanTimeout: time.Duration(opts.ScanTimeout) * time.Second},
		},
		Extensions: []extension.Extension{ioaserver.NewBrowser(ioaservice.Config{AccessKey: key, Database: ioaStore})},
	})
}

// ioaDatabase resolves the browser IOA store database path. An explicit
// --ioa-db wins. Otherwise a file-backed hub gets an IOA store next to its own
// database: the default cyber-harness.db keeps the historical sibling name
// ioa.db for install compatibility, while every other hub database gets its own
// <stem>.ioa.db so two hubs in the same directory cannot share messages. A
// file: DSN is reduced to its filesystem path before deriving the sibling; an
// in-memory hub keeps its IOA store in memory too.
func ioaDatabase(hubDB, explicit string) string {
	if explicit = strings.TrimSpace(explicit); explicit != "" {
		return explicit
	}
	path, memory := sqliteDatabasePath(hubDB)
	if memory || path == "" {
		return ""
	}
	dir, base := filepath.Split(path)
	if strings.EqualFold(base, "cyber-harness.db") {
		return filepath.Join(dir, "ioa.db")
	}
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem == "" {
		stem = base
	}
	return filepath.Join(dir, stem+".ioa.db")
}

// sqliteDatabasePath reduces a SQLite path or file: DSN to the local file path
// used for sibling derivation. It reports memory=true for :memory: and the
// file::memory:/mode=memory forms, which have no sibling file.
func sqliteDatabasePath(dsn string) (path string, memory bool) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" || dsn == ":memory:" {
		return "", true
	}
	if len(dsn) >= 5 && strings.EqualFold(dsn[:5], "file:") {
		rest := dsn[5:]
		query := ""
		if index := strings.IndexAny(rest, "?#"); index >= 0 {
			query = rest[index:]
			rest = rest[:index]
		}
		rest = strings.TrimPrefix(rest, "//")
		if rest == "" || strings.HasPrefix(rest, ":memory:") {
			return "", true
		}
		if values, err := url.ParseQuery(strings.TrimPrefix(query, "?")); err == nil && strings.EqualFold(values.Get("mode"), "memory") {
			return "", true
		}
		// file:///C:/data/hub.db (a drive letter after the URI slashes) becomes
		// C:/data/hub.db before the platform separator conversion.
		if len(rest) >= 3 && rest[0] == '/' && rest[2] == ':' {
			rest = rest[1:]
		}
		if unescaped, err := url.PathUnescape(rest); err == nil {
			rest = unescaped
		}
		return filepath.FromSlash(rest), false
	}
	return dsn, false
}
