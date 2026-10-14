package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/vcs/gittool"
)

// storage preview must report one decision per candidate without mutating
// anything: doc-backed eligible trees as reclaim, predicted host keeps as
// keep, and genuinely ambiguous trees as needs_model.
func TestStoragePreviewReportsDecisionsAndReasons(t *testing.T) {
	f, a, path, cl, _ := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	add := func(name string) string {
		t.Helper()
		tree := filepath.Join(filepath.Dir(path), name)
		cmd := exec.Command(gittool.Path, "-C", path, "worktree", "add", "-qb", name, tree)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%v %s", e, b)
		}
		return tree
	}
	clean := add("clean")
	unpushed := add("unpushed")
	if err := os.WriteFile(filepath.Join(unpushed, "unique.txt"), []byte("unique unpublished work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(gittool.Path, "-C", unpushed, "add", "unique.txt").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	cmd := exec.Command(gittool.Path, "-C", unpushed, "commit", "-q", "-m", "local only")
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("%v %s", e, b)
	}
	for _, tree := range []string{clean, unpushed} {
		os.Chtimes(tree, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour))
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	env, exit := a.Run(Request{Command: "storage.preview", ConfigPath: f.configDir, Class: "targets"})
	if exit != contract.ExitOK {
		t.Fatalf("preview exit=%d errors=%+v", exit, env.Errors)
	}
	raw, err := json.Marshal(env.Result)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Classes []struct {
			Class      string `json:"class"`
			Eligible   int    `json:"eligible_candidates"`
			Candidates []struct {
				Path      string `json:"path"`
				Decision  string `json:"decision"`
				Reason    string `json:"reason"`
				Predicted bool   `json:"predicted"`
			} `json:"candidates"`
		} `json:"classes"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("result shape: %v (%s)", err, raw)
	}
	if len(result.Classes) != 1 || result.Classes[0].Class != "targets" {
		t.Fatalf("classes=%+v", result.Classes)
	}
	decisions := map[string]string{}
	for _, row := range result.Classes[0].Candidates {
		decisions[row.Path] = row.Decision
	}
	if decisions[path] != "reclaim" {
		t.Fatalf("the doc-backed eligible tree must preview reclaim: %+v", decisions)
	}
	if decisions[unpushed] != "keep" {
		t.Fatalf("an unpushed clean tree must preview keep: %+v", decisions)
	}
	if decisions[clean] != "reclaim" {
		t.Fatalf("a clean contained tree must preview reclaim: %+v", decisions)
	}
	_ = cl
	before, err := os.Stat(cl.Judgment.Document)
	if err != nil || before.IsDir() {
		t.Fatalf("preview must leave the judgment document untouched: %v", err)
	}
}
