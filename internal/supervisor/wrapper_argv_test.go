package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestSupervisorWrapperArgvLaunchdUserAndRunAssociation(t *testing.T) {
	home := t.TempDir()
	paths := HostPaths(home, "/Users/david/.local/bin/hostctl", "/Users/david/config/hosts/m1-mac-studio")
	spec := config.Supervisor{
		Schedule: config.Schedule{Hour: 4, Minute: 15},
		WrapperArgv: []string{
			"/usr/bin/python3",
			"/Users/david/Library/Application Support/hostctl/config-source/checkout/shared/fleet-run/fleet-run",
			"m1.hostctl.storage-auto",
			"--",
		},
	}
	runner := &fakeRunner{}
	adapter := New("darwin", runner)
	artifacts, err := adapter.Derive(spec, paths)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	if len(artifacts) != 1 {
		t.Fatalf("artifacts=%d, want 1", len(artifacts))
	}
	wantArgv := []string{
		"/usr/bin/python3",
		"/Users/david/Library/Application Support/hostctl/config-source/checkout/shared/fleet-run/fleet-run",
		"m1.hostctl.storage-auto",
		"--",
		paths.Binary,
		"--config",
		paths.Config,
		"storage",
		"auto",
	}
	gotArgv, ok := launchdProgramArguments(artifacts[0].Content)
	if !ok || !equalStrings(gotArgv, wantArgv) {
		t.Fatalf("launchdProgramArguments = %v (ok=%v), want %v", gotArgv, ok, wantArgv)
	}
	if err := os.MkdirAll(filepath.Dir(artifacts[0].Path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifacts[0].Path, []byte(artifacts[0].Content), 0o600); err != nil {
		t.Fatal(err)
	}
	if gotDrift := drift(artifacts); len(gotDrift) != 0 {
		t.Fatalf("expected zero drift when derived wrapped plist is installed, got %+v", gotDrift)
	}

	// Simulate launchctl print matching the wrapped ProgramArguments.
	var argLines strings.Builder
	for _, a := range wantArgv {
		argLines.WriteString("\t\t")
		argLines.WriteString(a)
		argLines.WriteByte('\n')
	}
	printOut := "gui/502/dev.hostctl.storage-auto = {\n\tpath = " + artifacts[0].Path + "\n\tprogram = " + wantArgv[0] + "\n\targuments = {\n" + argLines.String() + "\t}\n}\n"
	runner.replies = map[string]struct {
		out string
		err error
	}{
		"launchctl print gui/502/dev.hostctl.storage-auto": {out: printOut},
	}
	if err := requireLaunchdLoadedAssociation(runner, "gui/502/dev.hostctl.storage-auto", artifacts[0], paths); err != nil {
		t.Fatalf("requireLaunchdLoadedAssociation failed for valid wrapped unit: %v", err)
	}
}

func TestSupervisorWrapperArgvSystemdAndSystemDerivation(t *testing.T) {
	home := "/home/tester"
	paths := HostPaths(home, "/usr/local/bin/hostctl", "/etc/hostctl/hosts/node-01")
	spec := config.Supervisor{
		Schedule:    config.Schedule{Hour: 3, Minute: 30},
		WrapperArgv: []string{"/usr/bin/python3", "/opt/fleet-run/fleet-run", "node.storage-auto", "--"},
	}

	// User systemd
	sysAdapter := New("linux", &fakeRunner{})
	artifacts, err := sysAdapter.Derive(spec, paths)
	if err != nil {
		t.Fatalf("systemd Derive: %v", err)
	}
	wantExec := `ExecStart="/usr/bin/python3" "/opt/fleet-run/fleet-run" "node.storage-auto" "--" "/usr/local/bin/hostctl" --config "/etc/hostctl/hosts/node-01" storage auto`
	if !strings.Contains(artifacts[0].Content, wantExec) {
		t.Fatalf("systemd service missing wrapped ExecStart:\n%s", artifacts[0].Content)
	}
	wantArgv := storageAutoArgv(spec, paths)
	execProp := "{ path=/usr/bin/python3 ; argv[]=/usr/bin/python3 /opt/fleet-run/fleet-run node.storage-auto -- /usr/local/bin/hostctl --config /etc/hostctl/hosts/node-01 storage auto ; ignore_errors=no }"
	if !systemdExecStartMatches(execProp, wantArgv) {
		t.Fatalf("systemdExecStartMatches failed for wrapped argv %v", wantArgv)
	}
	// Literal wrapper executable or argument containing "argv[]=" or spaces must still match.
	specEq := spec
	specEq.WrapperArgv = []string{"/opt/argv[]=runner", "--flag=argv[]=x"}
	wantEq := storageAutoArgv(specEq, paths)
	execPropEq := "{ path=/opt/argv[]=runner ; argv[]=/opt/argv[]=runner --flag=argv[]=x /usr/local/bin/hostctl --config /etc/hostctl/hosts/node-01 storage auto ; ignore_errors=no }"
	if !systemdExecStartMatches(execPropEq, wantEq) {
		t.Fatalf("systemdExecStartMatches failed for argv[]= token in wrapper: %v", wantEq)
	}
	specSpace := spec
	specSpace.WrapperArgv = []string{"/opt/My Tools/runner", "--"}
	wantSpace := storageAutoArgv(specSpace, paths)
	execPropSpace := `{ path=/opt/My Tools/runner ; argv[]="/opt/My Tools/runner" -- /usr/local/bin/hostctl --config /etc/hostctl/hosts/node-01 storage auto ; ignore_errors=no }`
	if !systemdExecStartMatches(execPropSpace, wantSpace) {
		t.Fatalf("systemdExecStartMatches failed for unquoted spaced path in wrapper: %v", wantSpace)
	}

	// System derivation (darwin + linux)
	owner := SystemOwner{Name: "omibot", UID: 503, GID: 20, Home: home}
	darwinSys, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatalf("DeriveSystemStorage darwin: %v", err)
	}
	gotArgv, ok := launchdProgramArguments(darwinSys[0].Content)
	if !ok || !equalStrings(gotArgv, wantArgv) {
		t.Fatalf("darwin system ProgramArguments = %v (ok=%v), want %v", gotArgv, ok, wantArgv)
	}

	linuxSys, err := DeriveSystemStorage("linux", spec, paths, owner)
	if err != nil {
		t.Fatalf("DeriveSystemStorage linux: %v", err)
	}
	if !strings.Contains(linuxSys[0].Content, wantExec) {
		t.Fatalf("linux system service missing wrapped ExecStart:\n%s", linuxSys[0].Content)
	}

	// User systemd rejects systemd specifiers/backslashes in wrapper_argv.
	badSpec := spec
	badSpec.WrapperArgv = []string{"/usr/bin/python3", "%h/fleet-run"}
	if _, err := sysAdapter.Derive(badSpec, paths); err == nil {
		t.Fatalf("expected systemd user Derive to reject %% specifier in wrapper_argv")
	}

	// Claims publisher and judgment units must NOT inherit storage-auto's wrapper_argv
	// (nor rewrite wrapper args containing "storage-auto").
	wrappedSpec := config.Supervisor{
		Schedule:    config.Schedule{Hour: 4, Minute: 15},
		WrapperArgv: []string{"/usr/bin/python3", "/opt/fleet-run/fleet-run", "m1.hostctl.storage-auto", "--"},
	}
	for _, goos := range []string{"darwin", "linux"} {
		base := New(goos, &fakeRunner{})
		claimsUnits, err := WithClaimsPublisher(base, base, 5).Derive(wrappedSpec, paths)
		if err != nil {
			t.Fatalf("%s claims Derive: %v", goos, err)
		}
		for _, u := range claimsUnits {
			if strings.Contains(u.Name, "storage-claims") && strings.Contains(u.Content, "fleet-run") {
				t.Fatalf("%s claims unit leaked wrapper_argv:\n%s", goos, u.Content)
			}
			if strings.Contains(u.Name, "storage-auto") && !strings.Contains(u.Name, ".timer") && !strings.Contains(u.Content, "m1.hostctl.storage-auto") {
				t.Fatalf("%s storage-auto unit missing wrapper_argv:\n%s", goos, u.Content)
			}
		}

		judgeUnits, err := WithJudgment(base, false).Derive(wrappedSpec, paths)
		if err != nil {
			t.Fatalf("%s judgment Derive: %v", goos, err)
		}
		for _, u := range judgeUnits {
			if strings.Contains(u.Name, "storage-judge") && strings.Contains(u.Content, "fleet-run") {
				t.Fatalf("%s judge unit leaked wrapper_argv:\n%s", goos, u.Content)
			}
		}
	}
}
