package judgment

import (
	"context"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestGitHubRepositoryRejectsCredentialsAndUnsupportedHosts(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"git@github.com:owner/repo.git", "owner/repo"}, {"ssh://git@github.com/owner/repo.git", "owner/repo"}, {"https://github.com/owner/repo.git", "owner/repo"},
		{"https://token@github.com/owner/repo.git", ""}, {"git@enterprise.example:owner/repo.git", ""}, {"https://github.com/owner/repo?token=secret", ""},
		{"https://github.com/owner/repo/extra", ""}, {"https://github.com/../repo", ""}, {"https://github.com.evil/owner/repo", ""}, {"file:///repo", ""},
	} {
		got, ok := githubRepository(tc.raw)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%q => %q,%v want %q", tc.raw, got, ok, tc.want)
		}
	}
}

// Real git exit status distinguishes a definite negative ancestry from an
// unreadable object graph; it must never turn either into affirmative proof.
func negativeAncestry(t *testing.T) error {
	t.Helper()
	cmd := exec.Command("/usr/bin/false")
	err := cmd.Run()
	if err == nil {
		t.Fatal("false succeeded")
	}
	return err
}

func TestConcludedEvidenceRequiresExactMergedAndPreservedProofs(t *testing.T) {
	head := strings.Repeat("a", 40)
	merge := strings.Repeat("b", 40)
	tip := strings.Repeat("c", 40)
	for _, kind := range []string{"merged_squash", "ancestor_head", "default_ancestor", "open", "closed_unmerged", "different_head", "missing_pr_ref", "changed_pr_ref", "merge_not_in_default", "api_failure", "unknown_default", "default_read_failure", "ancestry_unavailable", "unsupported_host", "open_and_merged", "open_descendant_and_merged"} {
		t.Run(kind, func(t *testing.T) {
			pr := pullRequestProof{Number: 42, State: "closed", MergedAt: "2026-09-06T08:28:09Z", MergeSHA: merge, HeadSHA: head}
			switch kind {
			case "open":
				pr.State = "open"
				pr.MergedAt = ""
			case "closed_unmerged":
				pr.MergedAt = ""
			case "different_head", "ancestor_head":
				pr.HeadSHA = strings.Repeat("d", 40)
			}
			pulls := func(context.Context, string, string) ([]pullRequestProof, error) {
				if kind == "api_failure" {
					return nil, errors.New("unavailable")
				}
				if kind == "default_ancestor" {
					t.Fatal("default-merged work needlessly queried API")
				}
				if kind == "open_and_merged" || kind == "open_descendant_and_merged" {
					open := pr
					open.State = "open"
					if kind == "open_descendant_and_merged" {
						open.HeadSHA = strings.Repeat("d", 40)
					}
					return []pullRequestProof{pr, open}, nil
				}
				return []pullRequestProof{pr}, nil
			}
			read := func(_ context.Context, _ string, args ...string) (string, error) {
				switch args[0] {
				case "ls-remote":
					if args[len(args)-1] == "HEAD" {
						if kind == "default_read_failure" {
							return "", errors.New("offline")
						}
						if kind == "unknown_default" {
							return "", nil
						}
						return "ref: refs/heads/reviewed-default\tHEAD\n" + tip + "\tHEAD", nil
					}
					if kind == "missing_pr_ref" {
						return "", nil
					}
					if kind == "changed_pr_ref" {
						return tip + "\trefs/pull/42/head", nil
					}
					if kind == "ancestor_head" {
						return pr.HeadSHA + "\trefs/pull/42/head", nil
					}
					return head + "\trefs/pull/42/head", nil
				case "merge-base":
					if kind == "ancestry_unavailable" {
						return "", errors.New("missing object")
					}
					if kind == "open_descendant_and_merged" && args[2] == head && args[3] == strings.Repeat("d", 40) {
						return "", nil
					}
					if kind == "ancestor_head" && args[2] == head && args[3] == pr.HeadSHA {
						return "", nil
					}
					if args[2] == head && kind != "default_ancestor" {
						return "", negativeAncestry(t)
					}
					if args[2] == merge && kind == "merge_not_in_default" {
						return "", negativeAncestry(t)
					}
					return "", nil
				case "rev-parse":
					// Existing cases must not conclude via patch-id. A landed
					// squash is covered by TestPatchEquivalentSquashConcludes.
					return strings.Repeat("e", 40), nil
				case "remote":
					if kind == "unsupported_host" {
						return "ssh://git@enterprise.example/owner/repo.git", nil
					}
					return "git@github.com:owner/repo.git", nil
				}
				t.Fatalf("unexpected git args %v", args)
				return "", nil
			}
			e := Evidence{Path: "/work", Head: head, StateDigest: Digest([]byte("state")), Status: "## topic", RemoteEvidence: []string{"origin contains topic"}}
			collectCompletionOpts(context.Background(), e.Path, "origin", &e, read, pulls, CompletionOptions{GitHubPulls: true})
			v, decided := HostVerdict(e)
			// Exact merged heads remain preserved even when the default tip moves or reverts.
			want := kind == "merged_squash" || kind == "default_ancestor" || kind == "merge_not_in_default"
			if (e.Completion == "concluded") != want || !decided || (v.Decision == "reclaim") != want {
				t.Fatalf("%+v verdict=%+v", e, v)
			}
			if want && len(e.RemoteEvidence) != 2 {
				t.Fatal("completion has no independent remote citation")
			}
			if !want {
				// Even a dirty tree and a model citing real topic preservation cannot
				// override explicit open/unknown completion.
				e.Status = "## topic\n M source.go"
				e.RemoteEvidence = append(e.RemoteEvidence, "a real preservation citation")
				forged := Verdict{Path: e.Path, Decision: "reclaim", Reason: "remote backed", StateDigest: e.StateDigest, RemoteEvidence: e.RemoteEvidence}
				if _, _, err := reconcileVerdicts([]Verdict{forged}, map[string]Evidence{e.Path: e}); err == nil {
					t.Fatal("model bypassed incomplete work")
				}
			}
		})
	}
}

func TestIdenticalTipTreeConcludesWithoutPreservingHEAD(t *testing.T) {
	head := strings.Repeat("a", 40)
	tip := strings.Repeat("c", 40)
	read := func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[0] {
		case "ls-remote":
			return "ref: refs/heads/main\tHEAD\n" + tip + "\tHEAD", nil
		case "merge-base":
			return "", negativeAncestry(t)
		case "rev-parse":
			return strings.Repeat("e", 40), nil
		default:
			t.Fatalf("unexpected git args %v", args)
		}
		return "", nil
	}
	pulls := func(context.Context, string, string) ([]pullRequestProof, error) {
		t.Fatal("patch-equivalent work must not need GitHub")
		return nil, nil
	}
	e := Evidence{Path: "/work", Head: head, StateDigest: Digest([]byte("state")), Status: "## topic", RemoteEvidence: []string{}}
	collectCompletionWith(context.Background(), e.Path, "origin", &e, read, pulls)
	v, decided := HostVerdict(e)
	if e.Completion != "concluded" || !decided || v.Decision != "reclaim" {
		t.Fatalf("%+v verdict=%+v", e, v)
	}
	if len(e.RemoteEvidence) != 1 || !strings.Contains(e.RemoteEvidence[0], "tip-tree equality") {
		t.Fatalf("citation %v", e.RemoteEvidence)
	}
}

func TestUniquePatchIsNotASquash(t *testing.T) {
	head := strings.Repeat("a", 40)
	tip := strings.Repeat("c", 40)
	read := func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[0] {
		case "ls-remote":
			return "ref: refs/heads/main\tHEAD\n" + tip + "\tHEAD", nil
		case "merge-base":
			return "", negativeAncestry(t)
		case "rev-parse":
			if args[2] == head+"^{tree}" {
				return strings.Repeat("e", 40), nil
			}
			return strings.Repeat("f", 40), nil
		case "remote":
			return "git@github.com:owner/repo.git", nil
		default:
			t.Fatalf("unexpected git args %v", args)
		}
		return "", nil
	}
	pulls := func(context.Context, string, string) ([]pullRequestProof, error) {
		return nil, nil
	}
	e := Evidence{Path: "/work", Head: head, StateDigest: Digest([]byte("state")), Status: "## topic"}
	collectCompletionWith(context.Background(), e.Path, "origin", &e, read, pulls)
	if e.Completion == "concluded" {
		t.Fatalf("unique patch concluded: %+v", e)
	}
}

func TestGitHubMetadataFailsClosedAtPageLimitAndMalformedRows(t *testing.T) {
	for _, kind := range []string{"valid", "malformed", "null", "bad_number", "bad_state", "bad_sha", "page_limit", "exec_failed"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			body := fmt.Sprintf(`[{"number":42,"state":"closed","merged_at":"2026-09-06T08:28:09Z","merge_commit_sha":"%s","head_sha":"%s"}]`, strings.Repeat("b", 40), strings.Repeat("a", 40))
			switch kind {
			case "malformed":
				body = "["
			case "null":
				body = "null"
			case "bad_number":
				body = strings.Replace(body, ":42", ":0", 1)
			case "bad_state":
				body = strings.Replace(body, "closed", "unknown", 1)
			case "bad_sha":
				body = strings.Replace(body, strings.Repeat("a", 40), "invalid", 1)
			case "page_limit":
				body = "[" + strings.Repeat(strings.TrimSuffix(strings.TrimPrefix(body, "["), "]")+",", 99) + strings.TrimSuffix(strings.TrimPrefix(body, "["), "]") + "]"
			}
			file := filepath.Join(dir, "metadata.json")
			os.WriteFile(file, []byte(body), 0600)
			t.Setenv("GH_FIXTURE_OUTPUT", file)
			script := "#!/bin/sh\n/bin/cat \"$GH_FIXTURE_OUTPUT\"\n"
			if kind == "exec_failed" {
				script = "#!/bin/sh\nexit 1\n"
			}
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			got, err := githubPullRequests(context.Background(), "owner/repo", strings.Repeat("a", 40))
			if (err == nil) != (kind == "valid") {
				t.Fatalf("got %+v err %v", got, err)
			}
		})
	}
}

func TestAuthoritativeAncestryIgnoresReplacementAndGraftGraphs(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	tree := filepath.Join(root, "tree")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(root, "init", "-q", main)
	run(main, "commit", "--allow-empty", "-qm", "remote base")
	base := run(main, "rev-parse", "HEAD")
	run(main, "worktree", "add", "-q", "--detach", tree, base)
	run(tree, "switch", "--orphan", "unique")
	run(tree, "commit", "--allow-empty", "-qm", "unique unpublished task")
	head := run(tree, "rev-parse", "HEAD")
	run(main, "update-ref", "refs/remotes/origin/main", base)
	assertRealGraph := func() {
		t.Helper()
		yes, err := ancestorWith(context.Background(), tree, head, base, git)
		if err != nil || yes {
			t.Fatalf("invented remote ancestry: %v %v", yes, err)
		}
		refs, err := git(context.Background(), tree, "for-each-ref", "--format=%(refname)", "--contains="+head, "refs/remotes/origin/")
		if err != nil || refs != "" {
			t.Fatalf("replacement ref contaminated containment: %q %v", refs, err)
		}
	}
	assertRealGraph()
	run(main, "replace", "--graft", base, head)
	// Ordinary Git now sees the fabricated graph; the authoritative reader must not.
	run(tree, "merge-base", "--is-ancestor", head, base)
	assertRealGraph()
	run(main, "replace", "-d", base)
	if err := os.WriteFile(filepath.Join(main, ".git", "info", "grafts"), []byte(base+" "+head+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run(tree, "-c", "advice.graftFileDeprecated=false", "merge-base", "--is-ancestor", head, base)
	assertRealGraph()
}

func TestCollectorCachesRemoteFactsButSnapshotsEachLocalTree(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	origin := filepath.Join(root, "origin.git")
	one := filepath.Join(root, "one")
	two := filepath.Join(root, "two")
	unique := filepath.Join(root, "unique")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run(root, "init", "--bare", "-q", origin)
	run(root, "init", "-q", main)
	run(main, "commit", "--allow-empty", "-qm", "base")
	run(main, "remote", "add", "authority", origin)
	run(main, "push", "-q", "authority", "HEAD:main")
	run(main, "config", "--add", "remote.authority.url", "https://github.com/unrelated/second.git")
	run(origin, "symbolic-ref", "HEAD", "refs/heads/main")
	for _, path := range []string{one, two, unique} {
		run(main, "worktree", "add", "-qb", filepath.Base(path), path)
	}
	os.WriteFile(filepath.Join(unique, "unique.txt"), []byte("unpublished\n"), 0600)
	run(unique, "add", "unique.txt")
	run(unique, "commit", "-qm", "unique unpublished task")
	c := NewCollector()
	first := c.CollectRemote(context.Background(), one, "authority")
	if first.Completion != "concluded" || first.Problem != "" {
		t.Fatalf("first=%+v", first)
	}
	if len(c.defaults) != 1 || len(c.fetched) != 1 {
		t.Fatalf("remote cache not populated: %+v", c)
	}
	if err := os.Rename(origin, origin+".offline"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(two, "local.txt"), []byte("unique local edit"), 0600)
	second := c.CollectRemote(context.Background(), two, "authority")
	if second.Completion != "concluded" || second.Problem != "" || second.StateDigest == first.StateDigest || !strings.Contains(second.Status, "local.txt") {
		t.Fatalf("local state reused or second remote read: %+v", second)
	}
	unpublished := c.CollectRemote(context.Background(), unique, "authority")
	if unpublished.Problem != "" || unpublished.Completion == "concluded" || len(c.defaults) != 1 {
		t.Fatalf("default queried again or unique admitted: %+v", unpublished)
	}
	// A new invocation cannot reuse facts from the earlier successful run.
	if fresh := NewCollector().CollectRemote(context.Background(), one, "authority"); fresh.Problem == "" {
		t.Fatal("new run reused stale remote facts")
	}
}

func TestNativeAncestryPreservesEarlierPRCommitsButRejectsLaterLocalWork(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("commit", "--allow-empty", "-qm", "earlier task commit")
	earlier := run("rev-parse", "HEAD")
	run("commit", "--allow-empty", "-qm", "published pull request head")
	published := run("rev-parse", "HEAD")
	run("commit", "--allow-empty", "-qm", "later unique local work")
	later := run("rev-parse", "HEAD")
	for _, tc := range []struct {
		candidate string
		want      bool
	}{{earlier, true}, {published, true}, {later, false}} {
		yes, err := ancestorWith(context.Background(), root, tc.candidate, published, git)
		if err != nil || yes != tc.want {
			t.Fatalf("candidate=%s => %v,%v want %v", tc.candidate, yes, err, tc.want)
		}
	}
}

func TestCollectorCollectRemoteConcurrently(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	origin := filepath.Join(root, "origin.git")
	one := filepath.Join(root, "one")
	two := filepath.Join(root, "two")
	unique := filepath.Join(root, "unique")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run(root, "init", "--bare", "-q", origin)
	run(root, "init", "-q", main)
	run(main, "commit", "--allow-empty", "-qm", "base")
	run(main, "remote", "add", "authority", origin)
	run(main, "push", "-q", "authority", "HEAD:main")
	run(origin, "symbolic-ref", "HEAD", "refs/heads/main")
	for _, path := range []string{one, two, unique} {
		run(main, "worktree", "add", "-qb", filepath.Base(path), path)
	}
	os.WriteFile(filepath.Join(unique, "unique.txt"), []byte("unpublished\n"), 0600)
	run(unique, "add", "unique.txt")
	run(unique, "commit", "-qm", "unique unpublished task")
	c := NewCollector()
	paths := []string{one, two, unique}
	results := make([]Evidence, len(paths))
	var wg sync.WaitGroup
	wg.Add(len(paths))
	for i, path := range paths {
		go func(i int, path string) {
			defer wg.Done()
			results[i] = c.CollectRemote(context.Background(), path, "authority")
		}(i, path)
	}
	wg.Wait()
	if results[0].Completion != "concluded" || results[0].Problem != "" {
		t.Fatalf("one=%+v", results[0])
	}
	if results[1].Completion != "concluded" || results[1].Problem != "" || results[1].StateDigest == results[0].StateDigest {
		t.Fatalf("two=%+v", results[1])
	}
	if results[2].Problem != "" || results[2].Completion == "concluded" {
		t.Fatalf("unique=%+v", results[2])
	}
}

func TestCompletionExactLivePushedBranch(t *testing.T) {
	head, tip := strings.Repeat("a", 40), strings.Repeat("b", 40)
	e := Evidence{Head: head}
	read := func(_ context.Context, _ string, args ...string) (string, error) {
		if args[0] != "ls-remote" {
			t.Fatalf("exact live pushed head needed no ancestry/API fallback: %v", args)
		}
		return "ref: refs/heads/main\tHEAD\n" + tip + "\tHEAD\n" + head + "\trefs/heads/review", nil
	}
	pulls := func(context.Context, string, string) ([]pullRequestProof, error) {
		t.Fatal("pushed preservation needed no GitHub fallback")
		return nil, nil
	}
	collectCompletionOpts(t.Context(), "tree", "origin", &e, read, pulls, CompletionOptions{})
	if e.Problem != "" || e.Completion != "concluded" {
		t.Fatalf("exact pushed head withheld: %+v", e)
	}
}
