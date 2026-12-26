package darwinapfs

import (
	"context"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims"
	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims/proctest"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
	vcsgit "github.com/Git-on-my-level/hostctl/internal/vcs/git"
)

// newQuiet is New with a closed-world process table, for tests whose subject
// is not the live process table: the claim scan runs unchanged over a table
// that holds only a process rooted at "/". The live table is exercised by the
// tests that build a real holder (a child's working directory or an open
// descriptor) and assert only that it refuses, which holds on any host.
func newQuiet() *Adapter {
	a := New()
	a.processClaims = procclaims.Scanner{Table: proctest.Quiet()}.Scan
	return a
}

type applyRunnerFunc func(context.Context, string, ...string) (ApplyProbeOutput, error)

func (f applyRunnerFunc) Run(ctx context.Context, name string, args ...string) (ApplyProbeOutput, error) {
	return f(ctx, name, args...)
}

func TestOpenHandleProbeSelectsFileAndDirectoryLsofModes(t *testing.T) {
	var calls [][]string
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(_ context.Context, _ string, args ...string) (ApplyProbeOutput, error) {
		calls = append(calls, append([]string(nil), args...))
		return ApplyProbeOutput{ExitCode: 1}, errors.New("lsof found no matching handles")
	})
	if verdict := a.probeOpenHandlesContext(context.Background(), "/tmp/candidate-file", false); !verdict.Safe {
		t.Fatalf("closed file verdict = %+v", verdict)
	}
	if verdict := a.probeOpenHandlesContext(context.Background(), "/tmp/candidate-dir", true); !verdict.Safe {
		t.Fatalf("closed directory verdict = %+v", verdict)
	}
	if got := strings.Join(calls[0], " "); strings.Contains(got, "+D") || !strings.Contains(got, "-- /tmp/candidate-file") {
		t.Fatalf("regular file lsof args = %q", got)
	}
	if got := strings.Join(calls[1], " "); !strings.Contains(got, "+D /tmp/candidate-dir") {
		t.Fatalf("directory lsof args = %q", got)
	}
}

func TestOpenHandleProbeSkipsRecursiveLsofOnEmptyDirectory(t *testing.T) {
	empty := t.TempDir()
	var calls [][]string
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(_ context.Context, _ string, args ...string) (ApplyProbeOutput, error) {
		calls = append(calls, append([]string(nil), args...))
		return ApplyProbeOutput{ExitCode: 1}, errors.New("lsof found no matching handles")
	})
	if verdict := a.probeOpenHandlesContext(context.Background(), empty, true); !verdict.Safe {
		t.Fatalf("empty directory verdict = %+v", verdict)
	}
	if len(calls) != 1 {
		t.Fatalf("calls=%d", len(calls))
	}
	got := strings.Join(calls[0], " ")
	if strings.Contains(got, "+D") || !strings.Contains(got, "-- "+empty) {
		t.Fatalf("empty directory lsof args = %q", got)
	}
}

func TestLsofDirectoryFlagUsageErrorOnRegularFileIsNeverSafe(t *testing.T) {
	requireDarwinProbeTools(t)
	file := filepath.Join(t.TempDir(), "regular")
	if err := os.WriteFile(file, []byte("closed"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	out, err := (ExecApplyProbeRunner{}).Run(ctx, lsofPath, "-nP", "-F0", "+D", file)
	cancel()
	if err == nil || out.ExitCode != 1 || !strings.Contains(string(out.Stderr), "not a directory") {
		t.Fatalf("lsof +D regular file = exit %d stderr=%q err=%v", out.ExitCode, out.Stderr, err)
	}
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(context.Context, string, ...string) (ApplyProbeOutput, error) {
		return out, err
	})
	if verdict := a.probeOpenHandlesContext(context.Background(), file, false); verdict.Safe || verdict.Code != "open_handle_probe_ambiguous" {
		t.Fatalf("usage error was treated as safe: %+v", verdict)
	}
}

func TestLsofClosedRegularFileAndDirectoryAreBothProvenClear(t *testing.T) {
	requireDarwinProbeTools(t)
	directory := t.TempDir()
	file := filepath.Join(directory, "closed")
	if err := os.WriteFile(file, []byte("closed"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newQuiet()
	if verdict := a.probeOpenHandlesContext(context.Background(), file, false); !verdict.Safe || verdict.Code != "open_handle_probe_clear" {
		t.Fatalf("closed regular file verdict = %+v", verdict)
	}
	if verdict := a.probeOpenHandlesContext(context.Background(), directory, true); !verdict.Safe || verdict.Code != "open_handle_probe_clear" {
		t.Fatalf("closed directory verdict = %+v", verdict)
	}
}

func TestOpenHandleProbeRejectsLiveFileHandle(t *testing.T) {
	requireDarwinProbeTools(t)
	file := filepath.Join(t.TempDir(), "held-open")
	if err := os.WriteFile(file, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	handle, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	verdict := New().probeOpenHandlesContext(context.Background(), file, false)
	if verdict.Safe || verdict.Code != "open_handle_present" {
		t.Fatalf("open file verdict = %+v", verdict)
	}
	verdict = New().probeOpenHandlesContext(context.Background(), filepath.Dir(file), true)
	if verdict.Safe || verdict.Code != "open_handle_present" {
		t.Fatalf("directory subtree with open file verdict = %+v", verdict)
	}
}

func TestOpenHandleProbeFailuresAreClosedAndDistinct(t *testing.T) {
	tests := []struct {
		name string
		run  applyRunnerFunc
		code string
	}{
		{name: "timeout", code: "open_handle_probe_timeout", run: func(ctx context.Context, _ string, _ ...string) (ApplyProbeOutput, error) {
			<-ctx.Done()
			return ApplyProbeOutput{ExitCode: -1}, ctx.Err()
		}},
		{name: "permission", code: "open_handle_probe_permission_denied", run: func(context.Context, string, ...string) (ApplyProbeOutput, error) {
			return ApplyProbeOutput{Stderr: []byte("lsof: permission denied"), ExitCode: 1}, errors.New("exit status 1")
		}},
		{name: "missing", code: "open_handle_tool_missing", run: func(context.Context, string, ...string) (ApplyProbeOutput, error) {
			return ApplyProbeOutput{ExitCode: -1}, exec.ErrNotFound
		}},
		{name: "ambiguous output", code: "open_handle_probe_ambiguous", run: func(context.Context, string, ...string) (ApplyProbeOutput, error) {
			return ApplyProbeOutput{Stdout: []byte("not-lsof-fields"), ExitCode: 0}, nil
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			a := newQuiet()
			a.Timeout = time.Millisecond
			a.ApplyRunner = test.run
			verdict := a.probeOpenHandlesContext(context.Background(), "/tmp/closed", false)
			if verdict.Safe || verdict.Code != test.code {
				t.Fatalf("verdict = %+v, want closed %s", verdict, test.code)
			}
		})
	}
}

func TestApplySafetyRejectsMissingGitAfterClearOpenHandleProbe(t *testing.T) {
	target := filepath.Join(t.TempDir(), "candidate")
	if err := os.WriteFile(target, []byte("closed"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(_ context.Context, name string, _ ...string) (ApplyProbeOutput, error) {
		if name == lsofPath {
			return ApplyProbeOutput{ExitCode: 1}, errors.New("no handles")
		}
		return ApplyProbeOutput{ExitCode: -1}, exec.ErrNotFound
	})
	if verdict := a.ProbeApplySafety(target); verdict.Safe || verdict.Code != "git_tool_missing" {
		t.Fatalf("missing git verdict = %+v", verdict)
	}
}

func TestApplySafetyRejectsTrackedContent(t *testing.T) {
	requireDarwinProbeTools(t)
	repo := newGitProbeFixture(t, "tracked/file.txt", "tracked\n", "")
	gitRun(t, repo, "add", ".gitignore", "tracked/file.txt")
	// This test targets Git's tracked-content gate. External indexers can open
	// a fresh fixture and make the independent handle gate run first.
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(ctx context.Context, name string, args ...string) (ApplyProbeOutput, error) {
		if name == lsofPath {
			return ApplyProbeOutput{ExitCode: 1}, errors.New("fixture has no open handles")
		}
		return (ExecApplyProbeRunner{}).Run(ctx, name, args...)
	})
	verdict := a.ProbeApplySafety(filepath.Join(repo, "tracked"))
	if verdict.Safe || verdict.Code != "tracked_content_present" {
		t.Fatalf("tracked candidate verdict = %+v", verdict)
	}
}

func TestApplySafetyIgnoredAllowlistAndCredentialGates(t *testing.T) {
	requireDarwinProbeTools(t)
	tests := []struct {
		name     string
		ignore   string
		path     string
		content  string
		safe     bool
		wantCode string
	}{
		{name: "generated", ignore: ".build/\n", path: ".build/cache.bin", content: "object code", safe: true},
		{name: "venv", ignore: ".venv/\n", path: ".venv/.gitignore", content: "*", safe: true},
		{name: "unknown", ignore: ".cache/\n", path: ".cache/cache.bin", content: "opaque", wantCode: "ignored_content_not_allowlisted"},
		{name: "credential marker", ignore: ".build/\n", path: ".build/.env", content: "MODE=test", wantCode: "ignored_credential_marker"},
		{name: "cargo target", ignore: "target/\n", path: "target/.rustc_info.json", content: "{}", safe: true},
		{name: "bare venv", ignore: "venv/\n", path: "venv/bin/Activate.ps1", content: "$env:VIRTUAL_ENV = $VenvDir", safe: true},
		{name: "python bytecode cache", ignore: "__pycache__/\n", path: "scripts/__pycache__/policy.cpython-314.pyc", content: "bytecode", safe: true},
		{name: "credential marker in python bytecode cache", ignore: "__pycache__/\n", path: "scripts/__pycache__/.env", content: "MODE=test", wantCode: "ignored_credential_marker"},
		{name: "pytest cache", ignore: ".pytest_cache/\n", path: ".pytest_cache/v/cache/nodeids", content: "[]", safe: true},
		{name: "ruff cache", ignore: ".ruff_cache/\n", path: ".ruff_cache/content.bin", content: "cache", safe: true},
		{name: "Flutter plugin metadata", ignore: ".flutter-plugins-dependencies\n", path: "app/.flutter-plugins-dependencies", content: "{}", safe: true},
		{name: "fast dev stamp", ignore: "fast-dev-bundles/\n", path: ".dev/fast-dev-bundles/app.stamp", content: "built", safe: true},
		{name: "local signing metadata", ignore: "local-signing/\n", path: ".dev/local-signing/app.entitlements", content: "<plist/>", safe: true},
		{name: "Flutter generated registrant", ignore: "GeneratedPluginRegistrant.java\n", path: "app/android/GeneratedPluginRegistrant.java", content: "generated", safe: true},
		// Content that merely looks like a credential no longer refuses a
		// generated tree. Every gate above has already established that this
		// is machine output -- gitignored, no tracked content, an allowlisted
		// artifact name, the matching manifest in its parent -- and a pattern
		// scan over machine output matches compiler-generated headers, minified
		// bundles, and Git's own sample hooks, which is all it ever matched on
		// this fleet. What a person actually leaves behind is caught by name.
		{name: "secret-shaped generated content", ignore: ".build/\n", path: ".build/cache.txt", content: "api_key=1234567890abcdef", safe: true},
		{name: "compiled artifact", ignore: ".build/\n", path: ".build/app.dill", content: "\x00\x01kernel password: hunter2hunter2\x00", safe: true},
		{name: "credential by name", ignore: ".build/\n", path: ".build/id_rsa", content: "anything", wantCode: "ignored_credential_marker"},
		{name: "credential by suffix", ignore: ".build/\n", path: ".build/signing.pem", content: "anything", safe: true},
		{name: "grpc credentials module", ignore: ".build/\n", path: ".build/artifacts/grpc-binary/grpc/src/core/credentials/alts_credentials.h", content: "generated", safe: true},
		{name: "build product client plist", ignore: ".build/\n", path: ".build/GoogleService-Info.plist", content: "public client metadata", safe: true},
		{name: "compiled client configuration", ignore: ".build/\n", path: ".build/debug/Product.app/GoogleService-Info.plist", content: "public client metadata", safe: true},
		{name: "ignored source client configuration", ignore: "GoogleService-Info.plist\n", path: "GoogleService-Info.plist", content: "local source", wantCode: "ignored_credential_marker"},
		{name: "test capture scratch", ignore: "backend/_temp/\n", path: "backend/_temp/161cbc49-d8ec-4fe1-8d70-72cd6cc1ad84_exact.wav", content: "RIFF", safe: true},
		{name: "local harness output", ignore: ".harness/\n", path: "desktop/macos/.harness/run.log", content: "ok", safe: true},
		{name: "generated pr body", ignore: "PR_BODY.md\n", path: "PR_BODY.md", content: "body", safe: true},
		{name: "tool-written local.properties", ignore: "app/android/local.properties\n", path: "app/android/local.properties", content: "## written by Android Studio\nsdk.dir=/sdk\nflutter.sdk=/flutter\n", safe: true},
		{name: "local.properties carrying a key", ignore: "app/android/local.properties\n", path: "app/android/local.properties", content: "sdk.dir=/sdk\nMAPS_API_KEY=abc\n", wantCode: "ignored_content_not_allowlisted"},
		{name: "android signing key.properties", ignore: "app/android/key.properties\n", path: "app/android/key.properties", content: "storePassword=x\n", wantCode: "ignored_credential_marker"},
		{name: "flutter ephemeral", ignore: "app/ios/Flutter/ephemeral/\n", path: "app/ios/Flutter/ephemeral/flutter_lldbinit", content: "generated", safe: true},
		{name: "flutter ephemeral native integration env", ignore: "app/ios/Flutter/ephemeral/\n", path: "app/ios/Flutter/ephemeral/flutter_native_integration.env", content: "FLUTTER_ROOT=/flutter", safe: true},
		{name: "dotted profile env", ignore: ".dev.env\n", path: ".dev.env", content: "API_KEY=x", wantCode: "ignored_credential_marker"},
		{name: "ephemeral outside flutter", ignore: "notes/ephemeral/\n", path: "notes/ephemeral/todo.txt", content: "mine", wantCode: "ignored_content_not_allowlisted"},
		{name: "flutter generated xcconfig", ignore: "app/ios/Flutter/Generated.xcconfig\n", path: "app/ios/Flutter/Generated.xcconfig", content: "FLUTTER_ROOT=/flutter", safe: true},
		{name: "flutter plugin symlink farm", ignore: "app/ios/.symlinks/\n", path: "app/ios/.symlinks/plugins/share_plus/README", content: "plugin", safe: true},
		{name: "typescript build info", ignore: "*.tsbuildinfo\n", path: "web/tsconfig.tsbuildinfo", content: "{}", safe: true},
		{name: "distribution output", ignore: "dist/\n", path: "agent/dist/protocol.js", content: "generated", safe: true},
		{name: "credential inside distribution output", ignore: "dist/\n", path: "agent/dist/.env", content: "TOKEN=x", wantCode: "ignored_credential_marker"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repo := newGitProbeFixture(t, test.path, test.content, test.ignore)
			verdict := newQuiet().ProbeApplySafety(filepath.Join(repo, strings.Split(test.path, "/")[0]))
			if verdict.Safe != test.safe || (!test.safe && verdict.Code != test.wantCode) {
				t.Fatalf("verdict = %+v, want safe=%v code=%s", verdict, test.safe, test.wantCode)
			}
		})
	}
}

func TestParentWalkAllowsIgnoredSymlinks(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, "links"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("toolchain", filepath.Join(repo, "links", "node")); err != nil {
		t.Fatal(err)
	}
	if verdict := probeIgnoredEntry(repo, "links"); !verdict.Safe {
		t.Fatalf("ignored symlink: %+v", verdict)
	}
	if err := os.Symlink("secret", filepath.Join(repo, "links", ".env")); err != nil {
		t.Fatal(err)
	}
	verdict := probeIgnoredEntry(repo, "links")
	if verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("credential symlink: %+v", verdict)
	}
	if err := os.Remove(filepath.Join(repo, "links", ".env")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "links", "notes.txt"), []byte("unique draft"), 0o600); err != nil {
		t.Fatal(err)
	}
	verdict = probeIgnoredEntry(repo, "links")
	if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "notes.txt") {
		t.Fatalf("unique file beside a symlink: %+v", verdict)
	}
}

func TestVersionedVirtualenvToolFiles(t *testing.T) {
	const pyvenv = "home = /python\nimplementation = CPython\nuv = 0.11.13\nversion_info = 3.11.15\ninclude-system-site-packages = false\n"
	writeVenv := func(t *testing.T, root string) {
		t.Helper()
		base := filepath.Join(root, "work", "venv-3.11.15")
		for rel, content := range map[string]string{
			".lock":        "",
			"pyvenv.cfg":   pyvenv,
			".gitignore":   "*",
			"CACHEDIR.TAG": "Signature: 8a477f597d28d172789f06886806bc55",
			"bin/activate": "export VIRTUAL_ENV=venv\n",
		} {
			full := filepath.Join(base, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		lib := filepath.Join(base, "lib", "python3.11", "site-packages")
		if err := os.MkdirAll(lib, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(lib, "pkg.py"), []byte("library\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("python3", filepath.Join(base, "bin", "python")); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("live layout", func(t *testing.T) {
		root := t.TempDir()
		writeVenv(t, root)
		if verdict := probeIgnoredEntry(root, "work"); !verdict.Safe {
			t.Fatalf("versioned virtualenv: %+v", verdict)
		}
		if verdict := probeIgnoredEntry(root, "work/venv-3.11.15/.lock"); !verdict.Safe {
			t.Fatalf("lock file listed alone: %+v", verdict)
		}
	})
	t.Run("secret lock", func(t *testing.T) {
		root := t.TempDir()
		writeVenv(t, root)
		if err := os.WriteFile(filepath.Join(root, "work", "venv-3.11.15", ".lock"), []byte("API_KEY=abc\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		verdict := probeIgnoredEntry(root, "work")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, ".lock") {
			t.Fatalf("secret lock: %+v", verdict)
		}
	})
	t.Run("secret pyvenv key", func(t *testing.T) {
		root := t.TempDir()
		writeVenv(t, root)
		cfg := filepath.Join(root, "work", "venv-3.11.15", "pyvenv.cfg")
		if err := os.WriteFile(cfg, []byte(pyvenv+"API_KEY=abc\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		verdict := probeIgnoredEntry(root, "work")
		if verdict.Safe || (verdict.Code != "ignored_content_not_allowlisted" && verdict.Code != "ignored_credential_marker") {
			t.Fatalf("secret pyvenv: %+v", verdict)
		}
	})
	t.Run("secret bin script", func(t *testing.T) {
		root := t.TempDir()
		writeVenv(t, root)
		if err := os.WriteFile(filepath.Join(root, "work", "venv-3.11.15", "bin", "activate"), []byte("API_KEY=abc\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		verdict := probeIgnoredEntry(root, "work")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "activate") {
			t.Fatalf("secret bin script: %+v", verdict)
		}
	})
	t.Run("unique root file", func(t *testing.T) {
		root := t.TempDir()
		writeVenv(t, root)
		if err := os.WriteFile(filepath.Join(root, "work", "venv-3.11.15", "notes.txt"), []byte("unique draft"), 0o644); err != nil {
			t.Fatal(err)
		}
		verdict := probeIgnoredEntry(root, "work")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "notes.txt") {
			t.Fatalf("unique root file: %+v", verdict)
		}
	})
	t.Run("lookalike directory", func(t *testing.T) {
		root := t.TempDir()
		full := filepath.Join(root, "venv-notes", "notes.txt")
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("unique draft"), 0o644); err != nil {
			t.Fatal(err)
		}
		verdict := probeIgnoredEntry(root, "venv-notes")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("venv-notes: %+v", verdict)
		}
	})
	t.Run("unproven root files", func(t *testing.T) {
		root := t.TempDir()
		base := filepath.Join(root, "work", "venv-3.11.15")
		if err := os.MkdirAll(base, 0o755); err != nil {
			t.Fatal(err)
		}
		for rel, content := range map[string]string{
			".lock":        "",
			".gitignore":   "*",
			"CACHEDIR.TAG": "Signature: 8a477f597d28d172789f06886806bc55",
		} {
			if err := os.WriteFile(filepath.Join(base, rel), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		verdict := probeIgnoredEntry(root, "work")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("unproven versioned virtualenv: %+v", verdict)
		}
	})
	t.Run("unproven lock listed alone", func(t *testing.T) {
		root := t.TempDir()
		full := filepath.Join(root, "work", "venv-3.11.15", ".lock")
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		verdict := probeIgnoredEntry(root, "work/venv-3.11.15/.lock")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("unproven lock: %+v", verdict)
		}
	})
	t.Run("deadline aborts venv admission", func(t *testing.T) {
		root := t.TempDir()
		writeVenv(t, root)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		venv := filepath.Join(root, "work", "venv-3.11.15")
		verdict := admitVersionedVirtualenv(ctx, root, venv, nil)
		if verdict.Safe || verdict.Code != "credential_probe_partial" {
			t.Fatalf("cancelled versioned virtualenv: %+v", verdict)
		}
		verdict = admitVersionedVirtualenvBin(ctx, root, filepath.Join(venv, "bin"))
		if verdict.Safe || verdict.Code != "credential_probe_partial" {
			t.Fatalf("cancelled versioned virtualenv bin: %+v", verdict)
		}
	})
	t.Run("lib without pyvenv proof", func(t *testing.T) {
		root := t.TempDir()
		full := filepath.Join(root, "venv-3.11.15", "lib", "pkg.py")
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("library\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		verdict := probeIgnoredEntry(root, "venv-3.11.15")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("unproven lib: %+v", verdict)
		}
	})
	t.Run("credential marker", func(t *testing.T) {
		root := t.TempDir()
		writeVenv(t, root)
		if err := os.WriteFile(filepath.Join(root, "work", "venv-3.11.15", "lib", ".env"), []byte("TOKEN=x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		verdict := probeIgnoredEntry(root, "work")
		if verdict.Safe || verdict.Code != "ignored_credential_marker" {
			t.Fatalf("lib dotenv: %+v", verdict)
		}
	})
	t.Run("git ignored listing", func(t *testing.T) {
		requireDarwinProbeTools(t)
		repo := newGitProbeFixture(t, "work/keep.txt", "x", "work/\n")
		if err := os.Remove(filepath.Join(repo, "work", "keep.txt")); err != nil {
			t.Fatal(err)
		}
		writeVenv(t, repo)
		verdict := newQuiet().ProbeApplySafety(filepath.Join(repo, "work"))
		if !verdict.Safe {
			t.Fatalf("git listing: %+v", verdict)
		}
	})
	t.Run("oversized lock", func(t *testing.T) {
		root := t.TempDir()
		writeVenv(t, root)
		lock := filepath.Join(root, "work", "venv-3.11.15", ".lock")
		f, err := os.OpenFile(lock, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(8 << 10); err != nil {
			t.Fatal(err)
		}
		f.Close()
		verdict := probeIgnoredEntry(root, "work")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("oversized lock: %+v", verdict)
		}
	})
}

func TestVendoredActionlintAndStagedNode(t *testing.T) {
	macho := []byte{0xcf, 0xfa, 0xed, 0xfe, 0, 0, 0, 0}
	fat := []byte{0xca, 0xfe, 0xba, 0xbe, 0, 0, 0, 1}
	write := func(t *testing.T, rel string, content []byte) string {
		t.Helper()
		root := t.TempDir()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, content, 0o755); err != nil {
			t.Fatal(err)
		}
		return root
	}
	t.Run("actionlint binary", func(t *testing.T) {
		root := write(t, ".bin/actionlint", macho)
		if verdict := probeIgnoredEntry(root, ".bin"); !verdict.Safe {
			t.Fatalf("actionlint: %+v", verdict)
		}
	})
	t.Run("actionlint secret text", func(t *testing.T) {
		root := write(t, ".bin/actionlint", []byte("API_KEY=abc\n"))
		verdict := probeIgnoredEntry(root, ".bin")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("secret actionlint: %+v", verdict)
		}
	})
	t.Run("other file under dot-bin", func(t *testing.T) {
		root := write(t, ".bin/notes.txt", []byte("unique draft"))
		verdict := probeIgnoredEntry(root, ".bin")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "notes.txt") {
			t.Fatalf("notes under .bin: %+v", verdict)
		}
	})
	t.Run("actionlint outside dot-bin", func(t *testing.T) {
		root := write(t, "tools/actionlint", macho)
		verdict := probeIgnoredEntry(root, "tools")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("actionlint outside .bin: %+v", verdict)
		}
	})
	t.Run("unreadable actionlint", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores mode bits")
		}
		root := write(t, ".bin/actionlint", macho)
		full := filepath.Join(root, ".bin", "actionlint")
		if err := os.Chmod(full, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(full, 0o644) })
		if generatedToolArtifact(full) {
			t.Fatal("unreadable actionlint was admitted")
		}
	})
	t.Run("oversized actionlint", func(t *testing.T) {
		root := write(t, ".bin/actionlint", macho)
		full := filepath.Join(root, ".bin", "actionlint")
		f, err := os.OpenFile(full, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(64<<20 + 1); err != nil {
			t.Fatal(err)
		}
		f.Close()
		if generatedToolArtifact(full) {
			t.Fatal("oversized actionlint was admitted")
		}
		verdict := probeIgnoredEntry(root, ".bin")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("oversized actionlint walk: %+v", verdict)
		}
	})
	t.Run("resource node binary", func(t *testing.T) {
		root := write(t, "desktop/macos/Desktop/Sources/Resources/node", fat)
		if verdict := probeIgnoredEntry(root, "desktop"); !verdict.Safe {
			t.Fatalf("node: %+v", verdict)
		}
	})
	t.Run("resource node secret text", func(t *testing.T) {
		root := write(t, "desktop/macos/Desktop/Sources/Resources/node", []byte("API_KEY=abc\n"))
		verdict := probeIgnoredEntry(root, "desktop")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "node") {
			t.Fatalf("secret node: %+v", verdict)
		}
	})
	t.Run("other resource file", func(t *testing.T) {
		root := write(t, "desktop/macos/Desktop/Sources/Resources/readme.txt", []byte("unique draft"))
		verdict := probeIgnoredEntry(root, "desktop")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("readme: %+v", verdict)
		}
	})
	t.Run("node outside resources", func(t *testing.T) {
		root := write(t, "tools/node", fat)
		verdict := probeIgnoredEntry(root, "tools")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("node outside Resources: %+v", verdict)
		}
	})
	t.Run("resource node symlink", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "Desktop", "Sources", "Resources")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/opt/homebrew/bin/node", filepath.Join(dir, "node")); err != nil {
			t.Fatal(err)
		}
		if verdict := probeIgnoredEntry(root, "Desktop"); !verdict.Safe {
			t.Fatalf("node symlink: %+v", verdict)
		}
	})
	t.Run("oversized node", func(t *testing.T) {
		root := write(t, "Desktop/Sources/Resources/node", fat)
		full := filepath.Join(root, "Desktop", "Sources", "Resources", "node")
		f, err := os.OpenFile(full, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(256<<20 + 1); err != nil {
			t.Fatal(err)
		}
		f.Close()
		if generatedToolArtifact(full) {
			t.Fatal("oversized node was admitted")
		}
	})
	t.Run("git listing", func(t *testing.T) {
		requireDarwinProbeTools(t)
		repo := newGitProbeFixture(t, ".bin/actionlint", string(macho), ".bin/\nDesktop/Sources/Resources/node\n")
		node := filepath.Join(repo, "Desktop", "Sources", "Resources", "node")
		if err := os.MkdirAll(filepath.Dir(node), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(node, fat, 0o755); err != nil {
			t.Fatal(err)
		}
		if verdict := newQuiet().ProbeApplySafety(filepath.Join(repo, ".bin")); !verdict.Safe {
			t.Fatalf("git actionlint: %+v", verdict)
		}
		if verdict := newQuiet().ProbeApplySafety(filepath.Join(repo, "Desktop")); !verdict.Safe {
			t.Fatalf("git node: %+v", verdict)
		}
	})
}

// testcertHeader is the key header Go's testcert literals carry into build
// cache objects. It is assembled so the repository's credential scan, which
// matches the header on one line, does not flag these fixtures.
const testcertHeader = "-----BEGIN RSA " + "PRIVATE KEY-----"

func TestDotTmpScratchAndBuiltHostctl(t *testing.T) {
	macho := []byte{0xcf, 0xfa, 0xed, 0xfe, 0, 0, 0, 0}
	write := func(t *testing.T, root, rel string, content []byte) string {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, content, 0o644); err != nil {
			t.Fatal(err)
		}
		return full
	}
	t.Run("live dot-tmp scratch", func(t *testing.T) {
		root := t.TempDir()
		// Filenames from the 2026-10-13 withheld probes. review-err.txt is empty
		// on the live trees; the others are short runner logs and notes.
		for rel, content := range map[string]string{
			".tmp/review-err.txt":                   "",
			".tmp/pr223-core-contract-gen-7.log":    "./scripts/contract-gen\n",
			".tmp/rereview-out.md":                  "# rereview\n",
			".tmp/cursor-runner-task-6.md":          "# task\n",
			".tmp/s7-inbox-approve-probe.mjs":       "export {}\n",
			".tmp/hosted-smoke/run.CIhVIS/core.log": "anx-core listening\n",
		} {
			write(t, root, rel, []byte(content))
		}
		if verdict := probeIgnoredEntry(root, ".tmp"); !verdict.Safe {
			t.Fatalf("dot-tmp scratch: %+v", verdict)
		}
	})
	t.Run("secret dot-tmp text", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, ".tmp/creds.txt", []byte("API_KEY=abc\n"))
		verdict := probeIgnoredEntry(root, ".tmp")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "creds.txt") {
			t.Fatalf("secret dot-tmp: %+v", verdict)
		}
	})
	t.Run("dot-tmp credential name", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, ".tmp/.env", []byte("MODE=test\n"))
		verdict := probeIgnoredEntry(root, ".tmp")
		if verdict.Safe || verdict.Code != "ignored_credential_marker" {
			t.Fatalf("dot-tmp .env: %+v", verdict)
		}
	})
	t.Run("oversized dot-tmp", func(t *testing.T) {
		root := t.TempDir()
		full := write(t, root, ".tmp/huge.bin", []byte("x"))
		f, err := os.OpenFile(full, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(8<<20 + 1); err != nil {
			t.Fatal(err)
		}
		f.Close()
		if generatedToolArtifact(full) {
			t.Fatal("oversized dot-tmp file was admitted")
		}
		verdict := probeIgnoredEntry(root, ".tmp")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "huge.bin") {
			t.Fatalf("oversized dot-tmp walk: %+v", verdict)
		}
	})
	t.Run("dot-tmp symlink", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, ".tmp")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/etc/hosts", filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		verdict := probeIgnoredEntry(root, ".tmp")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "link") {
			t.Fatalf("dot-tmp symlink: %+v", verdict)
		}
	})
	t.Run("dot-tmp fifo", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, ".tmp")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
			t.Fatal(err)
		}
		verdict := probeIgnoredEntry(root, ".tmp")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "pipe") {
			t.Fatalf("dot-tmp fifo: %+v", verdict)
		}
	})
	t.Run("unreadable dot-tmp", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores mode bits")
		}
		root := t.TempDir()
		full := write(t, root, ".tmp/notes.txt", []byte("scratch\n"))
		if err := os.Chmod(full, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(full, 0o644) })
		if generatedToolArtifact(full) {
			t.Fatal("unreadable dot-tmp file was admitted")
		}
	})
	t.Run("file named dot-tmp", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, ".tmp", []byte("scratch\n"))
		verdict := probeIgnoredEntry(root, ".tmp")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("file named .tmp: %+v", verdict)
		}
	})
	t.Run("root hostctl binary", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "hostctl", macho)
		if verdict := probeIgnoredEntry(root, "hostctl"); !verdict.Safe {
			t.Fatalf("root hostctl: %+v", verdict)
		}
	})
	t.Run("nested hostctl binary", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "out/hostctl", macho)
		if verdict := probeIgnoredEntry(root, "out"); !verdict.Safe {
			t.Fatalf("nested hostctl: %+v", verdict)
		}
	})
	t.Run("other root binary", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "server", macho)
		verdict := probeIgnoredEntry(root, "server")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "server") {
			t.Fatalf("server binary: %+v", verdict)
		}
	})
	t.Run("hostctl secret text", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "hostctl", []byte("API_KEY=abc\n"))
		verdict := probeIgnoredEntry(root, "hostctl")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "hostctl") {
			t.Fatalf("secret hostctl text: %+v", verdict)
		}
	})
	t.Run("undersized hostctl", func(t *testing.T) {
		root := t.TempDir()
		full := write(t, root, "hostctl", macho[:3])
		if generatedToolArtifact(full) {
			t.Fatal("short hostctl was admitted")
		}
	})
	t.Run("oversized hostctl", func(t *testing.T) {
		root := t.TempDir()
		full := write(t, root, "hostctl", macho)
		f, err := os.OpenFile(full, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(128<<20 + 1); err != nil {
			t.Fatal(err)
		}
		f.Close()
		if generatedToolArtifact(full) {
			t.Fatal("oversized hostctl was admitted")
		}
	})
	t.Run("dot-tmp macho smoke binary", func(t *testing.T) {
		root := t.TempDir()
		full := write(t, root, ".tmp/hosted-smoke/run.CIhVIS/anx-core", macho)
		if err := os.Truncate(full, 14<<20); err != nil {
			t.Fatal(err)
		}
		if !generatedToolArtifact(full) {
			t.Fatal("dot-tmp smoke Mach-O was refused")
		}
		other := write(t, root, ".tmp/e2e-smoke/anx", macho)
		if err := os.Truncate(other, 20<<20); err != nil {
			t.Fatal(err)
		}
		if !generatedToolArtifact(other) {
			t.Fatal("dot-tmp e2e Mach-O was refused")
		}
	})
	t.Run("dot-tmp go build cache object with testcert literal", func(t *testing.T) {
		root := t.TempDir()
		obj := []byte("v1\nb7e0e57f8b6fca5e04a1a5c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2\n512\n\n\x00binary action payload with " + testcertHeader + " test fixture bytes\n")
		full := write(t, root, ".tmp/gocache/ab/cdef1234", obj)
		if !generatedToolArtifact(full) {
			t.Fatal("go build cache object with testcert literal was refused")
		}
	})
	t.Run("secret text that only claims the cache format", func(t *testing.T) {
		root := t.TempDir()
		full := write(t, root, ".tmp/fake-cache", []byte("v1\nTOKEN\n\nAPI_KEY=real-secret-value\n"))
		if generatedToolArtifact(full) {
			t.Fatal("secret text posing as a cache object was admitted")
		}
	})
	t.Run("oversized dot-tmp macho", func(t *testing.T) {
		root := t.TempDir()
		full := write(t, root, ".tmp/big-binary", macho)
		f, err := os.OpenFile(full, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(128<<20 + 1); err != nil {
			t.Fatal(err)
		}
		f.Close()
		if generatedToolArtifact(full) {
			t.Fatal("oversized dot-tmp Mach-O was admitted")
		}
	})
	t.Run("dot-tmp go package archive", func(t *testing.T) {
		root := t.TempDir()
		archive := []byte("!<arch>\n__.PKGDEF       0           0     0     644     4096      `\n" + testcertHeader + "\n")
		full := write(t, root, ".tmp/gocache/61/6194c212c1c4d4afc65b34e64d09fbea3711829958238a0ae65a4f0051e97f63-d", archive)
		if !generatedToolArtifact(full) {
			t.Fatal("go package archive with testcert literal was refused")
		}
	})
	t.Run("dot-tmp arbitrary ar archive without pkgdef", func(t *testing.T) {
		root := t.TempDir()
		archive := []byte("!<arch>\nsecret.txt      0           0     0     644     32        `\nAPI_KEY=abc\n")
		full := write(t, root, ".tmp/mystery.a", archive)
		if generatedToolArtifact(full) {
			t.Fatal("non-pkgdef ar archive was admitted")
		}
	})
}

func TestGeneratedDartUvLockAndEggInfo(t *testing.T) {
	const dartLive = "// GENERATED CODE - DO NOT MODIFY BY HAND\n" +
		"part of 'dev_env.dart';\n" +
		"final class DevEnv {\n" +
		"  static final String? apiKey = null;\n" +
		"  static final String? apiSecret = null;\n" +
		"  static final String? secretKey = null;\n" +
		"  static final String? x = null;\n" +
		"}\n"
	const uvLive = "version = 1\nrevision = 3\nrequires-python = \">=3.11\"\n"
	const pkgLive = "Metadata-Version: 2.1\nName: omi_cli\nVersion: 0.0.0\n"
	write := func(t *testing.T, root, rel string, content []byte) string {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, content, 0o644); err != nil {
			t.Fatal(err)
		}
		return full
	}
	t.Run("generated dart", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "app/lib/env/dev_env.g.dart", []byte(dartLive))
		if verdict := probeIgnoredEntry(root, "app"); !verdict.Safe {
			t.Fatalf("generated dart: %+v", verdict)
		}
	})
	t.Run("dart without banner", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "app/lib/env/hand.g.dart", []byte("part of 'dev_env.dart';\nstatic final String? x = null;\n"))
		verdict := probeIgnoredEntry(root, "app")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "hand.g.dart") {
			t.Fatalf("hand-written dart: %+v", verdict)
		}
	})
	t.Run("dart banner past 2 KiB", func(t *testing.T) {
		root := t.TempDir()
		body := strings.Repeat(" ", 2<<10) + "// GENERATED CODE - DO NOT MODIFY BY HAND\npart of 'dev_env.dart';\n"
		full := write(t, root, "app/lib/env/late.g.dart", []byte(body))
		if generatedToolArtifact(full) {
			t.Fatal("dart banner past 2 KiB was admitted")
		}
	})
	t.Run("dart with quoted api key", func(t *testing.T) {
		for _, field := range []string{"apiKey", "apiSecret", "secretKey"} {
			for _, value := range []string{`"sk-real"`, `'sk-real'`} {
				root := t.TempDir()
				body := "// GENERATED CODE - DO NOT MODIFY BY HAND\npart of 'dev_env.dart';\nstatic final String? " + field + " = " + value + ";\n"
				write(t, root, "app/lib/env/dev_env.g.dart", []byte(body))
				verdict := probeIgnoredEntry(root, "app")
				if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "dev_env.g.dart") {
					t.Fatalf("dart %s %s: %+v", field, value, verdict)
				}
			}
		}
	})
	t.Run("uv lock header", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "backend/uv.lock", []byte(uvLive))
		if verdict := probeIgnoredEntry(root, "backend"); !verdict.Safe {
			t.Fatalf("uv.lock: %+v", verdict)
		}
	})
	t.Run("uv lock with marker arrays", func(t *testing.T) {
		root := t.TempDir()
		body := uvLive +
			"resolution-markers = [\n    \"python_full_version >= '3.13'\",\n    \"python_full_version < '3.13'\",\n]\n" +
			"supported-markers = [\n    \"sys_platform == 'darwin'\",\n]\n" +
			"required-markers = [\n    \"sys_platform == 'linux'\",\n]\n" +
			"conflicts = [\n    [\n        { extra = \"foo\" },\n        { extra = \"bar\" },\n    ],\n]\n" +
			"\n[[package]]\nname = \"demo\"\n"
		write(t, root, "backend/uv.lock", []byte(body))
		if verdict := probeIgnoredEntry(root, "backend"); !verdict.Safe {
			t.Fatalf("uv.lock with marker arrays: %+v", verdict)
		}
	})
	t.Run("uv lock with secret", func(t *testing.T) {
		for _, assign := range []string{
			"api_key = \"sk-real\"\n",
			"apiSecret = \"sk-real\"\n",
			"secretKey = \"sk-real\"\n",
		} {
			root := t.TempDir()
			write(t, root, "backend/uv.lock", []byte(uvLive+assign))
			verdict := probeIgnoredEntry(root, "backend")
			if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "uv.lock") {
				t.Fatalf("secret uv.lock %q: %+v", assign, verdict)
			}
		}
	})
	t.Run("uv lock missing requires-python", func(t *testing.T) {
		root := t.TempDir()
		full := write(t, root, "backend/uv.lock", []byte("version = 1\nrevision = 3\n"))
		if generatedToolArtifact(full) {
			t.Fatal("uv.lock without requires-python was admitted")
		}
	})
	t.Run("uv lock header past 64 KiB", func(t *testing.T) {
		root := t.TempDir()
		body := strings.Repeat("\n", 64<<10) + uvLive
		full := write(t, root, "backend/uv.lock", []byte(body))
		if generatedToolArtifact(full) {
			t.Fatal("uv.lock header past 64 KiB was admitted")
		}
	})
	t.Run("egg-info pkg-info", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "sdks/python-cli/omi_cli.egg-info/PKG-INFO", []byte(pkgLive))
		if verdict := probeIgnoredEntry(root, "sdks"); !verdict.Safe {
			t.Fatalf("PKG-INFO: %+v", verdict)
		}
	})
	t.Run("pkg-info without leading marker", func(t *testing.T) {
		root := t.TempDir()
		full := write(t, root, "sdks/omi_cli.egg-info/PKG-INFO", []byte("Name: omi_cli\nMetadata-Version: 2.1\n"))
		if generatedToolArtifact(full) {
			t.Fatal("PKG-INFO without a leading marker was admitted")
		}
	})
	t.Run("pkg-info outside egg-info", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "sdks/python-cli/PKG-INFO", []byte(pkgLive))
		verdict := probeIgnoredEntry(root, "sdks")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "PKG-INFO") {
			t.Fatalf("PKG-INFO outside egg-info: %+v", verdict)
		}
	})
	t.Run("pkg-info in bare egg-info dir", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "sdks/egg-info/PKG-INFO", []byte(pkgLive))
		verdict := probeIgnoredEntry(root, "sdks")
		if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
			t.Fatalf("bare egg-info: %+v", verdict)
		}
	})
	t.Run("pkg-info with secret", func(t *testing.T) {
		for _, assign := range []string{
			"api_key=sk-real\n",
			"apiSecret = \"sk-real\"\n",
			"secretKey = \"sk-real\"\n",
		} {
			root := t.TempDir()
			write(t, root, "sdks/python-cli/omi_cli.egg-info/PKG-INFO", []byte(pkgLive+assign))
			verdict := probeIgnoredEntry(root, "sdks")
			if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" || !strings.Contains(verdict.Detail, "PKG-INFO") {
				t.Fatalf("secret PKG-INFO %q: %+v", assign, verdict)
			}
		}
	})
	t.Run("credential marker still precedes dart allowance", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "app/lib/env/dev_env.g.dart", []byte(dartLive))
		write(t, root, "app/lib/env/.dev.env", []byte("MODE=test\n"))
		verdict := probeIgnoredEntry(root, "app")
		if verdict.Safe || verdict.Code != "ignored_credential_marker" || !strings.Contains(verdict.Detail, ".dev.env") {
			t.Fatalf("dev.env beside generated dart: %+v", verdict)
		}
	})
	t.Run("oversized", func(t *testing.T) {
		cases := []struct {
			rel  string
			size int64
			body string
		}{
			{"app/dev_env.g.dart", 4<<20 + 1, dartLive},
			{"backend/uv.lock", 16<<20 + 1, uvLive},
			{"sdks/omi_cli.egg-info/PKG-INFO", 4<<20 + 1, pkgLive},
		}
		for _, tc := range cases {
			root := t.TempDir()
			full := write(t, root, tc.rel, []byte(tc.body))
			f, err := os.OpenFile(full, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Truncate(tc.size); err != nil {
				f.Close()
				t.Fatal(err)
			}
			f.Close()
			if generatedToolArtifact(full) {
				t.Fatalf("oversized %s was admitted", tc.rel)
			}
			parent := filepath.ToSlash(filepath.Dir(tc.rel))
			verdict := probeIgnoredEntry(root, parent)
			if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
				t.Fatalf("oversized %s walk: %+v", tc.rel, verdict)
			}
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores mode bits")
		}
		root := t.TempDir()
		for _, rel := range []string{
			"app/dev_env.g.dart",
			"backend/uv.lock",
			"sdks/omi_cli.egg-info/PKG-INFO",
		} {
			body := dartLive
			switch {
			case strings.HasSuffix(rel, "uv.lock"):
				body = uvLive
			case strings.HasSuffix(rel, "PKG-INFO"):
				body = pkgLive
			}
			full := write(t, root, rel, []byte(body))
			if err := os.Chmod(full, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(full, 0o644) })
			if generatedToolArtifact(full) {
				t.Fatalf("unreadable %s was admitted", rel)
			}
		}
	})
}

func TestAnxImportInventoryStaysVetoed(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "cli", "internal", "app", ".anx-import", "input")
	if err := os.MkdirAll(filepath.Join(dir, "text-cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	inventory := "{\"source_id\":\"src_000001\",\"preview\":\"# Note\\n\\nImported content.\\n\"}\n"
	if err := os.WriteFile(filepath.Join(dir, "inventory.jsonl"), []byte(inventory), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "text-cache", "src_000001.txt"), []byte("# Note\n\nImported content.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	verdict := probeIgnoredEntry(root, "cli")
	if verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
		t.Fatalf("import inventory must stay vetoed: %+v", verdict)
	}
}

func TestWorktreeApplySafetyRequiresLiveCleanRegisteredRemoteContainedState(t *testing.T) {
	requireDarwinProbeTools(t)
	worktree := newLinkedWorktreeProbeFixture(t)
	if verdict := newQuiet().ProbeWorktreeApplySafety(worktree, "origin"); !verdict.Safe || verdict.Code != "worktree_apply_safety_complete" {
		t.Fatalf("safe linked worktree verdict = %+v", verdict)
	}

	untracked := filepath.Join(worktree, "untracked.txt")
	if err := os.WriteFile(untracked, []byte("unique"), 0o600); err != nil {
		t.Fatal(err)
	}
	if verdict := newQuiet().ProbeWorktreeApplySafety(worktree, "origin"); verdict.Safe || verdict.Code != "worktree_not_clean" {
		t.Fatalf("untracked linked worktree verdict = %+v", verdict)
	}
}

func TestJudgedWorktreeApplySafetyRetainsUniqueIgnoredDraftsAndCredentials(t *testing.T) {
	requireDarwinProbeTools(t)
	worktree := newLinkedWorktreeProbeFixture(t)
	if err := os.WriteFile(filepath.Join(worktree, ".gitignore"), []byte(".issue-drafts/\n.env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, worktree, "add", ".gitignore")
	gitRun(t, worktree, "commit", "-qm", "ignore drafts")
	if err := os.Mkdir(filepath.Join(worktree, ".issue-drafts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".issue-drafts", "pr.md"), []byte("draft"), 0o600); err != nil {
		t.Fatal(err)
	}
	if verdict := newQuiet().ProbeWorktreeApplySafety(worktree, "origin"); verdict.Safe {
		t.Fatalf("mechanical probe should still refuse this leftover: %+v", verdict)
	}
	if verdict := newQuiet().ProbeJudgedWorktreeApplySafety(worktree); verdict.Safe || verdict.Code != "ignored_content_not_allowlisted" {
		t.Fatalf("judged probe waived unique ignored drafts: %+v", verdict)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".env"), []byte("TOKEN=x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if verdict := newQuiet().ProbeJudgedWorktreeApplySafety(worktree); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("judged probe dropped credential gate: %+v", verdict)
	}
}

func TestWorktreeApplySafetyRefusesContentPatchSalvageCannotPreserve(t *testing.T) {
	requireDarwinProbeTools(t)
	for _, state := range []string{"assume-unchanged", "skip-worktree", "tracked-filter", "staged-and-unstaged", "working-matches-head"} {
		t.Run(state, func(t *testing.T) {
			worktree := newLinkedWorktreeProbeFixture(t)
			tracked := filepath.Join(worktree, "tracked.txt")
			original, err := os.ReadFile(tracked)
			if err != nil {
				t.Fatal(err)
			}
			switch state {
			case "assume-unchanged", "skip-worktree":
				gitRun(t, worktree, "update-index", "--"+state, "tracked.txt")
			case "tracked-filter":
				if err := os.WriteFile(filepath.Join(worktree, ".gitattributes"), []byte("tracked.txt filter=discard\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				gitRun(t, worktree, "config", "filter.discard.clean", "/usr/bin/true")
			case "staged-and-unstaged", "working-matches-head":
				if err := os.WriteFile(tracked, []byte("staged A\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				gitRun(t, worktree, "add", "tracked.txt")
			}
			content := []byte("unique unstaged B\n")
			if state == "working-matches-head" {
				content = original
			}
			if err := os.WriteFile(tracked, content, 0o600); err != nil {
				t.Fatal(err)
			}
			for _, judged := range []bool{false, true} {
				verdict := newQuiet().probeWorktreeSafety(context.Background(), worktree, "origin", judged)
				if verdict.Safe || verdict.Code != "worktree_patch_not_preservable" {
					t.Fatalf("judged=%v: unsupported content admitted: %+v", judged, verdict)
				}
			}
		})
	}
}

func TestWorktreeApplySafetyChecksAdministrativeDirectoryHandles(t *testing.T) {
	requireDarwinProbeTools(t)
	worktree := newLinkedWorktreeProbeFixture(t)
	registration, answer := vcsgit.RegisteredContext(context.Background(), worktree)
	if answer.Verdict != vcsgit.Yes {
		t.Fatalf("registration = %+v", answer)
	}
	handle, err := os.Open(filepath.Join(registration.AdminDir, "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	if verdict := newQuiet().ProbeWorktreeApplySafety(worktree, "origin"); verdict.Safe || verdict.Code != "worktree_admin_open_handle_present" {
		t.Fatalf("administrative handle verdict = %+v", verdict)
	}
}

func TestWorktreeApplySafetyRefusesOrdinaryDirectory(t *testing.T) {
	requireDarwinProbeTools(t)
	if verdict := newQuiet().ProbeWorktreeApplySafety(t.TempDir(), "origin"); verdict.Safe || verdict.Code != "worktree_not_registered" {
		t.Fatalf("ordinary directory verdict = %+v", verdict)
	}
}

func TestLeftoverWorktreeApplySafetyAcceptsGitdirFile(t *testing.T) {
	leftover := t.TempDir()
	if err := os.WriteFile(filepath.Join(leftover, ".git"), []byte("gitdir: /missing-admin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(context.Context, string, ...string) (ApplyProbeOutput, error) {
		return ApplyProbeOutput{ExitCode: 1}, errors.New("lsof found no matching handles")
	})
	verdict := a.ProbeLeftoverWorktreeApplySafety(leftover)
	if !verdict.Safe || verdict.Code != "leftover_worktree_apply_safety_complete" {
		t.Fatalf("leftover verdict = %+v", verdict)
	}
}

func TestLeftoverWorktreeApplySafetyRefusesNestedClone(t *testing.T) {
	clone := t.TempDir()
	if err := os.MkdirAll(filepath.Join(clone, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	verdict := newQuiet().ProbeLeftoverWorktreeApplySafety(clone)
	if verdict.Safe || verdict.Code != "worktree_not_leftover" {
		t.Fatalf("nested clone leftover verdict = %+v", verdict)
	}
}

func TestIgnoredDependencyDirectoryStillScansNestedCredentialNames(t *testing.T) {
	repo := newGitProbeFixture(t, "node_modules/pkg/keep.txt", "generated", "node_modules/\n")
	nestedRepo := filepath.Join(repo, "node_modules", "pkg", ".git")
	if err := os.MkdirAll(nestedRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "node_modules", "pkg", ".env"), []byte("TOKEN=test"), 0o600); err != nil {
		t.Fatal(err)
	}
	verdict := probeIgnoredEntry(repo, "node_modules/")
	if !verdict.Safe {
		t.Fatalf("packaged node_modules pkg .env verdict = %+v", verdict)
	}
}

func TestIgnoredNodeModulesStoreRootDotenvStillBlocks(t *testing.T) {
	repo := newGitProbeFixture(t, "node_modules/pkg/keep.txt", "generated", "node_modules/\n")
	if err := os.WriteFile(filepath.Join(repo, "node_modules", ".env"), []byte("TOKEN=test"), 0o600); err != nil {
		t.Fatal(err)
	}
	verdict := probeIgnoredEntry(repo, "node_modules/")
	if verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("store-root node_modules .env verdict = %+v", verdict)
	}
}

func TestIgnoredDependencyPackageNamesDoNotMasqueradeAsCredentials(t *testing.T) {
	repo := newGitProbeFixture(t, ".venv/lib/site-packages/sdk/credentials/__init__.py", "library", ".venv/\n")
	if verdict := probeIgnoredEntry(repo, ".venv/"); !verdict.Safe {
		t.Fatalf("dependency package named credentials verdict = %+v", verdict)
	}
	if err := os.WriteFile(filepath.Join(repo, ".venv", "lib", "site-packages", "sdk", "cacert.pem"), []byte("public CA bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if verdict := probeIgnoredEntry(repo, ".venv/"); !verdict.Safe {
		t.Fatalf("dependency certificate fixture verdict = %+v", verdict)
	}
	if err := os.WriteFile(filepath.Join(repo, ".venv", "lib", "site-packages", "sdk", "service_account.py"), []byte("library"), 0o600); err != nil {
		t.Fatal(err)
	}
	if verdict := probeIgnoredEntry(repo, ".venv/"); !verdict.Safe {
		t.Fatalf("dependency service-account module verdict = %+v", verdict)
	}
	for _, source := range []string{"service-accounts.js", "service-accounts.mjs", "service_account.ts", "service-account.tsx", "service-accounts.d.mts", "service-accounts.ts.map"} {
		if err := os.WriteFile(filepath.Join(repo, ".venv", "lib", "site-packages", "sdk", source), []byte("library"), 0o600); err != nil {
			t.Fatal(err)
		}
		if verdict := probeIgnoredEntry(repo, ".venv/"); !verdict.Safe {
			t.Fatalf("dependency %s module verdict = %+v", source, verdict)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".venv", "lib", ".env"), []byte("TOKEN=test"), 0o600); err != nil {
		t.Fatal(err)
	}
	if verdict := probeIgnoredEntry(repo, ".venv/"); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("direct-child dependency credential verdict = %+v", verdict)
	}
}

// Git reports a directory when it will not descend into it, which is what a
// vendored checkout carrying its own .git looks like. Refusing on "not a
// regular file" made every build tree holding one permanently unreclaimable;
// the gates now run over the subtree instead, and still refuse what is in it.
func TestApplySafetyProbesInsideAnIgnoredDirectoryGitWouldNotDescend(t *testing.T) {
	requireDarwinProbeTools(t)
	tests := []struct {
		name     string
		nested   string
		content  string
		safe     bool
		wantCode string
	}{
		{name: "clean subtree", nested: "notes.txt", content: "no credentials here", safe: true},
		{name: "secret-shaped generated content in subtree", nested: "config.txt", content: "client_secret=abcdefgh12345678", safe: true},
		{name: "marker in subtree", nested: ".env", content: "MODE=test", wantCode: "ignored_credential_marker"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repo := newGitProbeFixture(t, ".build/keep.txt", "kept", ".build/\n")
			// A nested repository is what stops git descending, so the ignored
			// listing names the directory rather than the files inside it.
			vendored := filepath.Join(repo, ".build", "vendored")
			if err := os.MkdirAll(filepath.Join(vendored, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(vendored, test.nested), []byte(test.content), 0o600); err != nil {
				t.Fatal(err)
			}
			verdict := newQuiet().ProbeApplySafety(filepath.Join(repo, ".build"))
			if verdict.Safe != test.safe || (!test.safe && verdict.Code != test.wantCode) {
				t.Fatalf("verdict = %+v, want safe=%v code=%s", verdict, test.safe, test.wantCode)
			}
		})
	}
}

// SwiftPM resolves dependencies into .build/checkouts. Third-party source is
// exempt from the content probe for the same reason node_modules is, but only
// in that position: a directory merely named "checkouts" is not a package
// store.
func TestSwiftPackageCheckoutsAreADependencyTreeOnlyUnderBuild(t *testing.T) {
	cases := map[string]bool{
		".build/checkouts/AudioKit/Sources/x.swift":            true,
		".build/repositories/AudioKit-27429b09/hooks/x.sample": true,
		"node_modules/pkg/index.js":                            true,
		"checkouts/notes/secret.txt":                           false,
		"build/checkouts/thing.txt":                            false,
	}
	for path, want := range cases {
		if got := dependencyTreePath(path); got != want {
			t.Fatalf("dependencyTreePath(%q) = %v, want %v", path, got, want)
		}
	}
}

// The probe no longer opens ignored files, so one it could not have read is
// no longer a reason to refuse a tree. A directory it cannot walk still is:
// that is a subtree whose contents it cannot account for at all.
func TestUnreadableIgnoredFilePassesButAnUnwalkableSubtreeDoesNot(t *testing.T) {
	requireDarwinProbeTools(t)
	repo := newGitProbeFixture(t, ".build/cache.bin", "opaque", ".build/\n")
	file := filepath.Join(repo, ".build", "cache.bin")
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(file, 0o600)
	if verdict := newQuiet().ProbeApplySafety(filepath.Join(repo, ".build")); !verdict.Safe {
		t.Fatalf("unreadable ignored file still blocks reclaim: %+v", verdict)
	}

	// A subtree the walk cannot finish is a subtree the probe cannot account
	// for. Exercised directly: the open-handle probe ahead of it refuses an
	// unreadable directory first, on its own code.
	sealed := filepath.Join(repo, ".build", "sealed")
	if err := os.Mkdir(sealed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sealed, "inside.txt"), []byte("fine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if verdict := probeIgnoredDirectoryContext(context.Background(), repo, sealed); !verdict.Safe {
		t.Fatalf("a walkable subtree of ordinary files was refused: %+v", verdict)
	}
	if err := os.Chmod(sealed, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(sealed, 0o755)
	verdict := probeIgnoredDirectoryContext(context.Background(), repo, sealed)
	if verdict.Safe || verdict.Code != "credential_probe_partial" {
		t.Fatalf("unwalkable subtree verdict = %+v", verdict)
	}
}

func TestClassApplyCapabilityProjectionFollowsToolProbeState(t *testing.T) {
	now := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	valid := func(context.Context, string) error { return nil }
	tests := []struct {
		name       string
		probe      func(context.Context, string) error
		timeout    time.Duration
		status     string
		executable bool
		state      string
	}{
		{name: "supported", probe: valid, status: "supported", executable: true, state: "complete"},
		{name: "degraded ambiguous", probe: func(context.Context, string) error {
			return errApplyToolProbePartial
		}, status: "degraded", executable: true, state: "partial"},
		{name: "degraded timeout", timeout: time.Millisecond, probe: func(ctx context.Context, _ string) error {
			<-ctx.Done()
			return ctx.Err()
		}, status: "degraded", executable: true, state: "timeout"},
		{name: "unavailable missing", probe: func(context.Context, string) error {
			return os.ErrNotExist
		}, status: "unavailable", state: "failed"},
		{name: "unavailable permission", probe: func(context.Context, string) error {
			return os.ErrPermission
		}, status: "unavailable", state: "failed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			a := newQuiet()
			a.ApplyToolProbe = test.probe
			if test.timeout != 0 {
				a.Timeout = test.timeout
			}
			capability := a.applyCapability(now)
			if capability.Status != test.status || capability.Executable != test.executable || capability.ProbeState != test.state {
				t.Fatalf("capability = %+v", capability)
			}
			set := contract.CapabilitySet{"class_apply": capability}
			if err := contract.ValidateCapabilities(set, map[string][]string{"class_apply": contract.StorageBaselines["class_apply"]}, now); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDarwinHostApplyToolsProduceSupportedCapability(t *testing.T) {
	requireDarwinProbeTools(t)
	now := time.Now().UTC()
	capability := newQuiet().applyCapability(now)
	if capability.Status != "supported" || !capability.Executable || capability.ProbeState != "complete" {
		t.Fatalf("current Darwin apply tool capability = %+v", capability)
	}
	set := contract.CapabilitySet{"class_apply": capability}
	if err := contract.ValidateCapabilities(set, map[string][]string{"class_apply": contract.StorageBaselines["class_apply"]}, now); err != nil {
		t.Fatal(err)
	}
}

func TestProbeApplyToolsDoesNotRequirePATHGit(t *testing.T) {
	requireDarwinProbeTools(t)
	t.Setenv("PATH", t.TempDir())
	now := time.Now().UTC()
	capability := newQuiet().applyCapability(now)
	if capability.Status != "supported" || !capability.Executable || capability.ProbeState != "complete" {
		t.Fatalf("PATH without git made apply unavailable: %+v", capability)
	}
}

func TestProbeApplySafetyAllowsRegisteredLinkedWorktree(t *testing.T) {
	requireDarwinProbeTools(t)
	main, linked := linkedWorktreeFixture(t)
	verdict := newQuiet().ProbeApplySafety(linked)
	if !verdict.Safe || verdict.Code != "apply_safety_worktree_destroy" {
		t.Fatalf("linked worktree verdict = %+v", verdict)
	}
	verdict = newQuiet().ProbeApplySafety(main)
	if verdict.Safe || verdict.Code != "git_repository_root_target" {
		t.Fatalf("primary checkout verdict = %+v", verdict)
	}
}

func TestProbeApplySafetyRejectsSpotlessWorktreeWithPausedOperation(t *testing.T) {
	requireDarwinProbeTools(t)
	_, linked := linkedWorktreeFixture(t)
	admin, err := vcs.AdminDirContext(context.Background(), linked)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(admin, "rebase-merge"), 0o755); err != nil {
		t.Fatal(err)
	}
	if status := strings.TrimSpace(gitOutput(t, linked, "status", "--porcelain=v1")); status != "" {
		t.Fatalf("precondition: paused-operation fixture must look clean, got %q", status)
	}
	verdict := newQuiet().ProbeApplySafety(linked)
	if verdict.Safe || verdict.Code != "vcs_clean_recheck_failed" || !strings.Contains(verdict.Detail, "operation is paused") || !strings.Contains(verdict.Detail, "rebase-merge") {
		t.Fatalf("paused operation verdict = %+v", verdict)
	}
}

func TestProbeApplySafetyRejectsSpotlessWorktreeWithPrivateRef(t *testing.T) {
	requireDarwinProbeTools(t)
	_, linked := linkedWorktreeFixture(t)
	admin, err := vcs.AdminDirContext(context.Background(), linked)
	if err != nil {
		t.Fatal(err)
	}
	privateRefs := filepath.Join(admin, "refs", "rewritten")
	if err := os.MkdirAll(privateRefs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(privateRefs, "guard"), []byte("private state\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if status := strings.TrimSpace(gitOutput(t, linked, "status", "--porcelain=v1")); status != "" {
		t.Fatalf("precondition: private-ref fixture must look clean, got %q", status)
	}
	verdict := newQuiet().ProbeApplySafety(linked)
	if verdict.Safe || verdict.Code != "vcs_clean_recheck_failed" || !strings.Contains(verdict.Detail, "private refs under refs/rewritten") {
		t.Fatalf("worktree-private ref verdict = %+v", verdict)
	}
}

func TestProbeApplySafetyRejectsProcessWhoseCWDIsCandidate(t *testing.T) {
	requireDarwinProbeTools(t)
	_, linked := linkedWorktreeFixture(t)
	process := exec.Command("/bin/sleep", "30")
	process.Dir = linked
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = process.Process.Kill()
		_, _ = process.Process.Wait()
	}()
	verdict := New().ProbeApplySafety(linked)
	if verdict.Safe || verdict.Code != "open_handle_present" {
		t.Fatalf("process cwd claim did not block worktree: %+v", verdict)
	}
}

func TestProbeApplySafetyRejectsIgnoredCredentialInWholeWorktree(t *testing.T) {
	requireDarwinProbeTools(t)
	_, linked := linkedWorktreeFixture(t)
	if err := os.WriteFile(filepath.Join(linked, ".gitignore"), []byte(".env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, ".env"), []byte("MODE=test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, linked, "add", ".gitignore")
	commit := exec.Command(gitPath, "-C", linked, "commit", "-qm", "ignore local env")
	commit.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
	if out, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v: %s", err, out)
	}
	verdict := newQuiet().ProbeApplySafety(linked)
	if verdict.Safe || (verdict.Code != "ignored_credential_marker" && verdict.Code != "ignored_content_not_allowlisted") || !strings.Contains(verdict.Detail, ".env") {
		t.Fatalf("ignored credential verdict = %+v", verdict)
	}
}

func TestProbeApplySafetyInnerCompilerOutputIgnoresSiblingCheckoutMarker(t *testing.T) {
	requireDarwinProbeTools(t)
	repo := newGitProbeFixture(t, ".build/checkouts/.npmrc", "credential marker fixture\n", ".build/\n")
	if err := os.MkdirAll(filepath.Join(repo, ".build", "debug"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".build", "debug", "a.o"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".build", "release"), 0o755); err != nil {
		t.Fatal(err)
	}
	whole := newQuiet().ProbeApplySafety(filepath.Join(repo, ".build"))
	if whole.Safe || whole.Code != "ignored_credential_marker" {
		t.Fatalf("whole .build must still refuse the checkout marker: %+v", whole)
	}
	inner := newQuiet().ProbeApplySafety(filepath.Join(repo, ".build", "debug"))
	if !inner.Safe {
		t.Fatalf("inner compiler output was blocked by a sibling checkout marker: %+v", inner)
	}
	if _, err := os.Lstat(filepath.Join(repo, ".build", "checkouts", ".npmrc")); err != nil {
		t.Fatalf("checkout marker was touched: %v", err)
	}
}

func TestProbeApplySafetyInnerCompilerOutputRefusesOwnCredentialMarker(t *testing.T) {
	requireDarwinProbeTools(t)
	repo := newGitProbeFixture(t, ".build/debug/.env", "MODE=test\n", ".build/\n")
	if err := os.MkdirAll(filepath.Join(repo, ".build", "release"), 0o755); err != nil {
		t.Fatal(err)
	}
	debug := newQuiet().ProbeApplySafety(filepath.Join(repo, ".build", "debug"))
	if debug.Safe || debug.Code != "ignored_credential_marker" {
		t.Fatalf("credential inside compiler output was not refused: %+v", debug)
	}
	release := newQuiet().ProbeApplySafety(filepath.Join(repo, ".build", "release"))
	if !release.Safe {
		t.Fatalf("sibling compiler output was blocked by another candidate's marker: %+v", release)
	}
}

func TestProbeApplySafetyInnerCompilerOutputRefusesTrackedContent(t *testing.T) {
	requireDarwinProbeTools(t)
	repo := newGitProbeFixture(t, ".build/debug/a.o", "o", ".build/\n")
	if err := os.MkdirAll(filepath.Join(repo, ".build", "release"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".build", "release", "a.o"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", "-f", ".build/debug/a.o")
	debug := newQuiet().ProbeApplySafety(filepath.Join(repo, ".build", "debug"))
	if debug.Safe || debug.Code != "tracked_content_present" {
		t.Fatalf("tracked inner compiler output was not refused: %+v", debug)
	}
	release := newQuiet().ProbeApplySafety(filepath.Join(repo, ".build", "release"))
	if !release.Safe {
		t.Fatalf("tracked content poisoned an unrelated sibling compiler output: %+v", release)
	}
}

func TestProbeApplySafetyInnerCompilerOutputOpenHandleIsExactTarget(t *testing.T) {
	requireDarwinProbeTools(t)
	repo := newGitProbeFixture(t, ".build/debug/a.o", "o", ".build/\n")
	checkouts := filepath.Join(repo, ".build", "checkouts", "pkg")
	if err := os.MkdirAll(checkouts, 0o755); err != nil {
		t.Fatal(err)
	}
	debug := filepath.Join(repo, ".build", "debug")

	checkoutProcess := exec.Command("/bin/sleep", "30")
	checkoutProcess.Dir = checkouts
	if err := checkoutProcess.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = checkoutProcess.Process.Kill()
		_, _ = checkoutProcess.Process.Wait()
	}()
	if verdict := New().ProbeApplySafety(debug); !verdict.Safe && verdict.Code == "open_handle_present" {
		t.Fatalf("handle under checkouts skipped unrelated compiler output: %+v", verdict)
	}

	debugProcess := exec.Command("/bin/sleep", "30")
	debugProcess.Dir = debug
	if err := debugProcess.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = debugProcess.Process.Kill()
		_, _ = debugProcess.Process.Wait()
	}()
	verdict := New().ProbeApplySafety(debug)
	if verdict.Safe || verdict.Code != "open_handle_present" {
		t.Fatalf("open handle under compiler output did not skip that target: %+v", verdict)
	}
}

func linkedWorktreeFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	main := filepath.Join(root, "main")
	linked := filepath.Join(root, "linked")
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "init", "-q", "--bare", "-b", "main", filepath.Join(root, "origin.git"))
	gitRun(t, main, "init", "-q", "-b", "main")
	cmd := exec.Command(gitPath, "-C", main, "commit", "--allow-empty", "-qm", "one")
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v: %s", err, out)
	}
	gitRun(t, main, "worktree", "add", "-q", linked)
	return main, linked
}

func gitOutput(t *testing.T, directory string, args ...string) string {
	t.Helper()
	cmd := exec.Command(gitPath, append([]string{"-C", directory}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return string(output)
}

func newGitProbeFixture(t *testing.T, relative, content, ignore string) string {
	t.Helper()
	repo := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(repo); err == nil {
		repo = resolved
	}
	gitRun(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(ignore), 0o600); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(repo, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return repo
}

func newLinkedWorktreeProbeFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	main := filepath.Join(root, "main")
	worktree := filepath.Join(root, "worktree")
	gitRun(t, root, "init", "--bare", "-q", remote)
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, main, "init", "-q")
	gitRun(t, main, "config", "user.name", "hostctl-test")
	gitRun(t, main, "config", "user.email", "hostctl@example.invalid")
	if err := os.WriteFile(filepath.Join(main, "tracked.txt"), []byte("tracked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, main, "add", "tracked.txt")
	gitRun(t, main, "commit", "-qm", "fixture")
	gitRun(t, main, "remote", "add", "origin", remote)
	gitRun(t, main, "push", "-q", "-u", "origin", "HEAD:refs/heads/main")
	gitRun(t, main, "worktree", "add", "-q", "-b", "topic", worktree)
	return worktree
}

func gitRun(t *testing.T, directory string, args ...string) {
	t.Helper()
	cmd := exec.Command(gitPath, append([]string{"-C", directory}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}

func requireDarwinProbeTools(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin apply probes require lsof and Apple Git paths")
	}
	for _, path := range []string{lsofPath, gitPath} {
		if _, err := os.Stat(path); err != nil {
			t.Skipf("required Darwin probe tool %s is unavailable: %v", path, err)
		}
	}
}

func TestGeneratedArtifactPathAllowsNextBuildID(t *testing.T) {
	if !generatedArtifactPath("web/frontend/.next/BUILD_ID") {
		t.Fatal("expected .next/BUILD_ID to be a generated artifact")
	}
	if generatedArtifactPath("web/frontend/src/page.tsx") {
		t.Fatal("did not expect a source file to be a generated artifact")
	}
}

func TestWithinLiteralPathInnerTargetDoesNotIncludeParentOrSibling(t *testing.T) {
	if !withinLiteralPath(".build/debug", ".build/debug") || !withinLiteralPath(".build/debug", ".build/debug/a.o") {
		t.Fatal("exact target and its descendants must be within the inner path")
	}
	if withinLiteralPath(".build/debug", ".build") {
		t.Fatal("enclosing ignored directory must not count as inside the inner target")
	}
	if withinLiteralPath(".build/debug", ".build/checkouts/package/.npmrc") || withinLiteralPath(".build/debug", ".build/release") {
		t.Fatal("sibling checkout or compiler output must not count as inside the inner target")
	}
	if !withinLiteralPath(".build", ".build/debug") {
		t.Fatal("inner compiler output is inside the enclosing generated tree")
	}
}

// Large ignored trees must not require a filename transcript larger than the
// authority output bound. The directory proof completes its shallow scope.
func TestLargeIgnoredTreeUsesShallowDirectoryProofAndKeepsCredentialGate(t *testing.T) {
	repo := newGitProbeFixture(t, ".build/keep.txt", "generated", ".build/\n")
	nested := filepath.Join(".build", strings.Repeat("x", 220))
	if err := os.MkdirAll(filepath.Join(repo, nested), 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 16000; i++ {
		name := fmt.Sprintf("%060d", i)
		if err := os.WriteFile(filepath.Join(repo, nested, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	runner := ExecApplyProbeRunner{}
	_, err := runner.Run(context.Background(), gitPath, "-C", repo, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--", ".build")
	if !errors.Is(err, boundedexec.ErrOutputLimit) {
		t.Fatalf("fixture must exceed output bound: %v", err)
	}
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(ctx context.Context, name string, args ...string) (ApplyProbeOutput, error) {
		if name == lsofPath {
			return ApplyProbeOutput{ExitCode: 1}, errors.New("no handles")
		}
		return runner.Run(ctx, name, args...)
	})
	target := filepath.Join(repo, ".build")
	if verdict := a.ProbeApplySafety(target); !verdict.Safe {
		t.Fatalf("compact probe: %+v", verdict)
	}
	if err := os.WriteFile(filepath.Join(repo, nested, ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if verdict := a.ProbeApplySafety(target); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("nested marker lost: %+v", verdict)
	}
}

func TestNestedGeneratedDirectoryUsesBoundedLeavesAndKeepsCredentialGate(t *testing.T) {
	repo := newGitProbeFixture(t, ".build/arm64/debug/ModuleCache/object.o", "generated", ".build/\n")
	target := filepath.Join(repo, ".build", "arm64", "debug", "ModuleCache")
	runner := ExecApplyProbeRunner{}
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(ctx context.Context, name string, args ...string) (ApplyProbeOutput, error) {
		if name == lsofPath {
			return ApplyProbeOutput{ExitCode: 1}, errors.New("no handles")
		}
		for _, arg := range args {
			if arg == "--directory" {
				t.Fatal("nested ignored target used compact listing")
			}
		}
		return runner.Run(ctx, name, args...)
	})
	if verdict := a.ProbeApplySafety(target); !verdict.Safe {
		t.Fatalf("nested output refused: %+v", verdict)
	}
	if err := os.WriteFile(filepath.Join(target, ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if verdict := a.ProbeApplySafety(target); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("credential gate lost: %+v", verdict)
	}
}

func TestGeneratedDirectoryProofDoesNotSerializeIgnoredLeaves(t *testing.T) {
	repo := newGitProbeFixture(t, ".build/arm64-apple-macosx/debug/ModuleCache/object.o", "generated", ".build/\n")
	target := filepath.Join(repo, ".build", "arm64-apple-macosx", "debug")
	runner := ExecApplyProbeRunner{}
	var ignoredLeafListing bool
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(ctx context.Context, name string, args ...string) (ApplyProbeOutput, error) {
		if name == lsofPath {
			return ApplyProbeOutput{ExitCode: 1}, errors.New("no handles")
		}
		hasIgnored, hasOthers, hasDirectory := false, false, false
		for _, arg := range args {
			switch arg {
			case "--ignored":
				hasIgnored = true
			case "--others":
				hasOthers = true
			case "--directory":
				hasDirectory = true
			}
		}
		if hasDirectory {
			t.Fatal("generated directory used compact --directory listing")
		}
		if hasIgnored && hasOthers {
			ignoredLeafListing = true
		}
		return runner.Run(ctx, name, args...)
	})
	if verdict := a.ProbeApplySafety(target); !verdict.Safe {
		t.Fatalf("nested generated directory refused: %+v", verdict)
	}
	if ignoredLeafListing {
		t.Fatal("generated directory serialized an ignored-leaf listing")
	}
}

func TestGeneratedDirectoryRejectsUnignoredContent(t *testing.T) {
	repo := newGitProbeFixture(t, ".build/kept.txt", "mutable", ".build/*\n!.build/kept.txt\n")
	runner := ExecApplyProbeRunner{}
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(ctx context.Context, name string, args ...string) (ApplyProbeOutput, error) {
		if name == lsofPath {
			return ApplyProbeOutput{ExitCode: 1}, errors.New("no handles")
		}
		return runner.Run(ctx, name, args...)
	})
	if v := a.ProbeApplySafety(filepath.Join(repo, ".build")); v.Safe || v.Code != "ignored_content_not_allowlisted" {
		t.Fatalf("unignored content accepted: %+v", v)
	}
}

func TestDependencyServiceAccountSourceModulesKeepCredentialDocumentsProtected(t *testing.T) {
	for _, name := range []string{"service-accounts.mjs", "service-accounts.d.ts", "service-accounts.js.map", "service_account.cjs"} {
		t.Run(name, func(t *testing.T) {
			if marker := ignoredCredentialMarker("node_modules/sdk/resources/" + name); marker != "" {
				t.Fatalf("SDK source module retained as credential: %q", marker)
			}
			if marker := ignoredCredentialMarker("private/" + name); marker != "" {
				t.Fatal("source module prefix masqueraded as a credential basename")
			}
		})
	}
	for _, name := range []string{"service-account.json", "service-accounts.json", "service_account.yaml", "service-account", "service-account.key", "credentials.json", ".npmrc"} {
		if marker := ignoredCredentialMarker("node_modules/sdk/" + name); marker == "" {
			t.Fatalf("credential document %q lost its protection", name)
		}
	}
	if marker := ignoredCredentialMarker("node_modules/sdk/.env"); marker != "" {
		t.Fatalf("packaged node_modules dotenv still vetoes: %q", marker)
	}
	if marker := ignoredCredentialMarker("node_modules/.env"); marker == "" {
		t.Fatal("store-root node_modules dotenv lost its protection")
	}
}

func gitExit128Runner(t *testing.T, failGit bool, gitErr error, gitStderr string) *Adapter {
	t.Helper()
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(_ context.Context, name string, _ ...string) (ApplyProbeOutput, error) {
		if name == lsofPath {
			return ApplyProbeOutput{ExitCode: 1}, errors.New("lsof found no matching handles")
		}
		if name == gitPath && failGit {
			return ApplyProbeOutput{ExitCode: 128, Stderr: []byte(gitStderr)}, gitErr
		}
		return ApplyProbeOutput{}, errors.New("unexpected probe " + name)
	})
	return a
}

func TestSwiftBuildCacheReclaimsWhenGitExit128(t *testing.T) {
	for _, child := range []string{"artifacts", "repositories"} {
		t.Run(child, func(t *testing.T) {
			cache := filepath.Join(t.TempDir(), "swift-build", child)
			if err := os.MkdirAll(cache, 0o700); err != nil {
				t.Fatal(err)
			}
			a := gitExit128Runner(t, true, errors.New("git exited 128"), "fatal: invalid gitfile format: .git")
			verdict := a.ProbeApplySafety(cache)
			if !verdict.Safe || verdict.Code != "generated_cache_git_unreadable" {
				t.Fatalf("verdict = %+v, want generated cache reclaim", verdict)
			}
		})
	}
}

func TestGitExit128StillRetainsNonCacheAndOtherFailures(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "src", "artifacts")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	a := gitExit128Runner(t, true, errors.New("git exited 128"), "fatal: invalid gitfile format: .git")
	verdict := a.ProbeApplySafety(cache)
	if verdict.Safe || verdict.Code != "git_probe_failed" {
		t.Fatalf("ordinary artifacts path = %+v, want retained git_probe_failed", verdict)
	}

	swift := filepath.Join(t.TempDir(), "swift-build", "artifacts")
	if err := os.MkdirAll(swift, 0o700); err != nil {
		t.Fatal(err)
	}
	limited := gitExit128Runner(t, true, boundedexec.ErrOutputLimit, "output limit")
	verdict = limited.ProbeApplySafety(swift)
	if verdict.Safe || verdict.Code != "git_probe_failed" {
		t.Fatalf("output-limit failure = %+v, want retained", verdict)
	}
}

func TestSwiftBuildCacheKeepsCredentialMarker(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "swift-build", "artifacts")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, ".env"), []byte("TOKEN=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := gitExit128Runner(t, true, errors.New("git exited 128"), "fatal: invalid gitfile format: .git")
	verdict := a.ProbeApplySafety(cache)
	if verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("credential cache = %+v, want retained", verdict)
	}
}

func TestApplyCapabilityRefusesIncompleteProcessMetadata(t *testing.T) {
	a := newQuiet()
	a.ApplyToolProbe = func(context.Context, string) error { return nil }
	a.processClaims = func(_ context.Context, target string) (bool, error) {
		if target != "" {
			t.Fatalf("capability probe should inspect metadata with no candidate: %q", target)
		}
		return false, os.ErrPermission
	}
	capability := a.applyCapability(time.Now())
	if capability.Executable || capability.Status != "unavailable" || capability.ProbeState != "failed" ||
		capability.Constraints["availability_reason"].Value != "process_metadata_incomplete" ||
		capability.Constraints["open_handle_probe"].Value != nil {
		t.Fatalf("incomplete process metadata was advertised as available: %+v", capability)
	}
}

func TestWithinLiteralPathRootMatchesDescendants(t *testing.T) {
	if !withinLiteralPath("/", "/foo") {
		t.Fatal("withinLiteralPath(\"/\", \"/foo\") = false, want true")
	}
	if !withinLiteralPath("/", "/") {
		t.Fatal("withinLiteralPath(\"/\", \"/\") = false, want true")
	}
	if withinLiteralPath("/foo", "/foobar") {
		t.Fatal("withinLiteralPath(\"/foo\", \"/foobar\") = true, want false")
	}
}

func TestOpenBoundedRegularAndToolArtifactProbesRefuseSymlinks(t *testing.T) {
	root := t.TempDir()
	realProps := filepath.Join(root, "real-props")
	if err := os.WriteFile(realProps, []byte("sdk.dir=/tmp/sdk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkProps := filepath.Join(root, "local.properties")
	if err := os.Symlink(realProps, linkProps); err != nil {
		t.Fatal(err)
	}
	if generatedLocalProperties(linkProps) {
		t.Fatal("generatedLocalProperties followed symlink")
	}
	if _, ok := boundedRegular(linkProps, 64<<10); ok {
		t.Fatal("boundedRegular followed symlink")
	}

	realMacho := filepath.Join(root, "real-macho")
	if err := os.WriteFile(realMacho, []byte{0xcf, 0xfa, 0xed, 0xfe, 0, 0, 0, 0}, 0o600); err != nil {
		t.Fatal(err)
	}
	linkBin := filepath.Join(root, "hostctl")
	if err := os.Symlink(realMacho, linkBin); err != nil {
		t.Fatal(err)
	}
	if builtHostctlBinary(linkBin) {
		t.Fatal("builtHostctlBinary followed symlink")
	}
	resDir := filepath.Join(root, "Resources")
	if err := os.MkdirAll(resDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkNode := filepath.Join(resDir, "node")
	if err := os.Symlink(realMacho, linkNode); err != nil {
		t.Fatal(err)
	}
	if stagedResourceNode(linkNode) {
		t.Fatal("stagedResourceNode followed symlink")
	}
	binDir := filepath.Join(root, ".bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkLint := filepath.Join(binDir, "actionlint")
	if err := os.Symlink(realMacho, linkLint); err != nil {
		t.Fatal(err)
	}
	if vendoredActionlint(linkLint) {
		t.Fatal("vendoredActionlint followed symlink")
	}
}
