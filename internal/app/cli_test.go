package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/managedfiles/posix"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	"github.com/Git-on-my-level/hostctl/internal/services"
)

// cli runs argv the way the binary does.
func cli(a *App, args ...string) (stdout, stderr string, exit int) {
	var out, errs bytes.Buffer
	exit = a.Main(args, &out, &errs)
	return out.String(), errs.String(), exit
}

// untouchedApp fails the test if a command that only describes the binary
// looks at the host.
func untouchedApp(t *testing.T) *App {
	return &App{
		Now:   fixtureNow,
		Sleep: func(time.Duration) { t.Error("slept") },
		Host:  func() contract.Host { t.Error("probed the host"); return contract.Host{} },
	}
}

func decodeObject(t *testing.T, line string) map[string]any {
	t.Helper()
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
		t.Fatalf("not one line: %q", line)
	}
	var object map[string]any
	if err := json.Unmarshal([]byte(line), &object); err != nil {
		t.Fatalf("%v: %q", err, line)
	}
	return object
}

func decodeErrorLine(t *testing.T, stderr string) contract.ErrorLine {
	t.Helper()
	object := decodeObject(t, stderr)
	if len(object) != 5 || len(stderr)-1 > contract.ErrorLineLimit {
		t.Fatalf("error line is %d bytes with %d members: %s", len(stderr)-1, len(object), stderr)
	}
	var line contract.ErrorLine
	if err := json.Unmarshal([]byte(stderr), &line); err != nil {
		t.Fatal(err)
	}
	return line
}

func TestHelpIsPlainTextOnStdoutAndTouchesNothing(t *testing.T) {
	a := untouchedApp(t)
	root, _, _ := cli(a, "--help")
	if len(root) > 2048 || !strings.HasPrefix(root, "hostctl: ") || strings.Index(root, "\nCore:") > strings.Index(root, "\nCommands:") {
		t.Fatalf("root help is %d bytes:\n%s", len(root), root)
	}
	for _, argv := range [][]string{{"-h"}, {"help"}, {"help", "--help"}, {"--config", "/x", "--help"}, {"--help", "--bogus"}} {
		if out, errs, exit := cli(a, argv...); out != root || errs != "" || exit != contract.ExitOK {
			t.Errorf("%v: exit=%d stderr=%q stdout=%q", argv, exit, errs, out)
		}
	}

	table, _ := loadTestGrammar(t)
	for name, command := range table.Commands {
		words := strings.Join(command.Argv, " ")
		argv := append(append([]string{}, command.Argv...), "--help")
		if name == "help" {
			argv = []string{"help", "help"} // `help --help` is the root page
		}
		leaf, errs, exit := cli(a, argv...)
		if exit != contract.ExitOK || errs != "" || len(leaf) > 1536 {
			t.Errorf("%s --help: exit=%d stderr=%q bytes=%d", words, exit, errs, len(leaf))
		}
		for _, want := range []string{"\nusage: hostctl " + words, "\nexample: hostctl " + words} {
			if !strings.Contains(leaf, want) {
				t.Errorf("%s --help lacks %q:\n%s", words, want, leaf)
			}
		}
		if name != "help" {
			if topic, _, _ := cli(a, append([]string{"help"}, command.Argv...)...); topic != leaf {
				t.Errorf("help %s differs from %s --help", words, words)
			}
		}
		// The example must run, and every flag must be explained.
		_, example, _ := strings.Cut(leaf, "\nexample: hostctl ")
		example, _, _ = strings.Cut(example, "\n")
		if request, err := a.Parse(strings.Fields(example)); err != nil || request.Command != name {
			t.Errorf("%s: example %q parses to %+v, %v", words, example, request, err)
		}
		for _, flag := range command.Flags {
			if flagDocs[flag].text == "" {
				t.Errorf("%s has no help text", flag)
			}
		}
	}

	// A write asked for help must not run, whatever else argv says.
	for _, argv := range [][]string{{"storage", "apply", "--plan", "--help"}, {"secrets", "set", "--ref", "x", "-h"}} {
		if out, errs, exit := cli(a, argv...); exit != contract.ExitOK || errs != "" || !strings.Contains(out, "usage: hostctl "+argv[0]+" "+argv[1]) {
			t.Errorf("%v: exit=%d stderr=%q stdout=%q", argv, exit, errs, out)
		}
	}
	if out, errs, exit := cli(a, "bogus", "--help"); out != "" || exit != contract.ExitUsage || !strings.Contains(decodeErrorLine(t, errs).Message, "bogus") {
		t.Errorf("unknown command with --help: exit=%d %q %q", exit, out, errs)
	}
}

func TestHelpCatalogIsCompleteAndCarriesNoNulls(t *testing.T) {
	a := untouchedApp(t)
	out, errs, exit := cli(a, "help", "--all", "--json")
	if exit != contract.ExitOK || errs != "" || strings.Contains(out, "null") {
		t.Fatalf("exit=%d stderr=%q nulls=%v", exit, errs, strings.Contains(out, "null"))
	}
	table, _ := loadTestGrammar(t)
	commands := decodeObject(t, out)["result"].(map[string]any)["commands"].([]any)
	if len(commands) != len(table.Commands) {
		t.Fatalf("catalog has %d commands, table has %d", len(commands), len(table.Commands))
	}
	short, _, _ := cli(a, "help", "--json")
	if len(short) > 2048 || !strings.Contains(short, `"catalog":"hostctl help --all --json"`) {
		t.Fatalf("help --json: %s", short)
	}
}

func TestVersionIsShortAndTheFlagIsTheCommand(t *testing.T) {
	a := untouchedApp(t)
	out, errs, exit := cli(a, "version")
	if exit != contract.ExitOK || errs != "" || len(out)-1 >= 200 {
		t.Fatalf("exit=%d stderr=%q bytes=%d", exit, errs, len(out)-1)
	}
	if flag, errs, exit := cli(a, "--version"); flag != out || errs != "" || exit != contract.ExitOK {
		t.Fatalf("--version: exit=%d stderr=%q %q want %q", exit, errs, flag, out)
	}
	object := decodeObject(t, out)
	if len(object) != 4 || object["result"].(map[string]any)["version"] == "" {
		t.Fatalf("version envelope: %s", out)
	}
	verbose, _, _ := cli(a, "version", "--verbose")
	if result := decodeObject(t, verbose)["result"].(map[string]any); result["provenance"] == nil || result["exit_codes"] == nil {
		t.Fatalf("version --verbose lost provenance: %s", verbose)
	}
}

func TestSelfDescribingCommandsReportNoHost(t *testing.T) {
	a := untouchedApp(t)
	for _, argv := range [][]string{{"version"}, {"help", "--json"}, {"schema"}, {"explain", "--code", "usage_error"}} {
		out, errs, exit := cli(a, argv...)
		if exit != contract.ExitOK || errs != "" {
			t.Fatalf("%v: exit=%d stderr=%q", argv, exit, errs)
		}
		object := decodeObject(t, out)
		for _, key := range []string{"host", "config", "request_id", "generated_at", "warnings"} {
			if _, ok := object[key]; ok {
				t.Errorf("%v carries %s", argv, key)
			}
		}
	}
}

func TestErrorsAreOneStderrLine(t *testing.T) {
	a := untouchedApp(t)
	long := strings.Repeat("é\"x", 400)
	for _, test := range []struct {
		argv    []string
		message string
		next    string
	}{
		{[]string{}, "no command given", "hostctl --help"},
		{[]string{"bogus"}, `"bogus"`, "hostctl --help"},
		{[]string{"storage", "status", "--bogus"}, `"--bogus"`, "hostctl storage status --help"},
		{[]string{"storage", "nope"}, `"storage nope"`, "hostctl storage --help"},
		{[]string{"secrets", "list"}, `"secrets list"`, "hostctl secrets inventory"},
		{[]string{"storage", "apply"}, "--plan", "hostctl storage apply --help"},
		{[]string{"explain", "--code", "nope"}, "nope", "hostctl explain --help"},
		{[]string{long}, "unknown command", "hostctl --help"},
	} {
		out, errs, exit := cli(a, test.argv...)
		if out != "" || exit != contract.ExitUsage {
			t.Errorf("%.40q: exit=%d stdout=%q", test.argv, exit, out)
		}
		line := decodeErrorLine(t, errs)
		if line.Code != "usage_error" || line.Retryable || line.WriteSent || line.Next != test.next || !strings.Contains(line.Message, test.message) {
			t.Errorf("%.40q: %+v", test.argv, line)
		}
		if _, err := a.Parse(strings.Fields(line.Next)[1:]); err != nil {
			t.Errorf("next %q does not parse: %v", line.Next, err)
		}
	}
	// A secret value typed on argv must not come back in the error.
	for _, argv := range [][]string{{"secrets", "set", "--ref", "x", "s3cr3t"}, {"secrets", "set", "--ref", "x", "--s3cr3t"}, {"secrets", "set", "-s3cr3t"}} {
		if out, errs, _ := cli(a, argv...); out != "" || strings.Contains(errs, "s3cr3t") {
			t.Errorf("%v leaked its argument: %q", argv, errs)
		}
	}
	// A runtime error follows the same rules.
	hostID := "darwin:LIVE"
	a = &App{Now: fixtureNow, Host: func() contract.Host { return contract.Host{ID: &hostID, Basis: "probe"} }}
	out, errs, exit := cli(a, "services", "status", "--config", filepath.Join(t.TempDir(), "absent"))
	if out != "" || exit != contract.ExitConfig || decodeErrorLine(t, errs).Code != "config_not_ready" {
		t.Fatalf("runtime error: exit=%d stdout=%q stderr=%q", exit, out, errs)
	}
}

// TestFailuresWithAResultLeaveStdoutEmpty: the result still reaches the caller,
// on the stderr line before the error line.
func TestFailuresWithAResultLeaveStdoutEmpty(t *testing.T) {
	hostID := "darwin:LIVE"
	a := &App{Now: fixtureNow, Host: func() contract.Host { return contract.Host{ID: &hostID, Basis: "probe"} }}
	lint := []string{"config", "lint", "--config", t.TempDir()}
	out, errs, exit := cli(a, lint...)
	document, last, _ := strings.Cut(errs, "\n")
	if out != "" || exit != contract.ExitConfig {
		t.Fatalf("exit=%d stdout=%q", exit, out)
	}
	if line := decodeErrorLine(t, last); line.Code != "config_lint_failed" {
		t.Fatalf("last line: %+v", line)
	}
	if result := decodeObject(t, document+"\n")["result"].(map[string]any); len(result["diagnostics"].([]any)) == 0 {
		t.Fatalf("diagnostics lost: %s", document)
	}
	out, errs, exit = cli(a, append(lint, "--verbose")...)
	if object := decodeObject(t, errs); out != "" || exit != contract.ExitConfig || object["result"] == nil || object["request_id"] == nil {
		t.Fatalf("--verbose: exit=%d stdout=%q stderr=%q", exit, out, errs)
	}
	out, errs, exit = cli(a, append(lint, "--output", "text")...)
	lines := strings.SplitAfter(strings.TrimSuffix(errs, "\n"), "\n")
	if out != "" || exit != contract.ExitConfig || !strings.Contains(errs, "config_file_missing") || decodeErrorLine(t, lines[len(lines)-1]+"\n").Code != "config_lint_failed" {
		t.Fatalf("text: exit=%d stdout=%q stderr=%q", exit, out, errs)
	}
}

func TestManagedFilesStatusListsOnlyExceptions(t *testing.T) {
	const total = 68
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root, authority, home := t.TempDir(), t.TempDir(), t.TempDir()
	content := []byte("x\n")
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(content))
	writeManagedFilesConfigFixture(t, root, hostID, authority, filepath.Join(home, "f"), digest)
	references := map[string]any{}
	for i := 0; i < total; i++ {
		name := fmt.Sprintf("file-%02d", i)
		if err := os.WriteFile(filepath.Join(authority, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(authority, name), filepath.Join(home, name)); err != nil {
			t.Fatal(err)
		}
		references[name] = map[string]any{
			"source": map[string]any{"authority": "docs", "path": name, "kind": "regular_file", "sha256": digest, "max_bytes": 1024},
			"target": map[string]any{"path": filepath.Join(home, name), "kind": "symlink", "link_style": "absolute"},
			"expect": "current", "description": name,
		}
	}
	document, err := json.Marshal(map[string]any{
		"schema_version": "1.0", "host_id": hostID, "reviewed_at": "2026-08-24T00:00:00Z", "valid_until": "2027-08-24T00:00:00Z",
		"authorities": map[string]any{"docs": map[string]any{"kind": "directory", "root": authority}},
		"references":  references, "coverage": map[string]any{"min_current": total},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "managed-files", "managed-files.json"), document, 0o600); err != nil {
		t.Fatal(err)
	}
	a := &App{Now: func() time.Time { return now }, ManagedFiles: posix.New("test"), ManagedFilesSharedLock: func() (io.Closer, error) { return io.NopCloser(nil), nil }, Host: func() contract.Host { return contract.Host{ID: &hostID, Basis: "probe"} }}
	status := func(flags ...string) (string, map[string]any) {
		t.Helper()
		out, errs, exit := cli(a, append([]string{"managed-files", "status", "--config", root}, flags...)...)
		if exit != contract.ExitOK || errs != "" {
			t.Fatalf("exit=%d stderr=%q", exit, errs)
		}
		return out, decodeObject(t, out)["result"].(map[string]any)
	}

	healthy, result := status()
	t.Logf("healthy status with %d references: %d bytes: %s", total, len(healthy), healthy)
	if len(healthy) > 1024 || len(result["references"].([]any)) != 0 || result["healthy_omitted"] != float64(total) {
		t.Fatalf("healthy status is %d bytes: %s", len(healthy), healthy)
	}
	if want := map[string]any{"total": float64(total), "current": float64(total)}; !reflect.DeepEqual(result["counts"], want) {
		t.Fatalf("counts=%v want %v", result["counts"], want)
	}
	if err := os.Remove(filepath.Join(home, "file-07")); err != nil {
		t.Fatal(err)
	}
	_, result = status()
	rows := result["references"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["name"] != "file-07" || result["healthy_omitted"] != float64(total-1) {
		t.Fatalf("one missing link: %v", result)
	}
	_, result = status("--all")
	if _, omitted := result["healthy_omitted"]; omitted || len(result["references"].([]any)) != total {
		t.Fatalf("--all returned %d rows", len(result["references"].([]any)))
	}
	text, _, _ := cli(a, "managed-files", "status", "--config", root, "--output", "text")
	if !strings.HasPrefix(text, "managed-files status: ok\n") || !strings.Contains(text, "file-07") || json.Valid([]byte(text)) {
		t.Fatalf("text output:\n%s", text)
	}
}

func TestSecretAssuranceIsStatedOncePerBacking(t *testing.T) {
	common := map[string]contract.Constraint{"encrypted_at_rest": secrets.Implementation(true, "base")}
	odd := map[string]contract.Constraint{"encrypted_at_rest": secrets.Unknown("unverified")}
	rows := []secretReferenceResult{{Name: "a", Backing: "file", Assurance: common}, {Name: "b", Backing: "file", Assurance: common}, {Name: "c", Backing: "file", Assurance: odd}}
	shared := shareAssurance(rows)
	if len(shared) != 1 || !reflect.DeepEqual(shared["file"], common) || rows[0].Assurance != nil || rows[1].Assurance != nil || !reflect.DeepEqual(rows[2].Assurance, odd) {
		t.Fatalf("shared=%+v rows=%+v", shared, rows)
	}
}

// targetedServices answers only for the targets it is asked about, as a real
// supervisor adapter does.
type targetedServices struct{ fakeServicesAdapter }

func (f *targetedServices) Observe(targets []services.Target) (services.Snapshot, error) {
	snapshot := services.Snapshot{ObservedAt: f.snapshot.ObservedAt, Services: map[string]services.Observation{}}
	for _, target := range targets {
		snapshot.Services[target.Key()] = f.snapshot.Services[target.Key()]
	}
	return snapshot, nil
}

func TestServicesStatusPutsRecoveryBehindService(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := writeServicesConfig(t, hostID)
	adapter := &targetedServices{fakeServicesAdapter{snapshot: services.Snapshot{ObservedAt: now, Services: map[string]services.Observation{
		(services.Target{Name: "com.example.unlock", Domain: "gui"}).Key(): {Name: "com.example.unlock", State: "loaded", Activity: "waiting"},
		(services.Target{Name: "com.example.server", Domain: "gui"}).Key(): {Name: "com.example.server", State: "loaded", Activity: "waiting"},
	}}}}
	a := &App{Now: func() time.Time { return now }, Services: adapter, Host: func() contract.Host { return contract.Host{ID: &hostID, Basis: "probe"} }}
	out, errs, exit := cli(a, "services", "status", "--config", root)
	if exit != contract.ExitOK || errs != "" {
		t.Fatalf("exit=%d stderr=%q", exit, errs)
	}
	result := decodeObject(t, out)["result"].(map[string]any)
	rows := result["references"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["name"] != "server" || rows[0].(map[string]any)["orientation"] != nil || result["healthy_omitted"] != float64(1) {
		t.Fatalf("default status: %s", out)
	}
	// A named service is shown even when healthy, with its recovery detail.
	out, _, exit = cli(a, "services", "status", "--service", "unlock", "--config", root)
	rows = decodeObject(t, out)["result"].(map[string]any)["references"].([]any)
	if exit != contract.ExitOK || len(rows) != 1 || rows[0].(map[string]any)["name"] != "unlock" || rows[0].(map[string]any)["orientation"] == nil {
		t.Fatalf("--service unlock: %s", out)
	}
	out, errs, exit = cli(a, "services", "status", "--service", "nope", "--config", root)
	if line := decodeErrorLine(t, errs); out != "" || exit != contract.ExitConfig || line.Code != "service_reference_unknown" || !strings.Contains(line.Message, "nope") {
		t.Fatalf("--service nope: exit=%d stdout=%q %+v", exit, out, line)
	}

	orientation := serviceOrientation(root, &hostID)
	data, err := json.Marshal(orientation)
	if err != nil {
		t.Fatal(err)
	}
	if want := []any{map[string]any{"name": "server", "expect": "running"}, map[string]any{"name": "unlock", "expect": "loaded"}}; !reflect.DeepEqual(orientation["references"], want) || bytes.Contains(data, []byte("argv")) || bytes.Count(data, []byte("evidence")) != 1 {
		t.Fatalf("context orientation: %s", data)
	}
}
