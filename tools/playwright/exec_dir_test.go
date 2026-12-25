package playwright

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/chainreactors/cyber/core/operation"
	coretool "github.com/chainreactors/cyber/core/tool"
	"github.com/chainreactors/cyber/tools/headless"
	"github.com/chainreactors/cyber/tools/toolargs"
)

// A relative path must follow the invocation's working directory, not the
// command's startup default: Execution.Dir wins, the operation invocation's
// WorkDir is the fallback for per-session workspaces, and the command default
// applies only when both are empty.
func TestResolvePath_WorkDirPrecedence(t *testing.T) {
	baseDir := t.TempDir()
	execDir := t.TempDir()
	invocationDir := t.TempDir()

	cmd := New(baseDir)
	cmd.initSessions()
	rec := &recorder{}
	rec.record(RecordedAction{Action: headless.ActionNavigate, Args: map[string]string{"url": "https://example.com"}})
	cmd.sessions["s1"] = &Session{Name: "s1", rec: rec}

	run := func(ctx context.Context, dir, name string) {
		t.Helper()
		if _, err := cmd.Run(ctx, &coretool.Execution{
			Args:   []string{"record", "s1", "--save", name},
			Dir:    dir,
			Stdout: io.Discard,
			Stderr: io.Discard,
		}); err != nil {
			t.Fatalf("record --save %s (Dir=%q): %v", name, dir, err)
		}
	}
	assertOnly := func(name, wantDir string, otherDirs ...string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(wantDir, name)); err != nil {
			t.Fatalf("expected %s under %s: %v", name, wantDir, err)
		}
		for _, dir := range otherDirs {
			if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
				t.Fatalf("%s unexpectedly present under %s (err=%v)", name, dir, err)
			}
		}
	}

	ctx := operation.ContextWithInvocation(context.Background(), operation.Invocation{WorkDir: invocationDir})

	run(ctx, execDir, "exec-dir.yaml")
	assertOnly("exec-dir.yaml", execDir, invocationDir, baseDir)

	run(ctx, "", "invocation-dir.yaml")
	assertOnly("invocation-dir.yaml", invocationDir, execDir, baseDir)

	run(context.Background(), "", "default-dir.yaml")
	assertOnly("default-dir.yaml", baseDir, execDir, invocationDir)
}

// Every file-producing subcommand family must resolve relative paths against
// the invocation that supplies them, even when the Command's startup workDir
// and other invocations use different directories.
func TestIntegration_ExecutionDirForPerCallOutputs(t *testing.T) {
	skipIfNoBrowser(t)

	srv := newTestServer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Per-call workdir</title></head><body><h1>ok</h1></body></html>`)
	})
	defer srv.Close()

	baseDir := t.TempDir()
	cmd := New(baseDir)
	defer cmd.Close()

	runIn := func(ctx context.Context, dir string, args ...string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		_, err := cmd.Run(ctx, &coretool.Execution{Args: args, Dir: dir, Stdout: &out, Stderr: &out})
		return out.String(), err
	}
	mustRun := func(ctx context.Context, dir string, args ...string) string {
		t.Helper()
		out, err := runIn(ctx, dir, args...)
		if err != nil {
			t.Fatalf("playwright %v (Dir=%s): %v\n%s", args, dir, err, out)
		}
		return out
	}
	requireFile := func(dir, rel string) {
		t.Helper()
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("expected %s under %s: %v", rel, dir, err)
		}
		if info.Size() == 0 {
			t.Fatalf("%s under %s is empty", rel, dir)
		}
	}
	requireAbsent := func(dir, rel string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("%s unexpectedly present under %s (err=%v)", rel, dir, err)
		}
	}
	ctx := context.Background()

	// Stateless screenshot and PDF honor the invocation's Execution.Dir over cmd.workDir.
	shotDir := t.TempDir()
	mustRun(ctx, shotDir, "screenshot", srv.URL, "--output", "shots/page.png")
	requireFile(shotDir, "shots/page.png")
	requireAbsent(baseDir, "shots/page.png")

	pdfDir := t.TempDir()
	mustRun(ctx, pdfDir, "pdf", srv.URL, "--output", "docs/page.pdf")
	requireFile(pdfDir, "docs/page.pdf")
	requireAbsent(baseDir, "docs/page.pdf")

	// open resolves relative save paths against its own Execution.Dir and writes
	// them when the session closes.
	openDir := t.TempDir()
	mustRun(ctx, openDir, "open", srv.URL, "--session", "percall", "--timeout", "10",
		"--save-storage", "state/on-open.json", "--save-har", "state/on-open.har")
	mustRun(ctx, openDir, "localstorage-set", "percall", "k", "state-value-42")

	// A session screenshot uses the screenshot invocation's Execution.Dir.
	sessionShotDir := t.TempDir()
	mustRun(ctx, sessionShotDir, "screenshot", "percall", "--output", "shots/session.png")
	requireFile(sessionShotDir, "shots/session.png")
	requireAbsent(openDir, "shots/session.png")

	// state-save uses its own Execution.Dir, not the directory used to open.
	stateDir := t.TempDir()
	mustRun(ctx, stateDir, "state-save", "percall", "state/state.json")
	requireFile(stateDir, "state/state.json")
	requireAbsent(openDir, "state/state.json")
	requireAbsent(baseDir, "state/state.json")

	// state-load resolves the saved relative path against its Execution.Dir.
	mustRun(ctx, sessionShotDir, "localstorage-clear", "percall")
	mustRun(ctx, stateDir, "state-load", "percall", "state/state.json")
	if out := mustRun(ctx, sessionShotDir, "localstorage-get", "percall", "k"); !strings.Contains(out, "state-value-42") {
		t.Fatalf("state-load did not restore localStorage from Execution.Dir: %s", out)
	}

	// Host-bridge FD rejection must also apply to session state paths.
	if runtime.GOOS != "windows" {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		defer r.Close()
		defer w.Close()
		if err := os.Symlink(fmt.Sprintf("/dev/fd/%d", r.Fd()), filepath.Join(stateDir, "state", "fd-link")); err != nil {
			t.Fatalf("os.Symlink: %v", err)
		}
		guarded := toolargs.WithHostBridge(ctx)
		for _, args := range [][]string{
			{"state-save", "percall", "state/fd-link"},
			{"state-load", "percall", "state/fd-link"},
		} {
			_, err := runIn(guarded, stateDir, args...)
			if err == nil || !strings.Contains(err.Error(), "not forwarded") {
				t.Fatalf("playwright %v err = %v, want unforwarded FD rejection", args, err)
			}
		}
		// A rejected state path must not take the session down.
		mustRun(guarded, stateDir, "state-save", "percall", "state/after-fd-reject.json")
		requireFile(stateDir, "state/after-fd-reject.json")
	}

	// open --load-storage resolves relative paths against the open Execution.Dir.
	mustRun(ctx, stateDir, "open", srv.URL, "--session", "loaded", "--timeout", "10",
		"--load-storage", "state/state.json")
	if out := mustRun(ctx, stateDir, "localstorage-get", "loaded", "k"); !strings.Contains(out, "state-value-42") {
		t.Fatalf("open --load-storage did not read from Execution.Dir: %s", out)
	}

	// close flags resolve against the close invocation's Execution.Dir.
	closeDir := t.TempDir()
	blockedParent := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockedParent, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runIn(ctx, closeDir, "close", "loaded", "--save-storage", filepath.Join(blockedParent, "stor.json")); err == nil {
		t.Fatal("close with unwritable save-storage path succeeded unexpectedly")
	}
	if _, err := cmd.getSession("loaded"); err != nil {
		t.Fatalf("session was removed after save-storage write failure: %v", err)
	}
	mustRun(ctx, closeDir, "close", "loaded",
		"--save-storage", "close/stor.json", "--save-har", "close/traffic.har")
	requireFile(closeDir, "close/stor.json")
	requireFile(closeDir, "close/traffic.har")
	requireAbsent(stateDir, "close/stor.json")
	requireAbsent(baseDir, "close/stor.json")

	// Paths resolved at open are written there on close, not under the close
	// invocation's directory.
	unusedCloseDir := t.TempDir()
	mustRun(ctx, unusedCloseDir, "close", "percall")
	requireFile(openDir, "state/on-open.json")
	requireFile(openDir, "state/on-open.har")
	requireAbsent(unusedCloseDir, "state/on-open.json")
	requireAbsent(baseDir, "state/on-open.json")
	requireAbsent(baseDir, "state/on-open.har")
}
