package judgment

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestCollectorSharesCompletePRAdvertisementAcrossCandidateHeads(t *testing.T) {
	ctx := context.Background()
	first, second, tip, prhead, merge := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
	reads := 0
	plainReads := 0
	readRefs := func(context.Context, string, string) (string, error) {
		reads++
		return prhead + "\trefs/pull/42/head\n", nil
	}
	readGit := func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[0] {
		case "ls-remote":
			if len(args) == 6 && args[len(args)-1] == "HEAD" {
				return "ref: refs/heads/main\tHEAD\n" + tip + "\tHEAD", nil
			}
			plainReads++
			return "uncached", nil
		case "merge-base":
			if (args[2] == first || args[2] == second || args[2] == prhead) && args[3] == tip {
				return "", negativeAncestry(t)
			}
			return "", nil
		case "remote":
			return "git@github.com:owner/repo.git", nil
		case "rev-parse":
			return strings.Repeat("f", 40), nil
		}
		t.Fatalf("unexpected read %v", args)
		return "", nil
	}
	pulls := func(context.Context, string, string) ([]pullRequestProof, error) {
		return []pullRequestProof{{Number: 42, State: "closed", MergedAt: "2026-09-06T08:28:09Z", HeadSHA: prhead, MergeSHA: merge}}, nil
	}
	c := NewCollector()
	reader := c.gitReaderWith("common:origin:url-digest", readGit, readRefs)
	for _, head := range []string{first, second, prhead} {
		e := Evidence{Head: head, RemoteEvidence: []string{}}
		collectCompletionOpts(ctx, "/tree", "origin", &e, reader, pulls, CompletionOptions{GitHubPulls: true})
		want := fmt.Sprintf("origin merged pull request owner/repo#42 exact head %s advertised via refs/pull/42/head equals candidate HEAD %s; merged_at 2026-09-06T08:28:09Z", prhead, head)
		if head != prhead {
			if e.Completion == "concluded" {
				t.Fatal("descendant PR head concluded earlier candidate")
			}
			continue
		}
		if e.Completion != "concluded" || len(e.RemoteEvidence) != 1 || e.RemoteEvidence[0] != want {
			t.Fatalf("completion/citation changed: %+v", e)
		}
	}
	if reads != 1 || plainReads != 0 {
		t.Fatalf("per-head handshakes persisted: batch=%d exact=%d", reads, plainReads)
	}
	// A different exact PR head uses the same complete advertisement; its
	// absence must not turn into invented evidence.
	if out, err := reader(ctx, "/tree", "ls-remote", "--quiet", "origin", "refs/pull/43/head"); err != nil || out != "" || reads != 1 {
		t.Fatalf("missing ref=%q %v reads=%d", out, err, reads)
	}
	for _, remote := range []string{"upstream", "origin"} {
		r := reader
		if remote == "origin" {
			r = c.gitReaderWith("different-common:origin:url-digest", readGit, readRefs)
		}
		if _, err := r(ctx, "/tree", "ls-remote", "--quiet", remote, "refs/pull/42/head"); err != nil {
			t.Fatal(err)
		}
	}
	fresh := NewCollector().gitReaderWith("common:origin:url-digest", readGit, readRefs)
	fresh(ctx, "/tree", "ls-remote", "--quiet", "origin", "refs/pull/42/head")
	if reads != 4 {
		t.Fatalf("remote/repository/run identities shared observations: %d", reads)
	}
	for i := 0; i < 2; i++ {
		reader(ctx, "/tree", "ls-remote", "--quiet", "origin", "refs/heads/*")
	}
	if plainReads != 2 || reads != 4 {
		t.Fatal("nonmatching wildcard request reused a PR advertisement")
	}
	for i := 0; i < 2; i++ {
		reader(ctx, "/tree", "ls-remote", "--quiet", "origin", "refs/heads/topic")
	}
	if plainReads != 3 {
		t.Fatal("exact non-PR ref was not cached independently")
	}
}

func TestCollectorAdvertisementFailuresNeverBecomeCompletion(t *testing.T) {
	head, tip, advertised, merge := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	for _, kind := range []string{"missing", "mismatch", "duplicate", "malformed", "wrong_ref", "count_limit", "byte_limit", "reader_failed"} {
		t.Run(kind, func(t *testing.T) {
			listing := head + "\trefs/pull/42/head\n"
			var failure error
			switch kind {
			case "missing":
				listing = ""
			case "mismatch":
				listing = advertised + "\trefs/pull/42/head\n"
			case "duplicate":
				listing += listing
			case "malformed":
				listing = "not-a-sha\trefs/pull/42/head\n"
			case "wrong_ref":
				listing = head + "\trefs/pull/42/merge\n"
			case "count_limit":
				var b strings.Builder
				for i := 1; i <= maxPullRefAdvertisements+1; i++ {
					fmt.Fprintf(&b, "%s\trefs/pull/%d/head\n", head, i)
				}
				listing = b.String()
			case "byte_limit":
				listing = strings.Repeat("x", boundedexec.MaxOutput+1)
			case "reader_failed":
				failure = errors.New("provider diagnostic must never appear")
			}
			reads := 0
			readRefs := func(context.Context, string, string) (string, error) { reads++; return listing, failure }
			read := func(_ context.Context, _ string, args ...string) (string, error) {
				switch args[0] {
				case "ls-remote":
					return "ref: refs/heads/main\tHEAD\n" + tip + "\tHEAD", nil
				case "merge-base":
					if args[2] == head {
						return "", negativeAncestry(t)
					}
					return "", nil
				case "remote":
					return "git@github.com:owner/repo.git", nil
				case "cherry":
					return "+ " + strings.Repeat("e", 40), nil
				}
				t.Fatalf("unexpected read %v", args)
				return "", nil
			}
			reader := NewCollector().gitReaderWith("authority", read, readRefs)
			e := Evidence{Head: head, StateDigest: strings.Repeat("0", 64), Status: "## topic", RemoteEvidence: []string{}}
			collectCompletionOpts(context.Background(), "/tree", "origin", &e, reader, func(context.Context, string, string) ([]pullRequestProof, error) {
				return []pullRequestProof{{Number: 42, State: "closed", HeadSHA: head, MergeSHA: merge, MergedAt: "2026-09-06T08:28:09Z"}}, nil
			}, CompletionOptions{GitHubPulls: true})
			v, _ := HostVerdict(e)
			if e.Completion == "concluded" || v.Decision == "reclaim" || strings.Contains(e.Problem, "provider diagnostic") {
				t.Fatalf("invalid advertisement admitted or leaked: %+v %+v", e, v)
			}
			reader(context.Background(), "/tree", "ls-remote", "--quiet", "origin", "refs/pull/43/head")
			if reads != 1 {
				t.Fatal("failed full advertisement was retried per PR")
			}
			if kind != "missing" && kind != "mismatch" && e.Problem == "" {
				t.Fatal("incomplete coverage was hidden as absence")
			}
		})
	}
}

func TestNativePRAdvertisementRefreshesOnlyAcrossRuns(t *testing.T) {
	root := t.TempDir()
	main, origin := filepath.Join(root, "main"), filepath.Join(root, "origin.git")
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
	run(root, "init", "--bare", "-q", origin)
	run(main, "commit", "--allow-empty", "-qm", "first")
	first := run(main, "rev-parse", "HEAD")
	run(main, "remote", "add", "authority", origin)
	run(main, "push", "-q", "authority", "HEAD:refs/pull/42/head")
	reader := NewCollector().gitReader("common:authority:identity")
	args := []string{"ls-remote", "--quiet", "authority", "refs/pull/42/head"}
	old, err := reader(context.Background(), main, args...)
	if err != nil || !strings.HasPrefix(old, first+"\t") {
		t.Fatalf("first advertisement %q %v", old, err)
	}
	run(main, "commit", "--allow-empty", "-qm", "second")
	second := run(main, "rev-parse", "HEAD")
	run(main, "push", "-q", "authority", "HEAD:refs/pull/42/head")
	if same, err := reader(context.Background(), main, args...); err != nil || same != old {
		t.Fatalf("run snapshot drifted %q %v", same, err)
	}
	fresh := NewCollector().gitReader("common:authority:identity")
	if changed, err := fresh(context.Background(), main, args...); err != nil || !strings.HasPrefix(changed, second+"\t") {
		t.Fatalf("new run reused stale advertisement %q %v", changed, err)
	}
}

func TestCollectorGitReaderDoesNotSerializeRemoteReads(t *testing.T) {
	started := make(chan struct{}, 2)
	proceed := make(chan struct{})
	readGit := func(_ context.Context, _ string, args ...string) (string, error) {
		if len(args) == 6 && args[0] == "ls-remote" {
			started <- struct{}{}
			select {
			case <-proceed:
			case <-time.After(5 * time.Second):
				t.Error("remote read was not released")
			}
			return "ref: refs/heads/main\tHEAD\n" + strings.Repeat("a", 40) + "\tHEAD", nil
		}
		t.Errorf("unexpected read %v", args)
		return "", nil
	}
	c := NewCollector()
	var wg sync.WaitGroup
	wg.Add(2)
	for i := 0; i < 2; i++ {
		repo := fmt.Sprintf("repo-%d", i)
		go func() {
			defer wg.Done()
			reader := c.gitReaderWith(repo, readGit, nil)
			if _, err := reader(context.Background(), "/tree", "ls-remote", "--symref", "--quiet", "origin", "refs/heads/*", "HEAD"); err != nil {
				t.Errorf("reader: %v", err)
			}
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("collector lock serialized remote reads across workers")
		}
	}
	close(proceed)
	wg.Wait()
}

func TestCollectorDoesNotCacheCancelledGitObservation(t *testing.T) {
	calls := 0
	readGit := func(ctx context.Context, _ string, _ ...string) (string, error) {
		calls++
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "ref: refs/heads/main\tHEAD\n" + strings.Repeat("a", 40) + "\tHEAD", nil
	}
	c := NewCollector()
	reader := c.gitReaderWith("repo", readGit, nil)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reader(cancelled, "/tree", "ls-remote", "--symref", "--quiet", "origin", "refs/heads/*", "HEAD"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled call err = %v, want context.Canceled", err)
	}
	got, err := reader(context.Background(), "/tree", "ls-remote", "--symref", "--quiet", "origin", "refs/heads/*", "HEAD")
	if err != nil || !strings.Contains(got, strings.Repeat("a", 40)) {
		t.Fatalf("subsequent live call was poisoned by cancelled caller: got=%q err=%v", got, err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
}
