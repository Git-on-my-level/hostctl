package darwinapfs

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

// ignoredCopiesFixture is a linked worktree with a committed ignore rule for
// app/.env and app/.dev.env, plus the primary checkout it belongs to.
func ignoredCopiesFixture(t *testing.T) (primary, worktree string) {
	t.Helper()
	worktree = newLinkedWorktreeProbeFixture(t)
	primary = filepath.Join(filepath.Dir(worktree), "main")
	writeFixtureFile(t, filepath.Join(primary, ".gitignore"), "app/.env\napp/.dev.env\n")
	if err := os.MkdirAll(filepath.Join(primary, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(primary, "app", "main.txt"), "source\n")
	gitRun(t, primary, "add", ".gitignore", "app/main.txt")
	gitRun(t, primary, "commit", "-qm", "ignore env")
	gitRun(t, primary, "push", "-q", "origin", "HEAD:refs/heads/main")
	gitRun(t, worktree, "merge", "-q", "--ff-only", "origin/main")
	gitRun(t, worktree, "push", "-q", "origin", "HEAD:refs/heads/topic")
	return primary, worktree
}

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func probeWithCopies(worktree string, judged bool) model.ApplySafety {
	return newQuiet().ProbeWorktreeApplySafetyOptions(context.Background(), worktree, model.WorktreeSafetyOptions{Remote: "origin", Judged: judged, IgnoredCopiesOfPrimary: true})
}

func TestIgnoredCredentialIdenticalToPrimaryDoesNotKeepWorktree(t *testing.T) {
	requireDarwinProbeTools(t)
	primary, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(primary, "app", ".env"), "TOKEN=shared\n")
	writeFixtureFile(t, filepath.Join(worktree, "app", ".env"), "TOKEN=shared\n")

	if verdict := newQuiet().ProbeWorktreeApplySafety(worktree, "origin"); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("without the opt-in the credential must still refuse: %+v", verdict)
	}
	for _, judged := range []bool{false, true} {
		if verdict := probeWithCopies(worktree, judged); !verdict.Safe {
			t.Fatalf("judged=%v: identical copy of primary refused: %+v", judged, verdict)
		}
	}
}

func TestIgnoredCredentialThatDiffersFromPrimaryStillKeepsWorktree(t *testing.T) {
	requireDarwinProbeTools(t)
	primary, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(primary, "app", ".env"), "TOKEN=primary\n")
	writeFixtureFile(t, filepath.Join(worktree, "app", ".env"), "TOKEN=unique\n")
	if verdict := probeWithCopies(worktree, true); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("a credential unique to the worktree was waived: %+v", verdict)
	}
}

func TestIgnoredCredentialAbsentFromPrimaryStillKeepsWorktree(t *testing.T) {
	requireDarwinProbeTools(t)
	_, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(worktree, "app", ".env"), "TOKEN=only-here\n")
	if verdict := probeWithCopies(worktree, true); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("a credential with no primary counterpart was waived: %+v", verdict)
	}
}

func TestIgnoredCredentialSymlinkOutsideTreeHoldsNothingUnique(t *testing.T) {
	requireDarwinProbeTools(t)
	primary, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(primary, "app", ".env"), "TOKEN=primary\n")
	if err := os.Symlink(filepath.Join(primary, "app", ".env"), filepath.Join(worktree, "app", ".env")); err != nil {
		t.Fatal(err)
	}
	if verdict := newQuiet().ProbeJudgedWorktreeApplySafety(worktree); verdict.Safe {
		t.Fatalf("without the opt-in a credential-named symlink must still refuse: %+v", verdict)
	}
	if verdict := probeWithCopies(worktree, true); !verdict.Safe {
		t.Fatalf("symlink to a credential outside the tree refused: %+v", verdict)
	}
}

func TestDotProfileEnvIsACredentialMarker(t *testing.T) {
	requireDarwinProbeTools(t)
	primary, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(worktree, "app", ".dev.env"), "API_KEY=only-here\n")
	// A judged reclaim retains unknown ignored content. A profile env file
	// keeps its specific credential verdict rather than an unknown-content one.
	if verdict := newQuiet().ProbeJudgedWorktreeApplySafety(worktree); verdict.Safe || verdict.Code != "ignored_credential_marker" || !strings.Contains(verdict.Detail, ".dev.env") {
		t.Fatalf("judged probe did not protect app/.dev.env: %+v", verdict)
	}
	writeFixtureFile(t, filepath.Join(primary, "app", ".dev.env"), "API_KEY=only-here\n")
	if verdict := probeWithCopies(worktree, true); !verdict.Safe {
		t.Fatalf("identical app/.dev.env refused: %+v", verdict)
	}
}

func TestIgnoredCopiesWithoutAPrimaryCheckoutWaivesNothing(t *testing.T) {
	requireDarwinProbeTools(t)
	root := t.TempDir()
	bare := filepath.Join(root, "repo.git")
	seed := filepath.Join(root, "seed")
	worktree := filepath.Join(root, "worktree")
	gitRun(t, root, "init", "--bare", "-q", "-b", "main", bare)
	gitRun(t, root, "init", "-q", "-b", "main", seed)
	gitRun(t, seed, "config", "user.name", "hostctl-test")
	gitRun(t, seed, "config", "user.email", "hostctl@example.invalid")
	writeFixtureFile(t, filepath.Join(seed, "tracked.txt"), "tracked\n")
	gitRun(t, seed, "add", "tracked.txt")
	gitRun(t, seed, "commit", "-qm", "seed")
	gitRun(t, seed, "push", "-q", bare, "HEAD:refs/heads/main")
	gitRun(t, bare, "worktree", "add", "-q", "-b", "topic", worktree)
	// Opting in must not refuse a tree that holds nothing needing a waiver.
	if verdict := probeWithCopies(worktree, true); !verdict.Safe {
		t.Fatalf("opting in refused a bare-backed tree with no ignored content: %+v", verdict)
	}
	writeFixtureFile(t, filepath.Join(worktree, ".env"), "TOKEN=x\n")
	exclude := filepath.Join(bare, "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, exclude, ".env\n")
	if verdict := probeWithCopies(worktree, true); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("with no confirmable primary the credential must keep its veto: %+v", verdict)
	}
}

// Some hosts mark the primary checkout core.bare=true so it acts as a hub for
// linked worktrees. Its files are still durable and outside the candidate.
func TestIgnoredCopiesAcceptPrimaryMarkedBare(t *testing.T) {
	requireDarwinProbeTools(t)
	primary, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(primary, "app", ".dev.env"), "API_KEY=shared\n")
	writeFixtureFile(t, filepath.Join(worktree, "app", ".dev.env"), "API_KEY=shared\n")
	gitRun(t, primary, "config", "core.bare", "true")
	if verdict := probeWithCopies(worktree, true); !verdict.Safe {
		t.Fatalf("a core.bare primary was not accepted as the reference: %+v", verdict)
	}
}

func TestIgnoredPrimaryReferenceSymlinksDoNotPreserveCandidateBytes(t *testing.T) {
	requireDarwinProbeTools(t)
	for _, kind := range []string{"file", "parent"} {
		t.Run(kind, func(t *testing.T) {
			primary, worktree := ignoredCopiesFixture(t)
			writeFixtureFile(t, filepath.Join(worktree, "app", ".env"), "TOKEN=only-copy\n")
			if kind == "file" {
				if err := os.Symlink(filepath.Join(worktree, "app", ".env"), filepath.Join(primary, "app", ".env")); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Rename(filepath.Join(primary, "app"), filepath.Join(primary, "app-original")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(worktree, "app"), filepath.Join(primary, "app")); err != nil {
					t.Fatal(err)
				}
			}
			if verdict := probeWithCopies(worktree, true); verdict.Safe || verdict.Code != "ignored_credential_marker" {
				t.Fatalf("self-reference waived sole bytes: %+v", verdict)
			}
		})
	}
}

func TestIgnoredCopyProofRejectsChangesAfterLocalDigest(t *testing.T) {
	for _, kind := range []string{"local_same_size", "local_restored_bytes_and_mtime", "reference_restored_bytes_and_mtime", "reference_symlink", "reference_parent", "candidate_parent", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			candidate, primary := filepath.Join(root, "candidate"), filepath.Join(root, "primary")
			for _, path := range []string{candidate, primary} {
				if err := os.MkdirAll(filepath.Join(path, "app"), 0700); err != nil {
					t.Fatal(err)
				}
				writeFixtureFile(t, filepath.Join(path, "app", ".env"), "TOKEN=shared\n")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			mutate := func() {
				switch kind {
				case "cancel":
					cancel()
				case "local_same_size", "local_restored_bytes_and_mtime", "reference_restored_bytes_and_mtime":
					path := filepath.Join(candidate, "app", ".env")
					if kind == "reference_restored_bytes_and_mtime" {
						path = filepath.Join(primary, "app", ".env")
					}
					info, err := os.Stat(path)
					if err != nil {
						t.Fatal(err)
					}
					writeFixtureFile(t, path, "TOKEN=unique\n")
					if kind != "local_same_size" {
						writeFixtureFile(t, path, "TOKEN=shared\n")
					}
					if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
						t.Fatal(err)
					}
				case "reference_symlink":
					path := filepath.Join(primary, "app", ".env")
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(filepath.Join(candidate, "app", ".env"), path); err != nil {
						t.Fatal(err)
					}
				case "reference_parent", "candidate_parent":
					path := filepath.Join(primary, "app")
					if kind == "candidate_parent" {
						path = filepath.Join(candidate, "app")
					}
					if err := os.Rename(path, path+"-original"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(path+"-original", path); err != nil {
						t.Fatal(err)
					}
				}
			}
			if ignoredCopyOfPrimaryWith(ctx, candidate, primary, "app/.env", "", mutate) {
				t.Fatal("changed/cancelled proof admitted")
			}
		})
	}
}

func TestIgnoredCopyLargerRuntimeBoundIsStillAnExactPreservationProof(t *testing.T) {
	root := t.TempDir()
	candidate, primary := filepath.Join(root, "candidate"), filepath.Join(root, "primary")
	for _, path := range []string{candidate, primary} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		writeFixtureFile(t, filepath.Join(path, "node"), strings.Repeat("a", 2<<20))
	}
	if !ignoredCopyOfPrimaryWith(context.Background(), candidate, primary, "node", "", nil) {
		t.Fatal("independent >1MiB matching copy refused")
	}
	file, err := os.OpenFile(filepath.Join(candidate, "node"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte("b"), 1<<20); err != nil {
		t.Fatal(err)
	}
	file.Close()
	if ignoredCopyOfPrimaryWith(context.Background(), candidate, primary, "node", "", nil) {
		t.Fatal("changed large bytes waived")
	}
	file, err = os.OpenFile(filepath.Join(candidate, "node"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxIgnoredCopyBytes + 1); err != nil {
		t.Fatal(err)
	}
	file.Close()
	if ignoredCopyOfPrimaryWith(context.Background(), candidate, primary, "node", "", nil) {
		t.Fatal("oversized runtime waived")
	}
}

func TestIgnoredCopyContextReaderStopsBetweenChunks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	reader := ignoredCopyContextReader{ctx, strings.NewReader("bytes")}
	buffer := make([]byte, 2)
	if n, err := reader.Read(buffer); n != 2 || err != nil {
		t.Fatalf("first read: %d %v", n, err)
	}
	cancel()
	if n, err := reader.Read(buffer); n != 0 || err != context.Canceled {
		t.Fatalf("cancelled read: %d %v", n, err)
	}
}

func TestIgnoredCopyGrowingFileDoesNotExpandReadBudget(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, filepath.Join(root, "entry"), "x")
	opened, ok := openIgnoredCopy(context.Background(), root, "entry")
	if !ok {
		t.Fatal("open failed")
	}
	defer opened.close()
	writeFixtureFile(t, filepath.Join(root, "entry"), strings.Repeat("x", 2<<20))
	if _, ok := opened.digest(context.Background()); ok {
		t.Fatal("growing file proof admitted")
	}
	position, err := opened.file.Seek(0, io.SeekCurrent)
	if err != nil || position != 2 {
		t.Fatalf("read exceeded initial size plus one: %d %v", position, err)
	}
}

func TestOpenIgnoredCopyHonoursCallerContext(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, filepath.Join(root, "entry"), "x")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if opened, ok := openIgnoredCopy(ctx, root, "entry"); ok {
		opened.close()
		t.Fatal("cancelled openIgnoredCopy succeeded")
	}
	if opened, ok := openIgnoredDisposalMetadata(ctx, root, "entry"); ok {
		opened.close()
		t.Fatal("cancelled openIgnoredDisposalMetadata succeeded")
	}
}

func TestIgnoredCopyExternalSymlinkTargetMustRemainPreserved(t *testing.T) {
	root := t.TempDir()
	candidate, primary, administrative := filepath.Join(root, "candidate"), filepath.Join(root, "primary"), filepath.Join(root, "admin")
	for _, path := range []string{candidate, primary, administrative} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeFixtureFile(t, filepath.Join(administrative, "sole.env"), "TOKEN=only-copy\n")
	if err := os.Symlink(filepath.Join(administrative, "sole.env"), filepath.Join(candidate, ".env")); err != nil {
		t.Fatal(err)
	}
	if ignoredCopyOfPrimaryWith(context.Background(), candidate, primary, ".env", administrative, nil) {
		t.Fatal("Git-deleted administrative target accepted as preserved")
	}
	adminAlias := filepath.Join(root, "admin-alias")
	if err := os.Symlink(administrative, adminAlias); err != nil {
		t.Fatal(err)
	}
	if ignoredCopyOfPrimaryWith(context.Background(), candidate, primary, ".env", adminAlias, nil) {
		t.Fatal("aliased Git-deleted administrative target accepted as preserved")
	}
	if err := os.Remove(filepath.Join(candidate, ".env")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.env")
	writeFixtureFile(t, outside, "TOKEN=shared\n")
	if err := os.Symlink(outside, filepath.Join(candidate, ".env")); err != nil {
		t.Fatal(err)
	}
	if !ignoredCopyOfPrimaryWith(context.Background(), candidate, primary, ".env", administrative, nil) {
		t.Fatal("stable external target refused")
	}
	if ignoredCopyOfPrimaryWith(context.Background(), candidate, primary, ".env", administrative, func() {
		info, err := os.Stat(outside)
		if err != nil {
			t.Fatal(err)
		}
		writeFixtureFile(t, outside, "TOKEN=unique\n")
		os.Chtimes(outside, info.ModTime(), info.ModTime())
	}) {
		t.Fatal("changing external target accepted")
	}
}

func TestIgnoredLargeIndependentCopyPassesFullWorktreeGate(t *testing.T) {
	requireDarwinProbeTools(t)
	primary, worktree := ignoredCopiesFixture(t)
	content := strings.Repeat("fixture-bytes\n", 1<<17)
	writeFixtureFile(t, filepath.Join(primary, "app", ".env"), content)
	writeFixtureFile(t, filepath.Join(worktree, "app", ".env"), content)
	if verdict := probeWithCopies(worktree, true); !verdict.Safe {
		t.Fatalf("independent large copy refused: %+v", verdict)
	}
	writeFixtureFile(t, filepath.Join(worktree, "app", ".env"), strings.Replace(content, "fixture", "changed", 1))
	if verdict := probeWithCopies(worktree, true); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("changed large copy waived: %+v", verdict)
	}
}

func TestIgnoredCopyCapabilityDescribesBoundAndStableReferenceProof(t *testing.T) {
	capability := newQuiet().worktreeReclaimCapability(time.Now())
	proof := capability.Constraints["ignored_copies_of_primary"]
	if proof.Evidence == nil || *proof.Evidence != "darwin-ignored-copies-of-primary@2" {
		t.Fatalf("stale copy assurance: %+v", proof)
	}
	value, ok := proof.Value.(map[string]any)
	if !ok || value["regular_files"] != "sha256_equal_at_same_relative_path_max_256_MiB_context_bounded_streaming" || value["reference_paths"] != "descriptor_rooted_no_symlink_components_outside_candidate" || value["stability"] != "paired_final_descriptor_and_path_identity_size_mode_mtime_ctime_rechecks" {
		t.Fatalf("incorrect preservation assurance: %+v", proof)
	}
}
