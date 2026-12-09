package judgment

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostctl/internal/changestamp"
	"hostctl/internal/vcs/gittool"
)

func contentFixture(t *testing.T) (string, func(...string) string) {
	t.Helper()
	root := t.TempDir()
	main := filepath.Join(root, "main")
	tree := filepath.Join(root, "tree")
	runAt := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runAt(root, "init", "-q", main)
	os.WriteFile(filepath.Join(main, "source.txt"), []byte("base\n"), 0600)
	runAt(main, "add", "source.txt")
	runAt(main, "commit", "-qm", "base")
	runAt(main, "worktree", "add", "-qb", "task", tree)
	return tree, func(args ...string) string { return runAt(tree, args...) }
}

func TestSnapshotSettleErrorsKeepTheirMeaning(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.Canceled, "local content probe was cancelled"},
		{context.DeadlineExceeded, "local content probe was cancelled"},
		{changestamp.ErrUnsettled, "local content changed during capture"},
		{changestamp.ErrNoChangeTime, "local content changed during capture"},
		{fs.ErrPermission, "local content is unreadable"},
	} {
		if got := snapshotObservationError(tc.err); got == nil || got.Error() != tc.want {
			t.Fatalf("%v: %v", tc.err, got)
		}
	}
}

func TestSnapshotBindsSameStatusSameLengthDirtyContent(t *testing.T) {
	for _, kind := range []string{"tracked", "untracked", "nested_untracked"} {
		t.Run(kind, func(t *testing.T) {
			tree, _ := contentFixture(t)
			name := "source.txt"
			if kind == "untracked" {
				name = "draft.txt"
			}
			if kind == "nested_untracked" {
				name = "nested/draft.txt"
				os.Mkdir(filepath.Join(tree, "nested"), 0700)
			}
			path := filepath.Join(tree, name)
			os.WriteFile(path, []byte("first\n"), 0600)
			stamp := time.Now().Add(-48 * time.Hour)
			os.Chtimes(tree, stamp, stamp)
			before, err := Snapshot(context.Background(), tree)
			if err != nil {
				t.Fatal(err)
			}
			os.WriteFile(path, []byte("later\n"), 0600)
			os.Chtimes(tree, stamp, stamp)
			after, err := Snapshot(context.Background(), tree)
			if err != nil {
				t.Fatal(err)
			}
			if before.Status != after.Status || before.DirectoryMtime != after.DirectoryMtime {
				t.Fatal("fixture did not preserve old weak binding")
			}
			if before.StateDigest == after.StateDigest {
				t.Fatal("same-status changed content retained its admission")
			}
			stable, err := Snapshot(context.Background(), tree)
			if err != nil || stable.StateDigest != after.StateDigest {
				t.Fatalf("unchanged capture was unstable: %v", err)
			}
		})
	}
}

func TestLocalDigestBindsStagedAndUnstagedSplit(t *testing.T) {
	tree, run := contentFixture(t)
	path := filepath.Join(tree, "source.txt")
	os.WriteFile(path, []byte("stage-a\n"), 0600)
	run("add", "source.txt")
	os.WriteFile(path, []byte("working\n"), 0600)
	admin := run("rev-parse", "--absolute-git-dir")
	status, err := snapshotStatus(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	first, err := localContentDigest(context.Background(), tree, admin, status)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, []byte("stage-b\n"), 0600)
	run("add", "source.txt")
	os.WriteFile(path, []byte("working\n"), 0600)
	againStatus, err := snapshotStatus(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	second, err := localContentDigest(context.Background(), tree, admin, againStatus)
	if err != nil {
		t.Fatal(err)
	}
	if string(status) != string(againStatus) || first == second {
		t.Fatal("different staged bytes with the same working file and MM status were not bound")
	}
}

func TestSnapshotFailsClosedOnUnsupportedLocalContent(t *testing.T) {
	for _, kind := range []string{"symlink", "overflow", "assume_unchanged", "skip_worktree", "split_index"} {
		t.Run(kind, func(t *testing.T) {
			tree, run := contentFixture(t)
			switch kind {
			case "symlink":
				if err := os.Symlink("source.txt", filepath.Join(tree, "draft")); err != nil {
					t.Fatal(err)
				}
			case "overflow":
				f, err := os.Create(filepath.Join(tree, "draft"))
				if err != nil {
					t.Fatal(err)
				}
				if err := f.Truncate(maxSnapshotContent + 1); err != nil {
					t.Fatal(err)
				}
				f.Close()
			case "assume_unchanged":
				run("update-index", "--assume-unchanged", "source.txt")
				os.WriteFile(filepath.Join(tree, "source.txt"), []byte("work\n"), 0600)
			case "skip_worktree":
				run("update-index", "--skip-worktree", "source.txt")
				os.WriteFile(filepath.Join(tree, "source.txt"), []byte("work\n"), 0600)
			case "split_index":
				run("update-index", "--split-index")
			}
			if _, err := Snapshot(context.Background(), tree); err == nil {
				t.Fatal("unsupported private content was admitted")
			}
			e := Collect(context.Background(), tree, map[string]error{})
			if !strings.HasPrefix(e.Problem, "local evidence unavailable: ") {
				t.Fatalf("controlled refusal was hidden: %+v", e)
			}
		})
	}
}

func TestSnapshotDescriptorRejectsMutationsAndParentLinks(t *testing.T) {
	root := t.TempDir()
	// Git omits FIFOs from status. The descriptor reader must still reject
	// one when an enumerated path changes to a special file before capture.
	if err := makeSnapshotFIFO(filepath.Join(root, "fifo")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := snapshotFile(context.Background(), root, "fifo", maxSnapshotContent, false, nil); err == nil {
		t.Fatal("special file was accepted by the descriptor reader")
	}
	path := filepath.Join(root, "draft")
	os.WriteFile(path, []byte("first"), 0600)
	before, _ := os.Stat(path)
	_, _, _, _, err := snapshotFile(context.Background(), root, "draft", maxSnapshotContent, false, func(*os.File) error {
		if err := os.WriteFile(path, []byte("later"), 0600); err != nil {
			return err
		}
		return os.Chtimes(path, before.ModTime(), before.ModTime())
	})
	if err == nil {
		t.Fatal("same-size write with restored mtime was accepted during descriptor capture")
	}
	target := t.TempDir()
	os.WriteFile(filepath.Join(target, "draft"), []byte("private"), 0600)
	os.Symlink(target, filepath.Join(root, "linked"))
	if _, _, _, _, err := snapshotFile(context.Background(), root, "linked/draft", maxSnapshotContent, false, nil); err == nil {
		t.Fatal("parent symlink was followed")
	}
}

func TestSnapshotDoesNotExecuteRepositoryDiffOrCleanHelpers(t *testing.T) {
	tree, run := contentFixture(t)
	marker := filepath.Join(t.TempDir(), "executed")
	helper := filepath.Join(t.TempDir(), "helper")
	os.WriteFile(helper, []byte("#!/bin/sh\n: > '"+marker+"'\nexit 0\n"), 0700)
	run("config", "diff.external", helper)
	run("config", "filter.custom.clean", helper)
	run("config", "filter.custom.process", helper)
	// Activate the filter for an already tracked file. Its helper would erase
	// the observed content and leave a marker if a native status ran it.
	os.WriteFile(filepath.Join(tree, ".gitattributes"), []byte("source.txt filter=custom\n"), 0600)
	run("-c", "filter.custom.clean=", "-c", "filter.custom.process=", "add", ".gitattributes")
	os.WriteFile(filepath.Join(tree, "source.txt"), []byte("dirty\n"), 0600)
	if _, err := Snapshot(context.Background(), tree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("repository helper executed")
	}
}

func TestSnapshotDetectsContentWithMinimalStatConfiguration(t *testing.T) {
	tree, run := contentFixture(t)
	run("config", "core.trustctime", "false")
	run("config", "core.checkStat", "minimal")
	run("config", "core.ignorestat", "true")
	before, err := Snapshot(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(tree, "source.txt")
	stamp, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, []byte("work\n"), 0600)
	os.Chtimes(path, stamp.ModTime(), stamp.ModTime())
	after, err := Snapshot(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	if before.StateDigest == after.StateDigest || !strings.Contains(after.Status, "source.txt") {
		t.Fatal("minimal-stat configuration hid raw tracked content changes")
	}
}
