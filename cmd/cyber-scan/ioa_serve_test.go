package main

// A standalone IOA relay is only useful across restarts if it persists. The Hub
// derives its browser store from --db; serve has no --db of its own, so it
// follows the resolved data directory. This test pins that wiring end to end:
// starting the real serve command against a temp data dir must create
// <data-dir>/ioa.db (the previous assembly passed no Database and silently kept
// everything in memory).

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chainreactors/cyber/core/telemetry"
	ioaserver "github.com/chainreactors/cyber/exts/ioa/server"
	hostcli "github.com/chainreactors/cyber/pkg/cli"
	cfg "github.com/chainreactors/cyber/pkg/config"
)

func TestRunIOAServePersistsToTheDataDirectory(t *testing.T) {
	// Pick a free loopback port, then let the command listen on it.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}

	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runIOAServe(ctx, ioaserver.Options{URL: "http://" + addr, Token: "test-key"}, hostcli.Environment{
			Config: &cfg.Option{MiscOptions: cfg.MiscOptions{DataDir: dataDir}},
			Logger: telemetry.NopLogger(),
			Out:    io.Discard,
			Err:    io.Discard,
		})
	}()

	dbPath := filepath.Join(dataDir, "ioa.db")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, statErr := os.Stat(dbPath); statErr == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not create %s", dbPath)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for {
		conn, dialErr := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not listen on %s: %v", addr, dialErr)
		}
		time.Sleep(20 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runIOAServe = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runIOAServe did not stop after cancel")
	}
}
