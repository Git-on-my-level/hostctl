package darwinapfs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func gitObjectGarbageAdapter() *Adapter {
	return &Adapter{ApplyRunner: ExecApplyProbeRunner{}, ApplyToolProbe: func(context.Context, string) error { return nil }, Now: time.Now, Timeout: 10 * time.Second}
}

// A temp pack inside a real object store fails the generic probe, because Git
// refuses work-tree discovery inside .git, and passes the garbage probe.
func TestGitObjectGarbageProbeAcceptsTempPackTheGenericProbeRefuses(t *testing.T) {
	// The apply probe runs lsofPath (/usr/sbin/lsof on macOS) by absolute path,
	// so the test needs that exact binary, not whatever lsof is on PATH.
	if _, err := os.Stat(lsofPath); err != nil {
		t.Skipf("%s unavailable: %v", lsofPath, err)
	}
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(gitPath, "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	pack := filepath.Join(repo, ".git", "objects", "pack")
	if err := os.MkdirAll(pack, 0o755); err != nil {
		t.Fatal(err)
	}
	garbage := filepath.Join(pack, "tmp_pack_abc123")
	if err := os.WriteFile(garbage, []byte("partial pack"), 0o444); err != nil {
		t.Fatal(err)
	}
	a := gitObjectGarbageAdapter()
	if v := a.ProbeApplySafety(garbage); v.Safe {
		t.Fatalf("generic probe unexpectedly passed inside .git: %+v", v)
	}
	if v := a.ProbeGitObjectGarbageApplySafety(context.Background(), garbage); !v.Safe || v.Code != "apply_safety_git_object_garbage" {
		t.Fatalf("garbage probe = %+v", v)
	}

	outside := filepath.Join(repo, ".git", "objects", "tmp_pack_elsewhere")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if v := a.ProbeGitObjectGarbageApplySafety(context.Background(), outside); v.Safe || v.Code != "git_target_scope_ambiguous" {
		t.Fatalf("file outside objects/pack = %+v", v)
	}
	dir := filepath.Join(pack, "tmp_pack_dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if v := a.ProbeGitObjectGarbageApplySafety(context.Background(), dir); v.Safe || v.Code != "git_target_scope_ambiguous" {
		t.Fatalf("directory = %+v", v)
	}
	if v := a.ProbeGitObjectGarbageApplySafety(context.Background(), filepath.Join(pack, "missing")); v.Safe || v.Code != "apply_probe_lstat_failed" {
		t.Fatalf("missing = %+v", v)
	}

	held, err := os.Open(garbage)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if v := a.ProbeGitObjectGarbageApplySafety(context.Background(), garbage); v.Safe || v.Code != "open_handle_present" {
		t.Fatalf("open handle = %+v", v)
	}
}
