package vcs

import (
	"bytes"
	"context"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
)

func TestSalvagePreflightUsesExactCaptureBounds(t *testing.T) {
	for _, kind := range []string{"deletion", "binary", "added", "combined"} {
		t.Run(kind, func(t *testing.T) {
			_, repo, run := salvageFixture(t)
			large := filepath.Join(repo, "large")
			if kind == "deletion" {
				if err := os.WriteFile(large, bytes.Repeat([]byte("source line\n"), 500000), 0600); err != nil {
					t.Fatal(err)
				}
				run("-C", repo, "add", "large")
				run("-C", repo, "commit", "-qm", "large source")
				if err := os.Remove(large); err != nil {
					t.Fatal(err)
				}
			} else {
				n := 4 << 20
				if kind == "combined" {
					n = 1 << 20
				}
				data := make([]byte, n)
				_, _ = rand.New(rand.NewSource(1)).Read(data)
				if err := os.WriteFile(large, []byte("base\n"), 0600); err != nil {
					t.Fatal(err)
				}
				run("-C", repo, "add", "large")
				run("-C", repo, "commit", "-qm", "binary base")
				if kind == "added" {
					large = filepath.Join(repo, "added")
				}
				if err := os.WriteFile(large, data, 0600); err != nil {
					t.Fatal(err)
				}
				if kind == "added" {
					run("-C", repo, "add", "added")
				}
				if kind == "combined" {
					p := filepath.Join(repo, "private-notes")
					if err := os.WriteFile(p, nil, 0600); err != nil {
						t.Fatal(err)
					}
					if err := os.Truncate(p, (62<<20)+(3<<18)); err != nil {
						t.Fatal(err)
					}
					patch, err := salvageGit(context.Background(), repo, "diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--")
					if err != nil || int64(len(patch))+(62<<20)+(3<<18) <= MaxSalvageBytes {
						t.Fatalf("fixture does not exceed combined capture bound: patch=%d err=%v", len(patch), err)
					}
				}
			}
			err := CheckSalvageContentContext(context.Background(), repo)
			if kind == "deletion" {
				if err != nil {
					t.Fatalf("deletion consumed patch budget: %v", err)
				}
				return
			}
			var failure *SalvagePreflightError
			if !errors.As(err, &failure) || failure.Indeterminate() {
				t.Fatalf("missing definite refusal: %v", err)
			}
			want := "4 MiB"
			if kind == "combined" {
				want = "64 MiB"
			} else if !errors.Is(err, boundedexec.ErrOutputLimit) {
				t.Fatalf("not actual Git output limit: %v", err)
			}
			if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private-notes") || strings.Contains(err.Error(), "source line") {
				t.Fatalf("unsafe diagnostic: %v", err)
			}
		})
	}
}

func TestSalvagePreflightFreshReadAndFinalCapture(t *testing.T) {
	root, repo, run := salvageFixture(t)
	dirty := filepath.Join(root, "dirty")
	run("-C", repo, "worktree", "add", "-qb", "dirty", dirty)
	if err := CheckSalvageContentContext(context.Background(), dirty); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dirty, "notes")
	if err := os.WriteFile(path, []byte("private source"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckSalvageContentContext(context.Background(), dirty); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, MaxSalvageBytes+1); err != nil {
		t.Fatal(err)
	}
	if err := CheckSalvageContentContext(context.Background(), dirty); err == nil {
		t.Fatal("stale preflight reused")
	}
	archive := filepath.Join(root, "salvage")
	if _, err := RemoveLinkedJudgedSalvagingContext(context.Background(), dirty, archive, time.Now(), SalvageOptions{}); err == nil {
		t.Fatal("growth after preflight reached removal")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("source lost", err)
	}
	if err := os.WriteFile(path, []byte("small again"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckSalvageContentContext(context.Background(), dirty); err != nil {
		t.Fatal("failure cached", err)
	}
}

func TestSalvagePreflightUnsupportedAndCancelled(t *testing.T) {
	_, repo, run := salvageFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := CheckSalvageContentContext(ctx, repo); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	if err := os.Symlink("tracked.txt", filepath.Join(repo, "secret-name")); err != nil {
		t.Fatal(err)
	}
	if err := CheckSalvageContentContext(context.Background(), repo); err == nil || !strings.Contains(err.Error(), "nonregular") || strings.Contains(err.Error(), "secret-name") {
		t.Fatalf("symlink accepted or leaked: %v", err)
	}
	if err := os.Remove(filepath.Join(repo, "secret-name")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("staged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("-C", repo, "add", "tracked.txt")
	if err := CheckSalvageContentContext(context.Background(), repo); err != nil {
		t.Fatal("staged-only capture refused", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("unstaged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckSalvageContentContext(context.Background(), repo); err == nil {
		t.Fatal("split staged content accepted")
	}
}

func TestSalvagePreflightDoesNotExecuteTrackedFilter(t *testing.T) {
	root, repo, run := salvageFixture(t)
	marker := filepath.Join(root, "helper-executed")
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("tracked.txt filter=private\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("-C", repo, "config", "filter.private.clean", "/usr/bin/touch "+marker)
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("changed private source\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckSalvageContentContext(context.Background(), repo); err == nil {
		t.Fatal("active filter admitted")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("preflight executed repository helper: %v", err)
	}
}

func TestSalvageRefusesDeletedPathNotRepresentableInManifest(t *testing.T) {
	_, repo, run := salvageFixture(t)
	rel := "deleted-" + string([]byte{0xff})
	full := filepath.Join(repo, rel)
	if err := os.WriteFile(full, []byte("base"), 0600); err != nil {
		if errors.Is(err, syscall.EILSEQ) {
			t.Skip("filesystem rejects non-UTF-8 names")
		}
		t.Fatal(err)
	}
	run("-C", repo, "add", "--", rel)
	run("-C", repo, "commit", "-qm", "non-UTF-8 tracked name")
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}
	if _, err := captureLocalContent(context.Background(), repo); err == nil {
		t.Fatal("lossy JSON deletion path accepted")
	}
	if err := CheckSalvageContentContext(context.Background(), repo); err == nil {
		t.Fatal("preflight admitted lossy deletion metadata")
	}
}
