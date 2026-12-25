package conformance

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/schema"
)

var (
	harnessBuildOnce sync.Once
	harnessBinary    string
	harnessBuildErr  string
)

// harnessBuild compiles the real CLI once per test run. A build failure fails
// the test with the compiler's own words: a skip here once hid these tests on
// every run that could not stamp version control details, which is every
// container run. The build leaves them out. The only reader is the provenance
// block of `version` and `install check`, which then reports its source as
// unknown; no assertion here and no safety gate reads that block.
func harnessBuild(t *testing.T) string {
	t.Helper()
	harnessBuildOnce.Do(func() {
		root := harnessRepoRoot(t)
		out := filepath.Join(os.TempDir(), "hostctl-conformance-bin", "hostctl")
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			harnessBuildErr = "create build dir: " + err.Error()
			return
		}
		cmd := exec.Command("go", "build", "-buildvcs=false", "-o", out, "./cmd/hostctl")
		cmd.Dir = root
		if combined, err := cmd.CombinedOutput(); err != nil {
			harnessBuildErr = err.Error() + ": " + string(combined)
			return
		}
		harnessBinary = out
	})
	if harnessBinary == "" {
		t.Fatalf("real-binary conformance cannot run: go build ./cmd/hostctl failed: %s", harnessBuildErr)
	}
	return harnessBinary
}

// harnessRun executes the real binary with a hermetic environment: HOME and
// TMPDIR inside the sandbox, and a PATH holding only the system tool
// directories the adapters shell out to (git, diskutil, lsblk).
func harnessRun(t *testing.T, binary, home, tmp string, argv []string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(binary, argv...)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home,
		"TMPDIR=" + tmp,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"LANG=C",
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	exit := 0
	if err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run %v: %v", argv, err)
		}
		exit = exitErr.ExitCode()
	}
	return stdout.String(), stderr.String(), exit
}

// TestRealBinaryReadOnlyCommandsMutateNothing is the no-mutation proof. For every
// table command whose effective side effect class is read_only, the real binary
// runs against a sandboxed HOME/TMPDIR and a ready --config fixture, and both
// trees must be byte-identical before and after.
//
// config.source.init and config.source.update are local_operational_write without
// --plan and are therefore only run in their --plan form.
func TestRealBinaryReadOnlyCommandsMutateNothing(t *testing.T) {
	binary := harnessBuild(t)
	table := harnessLoadContract(t)
	resultValidator, err := schema.NewValidator()
	if err != nil {
		t.Fatalf("load bundled result schemas: %v", err)
	}

	type realCase struct {
		command harnessCommand
		variant harnessVariant
	}
	var cases []realCase
	for _, name := range harnessCommandNames(table) {
		command := table.Commands[name]
		for _, variant := range command.variants() {
			if command.effectiveSideEffectClass(variant) != "read_only" {
				continue
			}
			// The base invocation covers the read-only commands; a variant is
			// added only when it is the read-only projection of a command that
			// is not read-only by itself.
			if variant != variantBase && command.effectiveSideEffectClass(variantBase) == "read_only" {
				continue
			}
			cases = append(cases, realCase{command: command, variant: variant})
		}
	}
	if len(cases) == 0 {
		t.Fatal("no read_only commands found in the contract table")
	}

	for _, testCase := range cases {
		label := testCase.command.name
		if testCase.variant != variantBase {
			label += "/" + string(testCase.variant)
		}
		t.Run(label, func(t *testing.T) {
			// Safe in parallel: every case owns its sandbox and its fixture, and
			// every command under test is proven not to write to either.
			t.Parallel()
			sandbox := t.TempDir()
			home := filepath.Join(sandbox, "home")
			tmp := filepath.Join(sandbox, "tmp")
			for _, dir := range []string{home, tmp} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			fixture := harnessFixture(t, "ready")

			argv := harnessArgv(testCase.command, testCase.variant, fixture)
			beforeSandbox := harnessSnapshot(t, sandbox)
			beforeFixture := harnessSnapshot(t, fixture)

			started := time.Now()
			// --verbose prints the complete envelope: on stdout, or on stderr
			// for a failure.
			stdout, stderr, exit := harnessRun(t, binary, home, tmp, append(append([]string{}, argv...), "--json", "--verbose"))
			defaultOut, defaultErr, defaultExit := harnessRun(t, binary, home, tmp, append(append([]string{}, argv...), "--json"))
			t.Logf("argv=%v exit=%d in %s", argv, exit, time.Since(started).Round(time.Millisecond))

			harnessAssertNoDelta(t, label+" sandbox", beforeSandbox, harnessSnapshot(t, sandbox))
			harnessAssertNoDelta(t, label+" config fixture", beforeFixture, harnessSnapshot(t, fixture))

			if defaultExit != exit {
				t.Errorf("exit=%d with --verbose, %d without", exit, defaultExit)
			}
			if exit == contract.ExitOK {
				if stderr != "" || defaultErr != "" {
					t.Errorf("stderr must be empty on success, got %q and %q", stderr, defaultErr)
				}
			} else {
				if stdout != "" || defaultOut != "" {
					t.Errorf("a failure wrote to stdout: %q and %q", stdout, defaultOut)
				}
				// The error line is last; a result, if any, is the line before.
				lines := strings.SplitAfter(strings.TrimSuffix(defaultErr, "\n"), "\n")
				if line := harnessAssertErrorLine(t, label, lines[len(lines)-1]+"\n"); line.WriteSent {
					t.Errorf("read-only command reports write_sent: %+v", line)
				}
				defaultOut = strings.Join(lines[:len(lines)-1], "")
			}
			if defaultOut != "" {
				harnessAssertCompact(t, resultValidator, testCase.command, []byte(defaultOut), exit, testCase.variant)
			}
			if stdout == "" {
				stdout = stderr
			}
			if !testCase.command.exitAllowed(exit) {
				t.Errorf("exit=%d not in allowed_exits=%v stdout=%s", exit, testCase.command.AllowedExits, harnessTrim([]byte(stdout)))
			}
			object := harnessAssertSingleJSONObject(t, label, []byte(stdout))

			// The envelope contract holds regardless of whether the sandboxed
			// host let the storage probe run; storage commands may legitimately
			// exit 5 here, so nothing asserts exit 0.
			var envelope contract.Envelope
			if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
				t.Fatalf("decode envelope: %v", err)
			}
			if (exit == contract.ExitOK || envelope.Result != nil) != (defaultOut != "") {
				t.Errorf("result=%v but the default document is %q", envelope.Result, defaultOut)
			}
			if harnessSelfDescribing(testCase.command.name) {
				harnessAssertCompact(t, resultValidator, testCase.command, []byte(stdout), exit, testCase.variant)
				return
			}
			harnessAssertEnvelope(t, testCase.command, envelope, exit, testCase.variant, testCase.command.effectiveResultSchema(testCase.variant) != "")
			harnessAssertDeclaredResultSchema(t, resultValidator, testCase.command, envelope, testCase.variant)
			if object["side_effect_class"] != "read_only" {
				t.Errorf("read_only invocation declared side_effect_class=%v", object["side_effect_class"])
			}
		})
	}
}

// TestRealBinaryParseFailureEmitsOneErrorLine: an argv parse failure writes one
// JSON error line to stderr, nothing to stdout, exits 1, and touches no file.
func TestRealBinaryParseFailureEmitsOneErrorLine(t *testing.T) {
	binary := harnessBuild(t)
	table := harnessLoadContract(t)
	t.Parallel()

	sandbox := t.TempDir()
	home := filepath.Join(sandbox, "home")
	tmp := filepath.Join(sandbox, "tmp")
	for _, dir := range []string{home, tmp} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fixture := harnessFixture(t, "ready")
	beforeSandbox := harnessSnapshot(t, sandbox)
	beforeFixture := harnessSnapshot(t, fixture)

	cases := append(table.ArgvParseFailure.RejectedArgv, [][]string{
		// storage apply without --plan: SPEC §5 gives apply no invocation
		// without exactly one explicit plan reference, so this is a usage
		// failure with no envelope rather than a refusal.
		{"storage", "apply", "--config", fixture},
		{"storage", "apply", "--dry-run", "--config", fixture},
		{"not-a-command"},
		{"--output", "xml", "version"},
		{"config", "source", "init"},
	}...)
	for _, argv := range cases {
		stdout, stderr, exit := harnessRun(t, binary, home, tmp, argv)
		if exit != table.ArgvParseFailure.Exit {
			t.Errorf("argv %v: exit=%d want %d", argv, exit, table.ArgvParseFailure.Exit)
		}
		if stdout != "" {
			t.Errorf("argv %v: stdout must be empty on a parse failure, got %q", argv, stdout)
		}
		if line := harnessAssertErrorLine(t, strings.Join(argv, " "), stderr); line.Code != "usage_error" || line.Retryable || line.WriteSent {
			t.Errorf("argv %v: %+v", argv, line)
		}
	}

	harnessAssertNoDelta(t, "parse failure sandbox", beforeSandbox, harnessSnapshot(t, sandbox))
	harnessAssertNoDelta(t, "parse failure fixture", beforeFixture, harnessSnapshot(t, fixture))
}
