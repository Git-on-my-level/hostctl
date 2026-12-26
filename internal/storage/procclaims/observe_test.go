package procclaims

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeProc struct {
	cwd, root, cmdline, environ, stat string
	noCwd                             bool
	mode                              os.FileMode
}

func writeFakeProc(t *testing.T, procs map[string]fakeProc) string {
	t.Helper()
	root := t.TempDir()
	for pid, p := range procs {
		dir := filepath.Join(root, pid)
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if !p.noCwd {
			if err := os.Symlink(p.cwd, filepath.Join(dir, "cwd")); err != nil {
				t.Fatal(err)
			}
		}
		rootLink := p.root
		if rootLink == "" {
			rootLink = "/"
		}
		if err := os.Symlink(rootLink, filepath.Join(dir, "root")); err != nil {
			t.Fatal(err)
		}
		stat := p.stat
		if stat == "" {
			stat = pid + " (proc name) S 1 1"
		}
		for name, value := range map[string]string{"cmdline": p.cmdline, "environ": p.environ, "stat": stat} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0644); err != nil {
				t.Fatal(err)
			}
		}
		if p.mode != 0 {
			if err := os.Chmod(dir, p.mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0755) })
		}
	}
	// Non-process entries must be ignored.
	if err := os.WriteFile(filepath.Join(root, "uptime"), []byte("1"), 0644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestObserveProcFSReportsCwdRootAndBuildPaths(t *testing.T) {
	work := t.TempDir()
	proc := writeFakeProc(t, map[string]fakeProc{
		"10": {cwd: filepath.Join(work, "a"), cmdline: "bash\x00"},
		"11": {cwd: "/", cmdline: "go\x00build\x00-C\x00" + filepath.Join(work, "b") + "\x00-o\x00out\x00"},
		"12": {cwd: "/srv", root: filepath.Join(work, "jail"), cmdline: "sh\x00"},
		"13": {cwd: "/", cmdline: "", environ: ""}, // kernel thread
		"14": {cwd: filepath.Join(work, "gone") + " (deleted)", cmdline: "x\x00"},
		"15": {cwd: "/", cmdline: "cargo\x00build\x00", environ: "CARGO_TARGET_DIR=" + filepath.Join(work, "target") + "\x00"},
	})
	obs, err := ObserveProcFS(context.Background(), proc, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	if obs.Listed != 6 || obs.Inspected != 6 || obs.Exited != 0 || obs.NotVisible != 0 {
		t.Fatalf("counts: %+v", obs)
	}
	paths := map[int]string{}
	for _, p := range obs.Processes {
		paths[p.PID] = strings.Join(p.Paths, ",")
	}
	for pid, want := range map[int]string{
		10: filepath.Join(work, "a"),
		11: filepath.Join(work, "b"),
		12: filepath.Join(work, "jail"),
		14: filepath.Join(work, "gone"),
		15: filepath.Join(work, "target"),
	} {
		if !strings.Contains(paths[pid], want) {
			t.Fatalf("pid %d paths %q missing %q", pid, paths[pid], want)
		}
	}
	if !strings.Contains(paths[11], filepath.Join(work, "b", "out")) {
		t.Fatalf("-o after -C is relative to the changed base: %q", paths[11])
	}
	if paths[13] != "/" {
		t.Fatalf("kernel thread: %q", paths[13])
	}
}

func TestObserveProcFSSkipsOnlyVerifiedExits(t *testing.T) {
	work := t.TempDir()
	proc := writeFakeProc(t, map[string]fakeProc{
		"20": {cwd: work, cmdline: "a\x00"},
		"21": {noCwd: true, cmdline: "a\x00", stat: "21 (z (odd) name) Z 1 1"},
	})
	obs, err := ObserveProcFS(context.Background(), proc, os.Geteuid())
	if err != nil || obs.Exited != 1 || obs.Inspected != 1 {
		t.Fatalf("zombie: %+v %v", obs, err)
	}
	// A live process whose cwd cannot be read is not an exit.
	proc = writeFakeProc(t, map[string]fakeProc{"22": {noCwd: true, cmdline: "a\x00"}})
	if _, err := ObserveProcFS(context.Background(), proc, os.Geteuid()); err == nil {
		t.Fatal("unreadable live process was skipped")
	}
}

func TestObserveProcFSRefusals(t *testing.T) {
	work := t.TempDir()
	if _, err := ObserveProcFS(context.Background(), filepath.Join(work, "missing"), os.Geteuid()); err == nil {
		t.Fatal("missing process table was accepted")
	}
	for name, p := range map[string]fakeProc{
		"unterminated argv":    {cwd: work, cmdline: "a"},
		"unterminated environ": {cwd: work, cmdline: "a\x00", environ: "CARGO_TARGET_DIR=x"},
		"relative cwd":         {cwd: "relative", cmdline: "a\x00"},
		"malformed stat":       {noCwd: true, cmdline: "a\x00", stat: "garbage"},
	} {
		proc := writeFakeProc(t, map[string]fakeProc{"30": p})
		if _, err := ObserveProcFS(context.Background(), proc, os.Geteuid()); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	proc := writeFakeProc(t, map[string]fakeProc{"31": {cwd: work, cmdline: "a\x00"}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ObserveProcFS(ctx, proc, os.Geteuid()); err == nil {
		t.Fatal("cancelled observation reported success")
	}
}

func TestObserveProcFSPermissionDependsOnPrivilege(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	work := t.TempDir()
	proc := writeFakeProc(t, map[string]fakeProc{"40": {cwd: work, cmdline: "a\x00", mode: 0600}})
	// A privileged caller is permitted to read everything: fail closed.
	if _, err := ObserveProcFS(context.Background(), proc, 0); err == nil {
		t.Fatal("a process a privileged caller could not read was skipped")
	}
	// A process the kernel denies an unprivileged caller is outside what it
	// can see, whoever owns it: the caller's own `systemd --user` is one.
	for _, euid := range []int{os.Geteuid(), os.Geteuid() + 1} {
		obs, err := ObserveProcFS(context.Background(), proc, euid)
		if err != nil || obs.NotVisible != 1 || obs.Inspected != 0 {
			t.Fatalf("euid %d: %+v %v", euid, obs, err)
		}
	}
}

func TestObservedPathsRefuseRedactedCargo(t *testing.T) {
	p := process{cwd: "/w", argv: []string{"cargo", "build"}, envRedacted: true}
	if _, err := p.observedPaths(); err == nil {
		t.Fatal("redacted Cargo environment was observed as complete")
	}
}

func TestObserveProcFSRefusesZombieLeaderWithRemainingTasks(t *testing.T) {
	proc := writeFakeProc(t, map[string]fakeProc{
		"23": {noCwd: true, cmdline: "a\x00", stat: "23 (leader) Z 1 1"},
	})
	for _, tid := range []string{"23", "24"} {
		if err := os.MkdirAll(filepath.Join(proc, "23", "task", tid), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ObserveProcFS(context.Background(), proc, os.Geteuid()); err == nil {
		t.Fatal("zombie leader with live sibling thread was skipped as exited")
	}
}
