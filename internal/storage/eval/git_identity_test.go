package eval

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestGitSentinelsUseNativeGitWithoutPATH(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"--no-optional-locks", "-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture git: %v: %s", err, out)
		}
	}
	run("init", "--quiet")
	candidate := filepath.Join(root, "cache")
	if err := os.Mkdir(candidate, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("cache/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	for _, kind := range []string{"git_ignored", "git_tracked_empty"} {
		good, _, err := evaluateSentinel(context.Background(), candidate, config.Class{}, config.Sentinel{Type: kind})
		if err != nil || !good {
			t.Fatalf("%s failed with empty PATH: verdict=%v err=%v", kind, good, err)
		}
	}
	if err := os.WriteFile(filepath.Join(candidate, "tracked.txt"), []byte("tracked fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "--force", "--", "cache/tracked.txt")
	good, _, err := evaluateSentinel(context.Background(), candidate, config.Class{}, config.Sentinel{Type: "git_tracked_empty"})
	if err != nil || good {
		t.Fatalf("tracked candidate must remain refused: verdict=%v err=%v", good, err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	good, _, err = evaluateSentinel(context.Background(), candidate, config.Class{}, config.Sentinel{Type: "git_ignored"})
	if err != nil || good {
		t.Fatalf("nonignored candidate must remain refused: verdict=%v err=%v", good, err)
	}
}
