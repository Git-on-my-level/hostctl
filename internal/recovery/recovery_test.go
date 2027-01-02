package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

type fixture struct {
	repo, bundle, recovery, branch string
}

// newRecovery builds what judged salvage leaves behind: a registered linked
// worktree moved into a marked bundle with a manifest and untracked copies.
func newRecovery(t *testing.T) fixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("node_modules/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "package.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "base")
	lane := filepath.Join(base, "lane")
	git(t, repo, "worktree", "add", "-q", "-b", "lane/work", lane)
	if err := os.WriteFile(filepath.Join(lane, "feature.txt"), []byte("unique work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, lane, "add", "feature.txt")
	git(t, lane, "commit", "-q", "-m", "unique")
	head := git(t, lane, "rev-parse", "HEAD")
	brief := []byte("agent brief\n")
	if err := os.WriteFile(filepath.Join(lane, ".brief.md"), brief, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(lane, "node_modules", "dep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "node_modules", "dep", "index.js"), []byte(strings.Repeat("x", 4096)), 0o644); err != nil {
		t.Fatal(err)
	}
	salvage := filepath.Join(base, "salvage")
	bundle := filepath.Join(salvage, "lane-"+head[:12])
	if err := os.MkdirAll(filepath.Join(bundle, "untracked"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "untracked", ".brief.md"), brief, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := vcs.SalvageManifest{Schema: vcs.SalvageSchema, Worktree: lane, Branch: "lane/work", Head: head, CreatedAt: "2026-10-15T00:00:00Z",
		PatchSHA256: sum(nil), Untracked: []vcs.SalvageFile{{Path: ".brief.md", Size: int64(len(brief)), SHA256: sum(brief)}}, UniqueCommits: []string{head}}
	data, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(bundle, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, vcs.RetainedRecoveryMarker), markerContent, 0o600); err != nil {
		t.Fatal(err)
	}
	recovery := filepath.Join(bundle, "worktree")
	git(t, repo, "worktree", "move", lane, recovery)
	return fixture{repo: repo, bundle: bundle, recovery: recovery, branch: "lane/work"}
}

type fakeAuthority struct {
	asks    []Ask
	answers map[string]Answer
	next    int
}

func (f *fakeAuthority) File(_ context.Context, ask Ask) (string, string, error) {
	f.asks = append(f.asks, ask)
	f.next++
	return "event:ask" + string(rune('0'+f.next)), "agent_hostctl", nil
}

func (f *fakeAuthority) Read(_ context.Context, id string) (Answer, error) {
	if a, ok := f.answers[id]; ok {
		return a, nil
	}
	return Answer{Outcome: OutcomePending}, nil
}

func TestReviewAsksThenAuthorizesBoundAnswer(t *testing.T) {
	fx := newRecovery(t)
	ctx := context.Background()
	recs, malformed, err := Enumerate(ctx, filepath.Dir(fx.bundle))
	if err != nil || malformed != 0 || len(recs) != 1 || recs[0].Path != fx.recovery {
		t.Fatalf("enumerate = %+v malformed=%d err=%v", recs, malformed, err)
	}
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	auth := &fakeAuthority{answers: map[string]Answer{}}
	opts := ReviewOptions{Authority: auth, AuthorityID: AuthorityANX, Workspace: "w", SubjectRef: "card:c", RegenerableNames: []string{"node_modules"}, MaxItems: 5, MaxAge: 24 * time.Hour, Now: now}

	// Artifacts are still present: nobody is asked, because stripping them
	// would change the tree and void the answer.
	doc, stats := Review(ctx, Document{Schema: DocumentSchema}, recs, 0, opts)
	if stats.Asked != 0 || stats.AwaitingStrip != 1 || len(auth.asks) != 0 || doc.Items[0].RegenerableBytes != 4096 {
		t.Fatalf("pre-strip pass stats=%+v item=%+v", stats, doc.Items[0])
	}
	if err := doc.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(fx.recovery, "node_modules")); err != nil {
		t.Fatal(err)
	}
	doc, stats = Review(ctx, doc, recs, 0, opts)
	if stats.Asked != 1 || len(auth.asks) != 1 || len(doc.Items) != 1 {
		t.Fatalf("first ask pass stats=%+v asks=%d", stats, len(auth.asks))
	}
	item := doc.Items[0]
	if item.RegenerableBytes != 0 || item.UniqueCommits != 1 || item.Outcome != OutcomePending {
		t.Fatalf("item evidence = %+v", item)
	}
	if auth.asks[0].Recommend != AnswerReclaim || !strings.Contains(auth.asks[0].Body, "lane/work") || !strings.Contains(auth.asks[0].Body, "loses nothing") {
		t.Fatalf("ask = %+v", auth.asks[0])
	}
	if err := doc.Validate(); err != nil {
		t.Fatal(err)
	}

	auth.answers[item.AskID] = Answer{Outcome: OutcomeAnswered, Text: " reclaim ", Responder: "actor_ext_david", At: now.Add(time.Hour).Format(time.RFC3339Nano)}
	opts.Now = now.Add(2 * time.Hour)
	doc, stats = Review(ctx, doc, recs, 0, opts)
	if stats.Asked != 0 || stats.Answered != 1 || doc.Items[0].Decision != DecisionReclaim || doc.Items[0].DecidedBy != "actor_ext_david" {
		t.Fatalf("second pass stats=%+v item=%+v", stats, doc.Items[0])
	}

	live, err := Bind(ctx, fx.recovery)
	if _, reason := Authorize(doc.Items[0], live, err, opts.Now, 24*time.Hour); reason != "" {
		t.Fatalf("bound fresh answer refused: %s", reason)
	}
	if _, reason := Authorize(doc.Items[0], live, err, opts.Now.Add(48*time.Hour), 24*time.Hour); reason != "recovery_decision_expired" {
		t.Fatalf("expired answer reason = %q", reason)
	}
	selfAnswered := doc.Items[0]
	selfAnswered.DecidedBy = selfAnswered.AskedBy
	if _, reason := Authorize(selfAnswered, live, err, opts.Now, 24*time.Hour); reason != "recovery_decider_unattributable" {
		t.Fatalf("self answer reason = %q", reason)
	}

	// Any change to the tree voids the answer and asks again.
	if err := os.WriteFile(filepath.Join(fx.recovery, "late.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := Bind(ctx, fx.recovery)
	if _, reason := Authorize(doc.Items[0], changed, err, opts.Now, 24*time.Hour); reason != "recovery_state_changed" {
		t.Fatalf("changed tree reason = %q", reason)
	}
	doc, stats = Review(ctx, doc, recs, 0, opts)
	if stats.Asked != 1 || doc.Items[0].Decision != "" || doc.Items[0].Outcome != OutcomePending {
		t.Fatalf("changed tree was not re-asked: stats=%+v item=%+v", stats, doc.Items[0])
	}
}

func TestReviewUnofferedAnswerAuthorizesNothing(t *testing.T) {
	fx := newRecovery(t)
	ctx := context.Background()
	if err := os.RemoveAll(filepath.Join(fx.recovery, "node_modules")); err != nil {
		t.Fatal(err)
	}
	recs, _, _ := Enumerate(ctx, filepath.Dir(fx.bundle))
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	auth := &fakeAuthority{answers: map[string]Answer{}}
	opts := ReviewOptions{Authority: auth, AuthorityID: AuthorityANX, Workspace: "w", SubjectRef: "card:c", MaxItems: 5, MaxAge: time.Hour, Now: now}
	doc, _ := Review(ctx, Document{Schema: DocumentSchema}, recs, 0, opts)
	auth.answers[doc.Items[0].AskID] = Answer{Outcome: OutcomeAnswered, Text: "delete it I guess", Responder: "actor_ext_david", At: now.Format(time.RFC3339Nano)}
	doc, stats := Review(ctx, doc, recs, 0, opts)
	if stats.Unclear != 1 || doc.Items[0].Decision != "" {
		t.Fatalf("unclear answer produced a decision: %+v", doc.Items[0])
	}
	live, err := Bind(ctx, fx.recovery)
	if _, reason := Authorize(doc.Items[0], live, err, now, time.Hour); reason == "" {
		t.Fatal("unclear answer authorised removal")
	}
}

func TestReviewDoesNotCarryAnswerAcrossAuthoritySwitch(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	live := Live{Device: "1", Inode: "2", StateDigest: "digest"}
	rec := Recovery{Path: "/s/b/worktree", Manifest: vcs.SalvageManifest{Head: "abc", Branch: "lane"}}
	optsFor := func(authority string) (ReviewOptions, *fakeAuthority) {
		auth := &fakeAuthority{answers: map[string]Answer{}}
		return ReviewOptions{
			Authority: auth, AuthorityID: authority, SubjectRef: "card:c", MaxItems: 5, MaxAge: 24 * time.Hour, Now: now.Add(time.Hour),
			Bind: func(context.Context, string) (Live, error) { return live, nil },
			Measure: func(context.Context, Recovery, []string) (Measured, error) {
				return Measured{Item: Item{Head: "abc", Branch: "lane"}}, nil
			},
		}, auth
	}
	// A self-declared exchange reclaim, and an anx reclaim. Either one stays
	// attributable on its own item; only the document's authority says which
	// assurance model recorded it.
	reclaim := func(askID, askedBy, decidedBy string) Item {
		return Item{
			Recovery: rec.Path, Device: live.Device, Inode: live.Inode, StateDigest: live.StateDigest,
			Head: "abc", Branch: "lane", AskID: askID, AskedBy: askedBy,
			AskedAt: now.Add(-time.Hour).Format(time.RFC3339Nano), Outcome: OutcomeAnswered,
			Decision: DecisionReclaim, DecidedBy: decidedBy, DecidedAt: now.Format(time.RFC3339Nano),
		}
	}
	items := map[string]Item{
		AuthorityExchange: reclaim("exchange:0123456789abcdef0123456789abcdef", ExchangeAsker, "operator"),
		AuthorityANX:      reclaim("event:1", "agent_hostctl", "actor_ext_david"),
	}
	for _, from := range []string{AuthorityExchange, AuthorityANX} {
		to := AuthorityANX
		if from == AuthorityANX {
			to = AuthorityExchange
		}
		t.Run(from+"->"+to, func(t *testing.T) {
			previous := Document{Schema: DocumentSchema, AuthorityID: from, Items: []Item{items[from]}}
			if _, reason := Authorize(items[from], live, nil, now.Add(time.Hour), 24*time.Hour); reason != "" {
				t.Fatalf("answer is not attributable on its own: %s", reason)
			}
			opts, auth := optsFor(to)
			doc, stats := Review(ctx, previous, []Recovery{rec}, 0, opts)
			if doc.AuthorityID != to || stats.Answered != 0 || stats.Asked != 1 || len(auth.asks) != 1 {
				t.Fatalf("switch did not re-ask: stats=%+v doc=%+v asks=%d", stats, doc, len(auth.asks))
			}
			if len(doc.Items) != 1 || doc.Items[0].Decision != "" || doc.Items[0].DecidedBy != "" || doc.Items[0].AskID == items[from].AskID {
				t.Fatalf("prior answer carried onto %s: %+v", to, doc.Items)
			}
			if _, reason := Authorize(doc.Items[0], live, nil, opts.Now, opts.MaxAge); reason == "" {
				t.Fatal("re-asked recovery authorised removal")
			}
		})
	}

	t.Run("same authority carries", func(t *testing.T) {
		previous := Document{Schema: DocumentSchema, AuthorityID: AuthorityExchange, Items: []Item{items[AuthorityExchange]}}
		opts, auth := optsFor(AuthorityExchange)
		doc, stats := Review(ctx, previous, []Recovery{rec}, 0, opts)
		if stats.Asked != 0 || len(auth.asks) != 0 || stats.Answered != 1 || doc.Items[0] != items[AuthorityExchange] {
			t.Fatalf("same authority did not carry: stats=%+v item=%+v", stats, doc.Items)
		}
	})

	t.Run("protected answer is not retitled", func(t *testing.T) {
		previous := Document{Schema: DocumentSchema, AuthorityID: AuthorityExchange, Items: []Item{items[AuthorityExchange]}}
		opts, _ := optsFor(AuthorityANX)
		opts.Protection = func(context.Context, string) (string, error) { return "DISK_SPACE_KEEP", nil }
		dropped, stats := Review(ctx, previous, []Recovery{rec}, 0, opts)
		if stats.Protected != 1 || stats.Asked != 0 || dropped.AuthorityID != AuthorityANX || len(dropped.Items) != 0 {
			t.Fatalf("protected answer kept under the new authority: stats=%+v doc=%+v", stats, dropped)
		}
		// Once the pin is gone, the next pass asks the prescribed authority.
		// It must not find the exchange decision waiting in the document.
		opts.Protection = nil
		opts.Authority = &fakeAuthority{answers: map[string]Answer{}}
		next, stats := Review(ctx, dropped, []Recovery{rec}, 0, opts)
		if stats.Asked != 1 || len(next.Items) != 1 || next.Items[0].Decision != "" || next.Items[0].DecidedBy != "" {
			t.Fatalf("dropped protected answer returned: stats=%+v item=%+v", stats, next.Items)
		}
		opts.AuthorityID = AuthorityExchange
		opts.Protection = func(context.Context, string) (string, error) { return "DISK_SPACE_KEEP", nil }
		kept, stats := Review(ctx, previous, []Recovery{rec}, 0, opts)
		if stats.Protected != 1 || len(kept.Items) != 1 || kept.Items[0] != items[AuthorityExchange] {
			t.Fatalf("same authority did not keep a protected answer: stats=%+v doc=%+v", stats, kept)
		}
	})
}

func TestReviewDefersBeyondMaxItems(t *testing.T) {
	fx := newRecovery(t)
	ctx := context.Background()
	recs, _, _ := Enumerate(ctx, filepath.Dir(fx.bundle))
	opts := ReviewOptions{Authority: &fakeAuthority{}, AuthorityID: AuthorityANX, Workspace: "w", SubjectRef: "card:c", MaxItems: 0, MaxAge: time.Hour, Now: time.Now().UTC()}
	doc, stats := Review(ctx, Document{Schema: DocumentSchema}, recs, 0, opts)
	if stats.Deferred != 1 || !stats.Limited() || doc.Items[0].AskID != "" {
		t.Fatalf("stats=%+v item=%+v", stats, doc.Items[0])
	}
	if err := doc.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveKeepsBranchAndBundleProtection(t *testing.T) {
	fx := newRecovery(t)
	ctx := context.Background()
	if err := CheckTarget(ctx, fx.recovery, fx.recovery, true); err != nil {
		t.Fatal(err)
	}
	if err := Remove(ctx, fx.recovery); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(fx.recovery); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery still present: %v", err)
	}
	// The marker stays: the bundle is now an ordinary patch bundle that only
	// an age-expiry class may remove, and no longer a retained recovery.
	if _, err := os.Lstat(filepath.Join(fx.bundle, vcs.RetainedRecoveryMarker)); err != nil {
		t.Fatalf("marker cleared after removal: %v", err)
	}
	if rec, ok, err := readBundle(fx.bundle); err != nil || ok {
		t.Fatalf("removed recovery still enumerates: %+v %v %v", rec, ok, err)
	}
	if err := vcs.CheckRetainedRecoveryContext(ctx, fx.bundle); err == nil {
		t.Fatal("patch bundle left unprotected after recovery removal")
	}
	if err := vcs.CheckRetainedRecoveryWithContext(ctx, fx.bundle, vcs.RecoveryCheck{ExpireBundle: true}); err != nil {
		t.Fatalf("patch bundle cannot expire after recovery removal: %v", err)
	}
	for _, kept := range []string{"manifest.json", filepath.Join("untracked", ".brief.md")} {
		if _, err := os.Lstat(filepath.Join(fx.bundle, kept)); err != nil {
			t.Fatalf("bundle lost %s: %v", kept, err)
		}
	}
	git(t, fx.repo, "rev-parse", "--verify", "refs/heads/"+fx.branch)
	if strings.Contains(git(t, fx.repo, "worktree", "list"), fx.recovery) {
		t.Fatal("worktree still registered")
	}
}

func TestRemoveRefusesUnpreservedOrUnreachableWork(t *testing.T) {
	for name, mutate := range map[string]func(t *testing.T, fx fixture){
		"untracked file changed since salvage": func(t *testing.T, fx fixture) {
			if err := os.WriteFile(filepath.Join(fx.recovery, ".brief.md"), []byte("edited\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"untracked file with no copy": func(t *testing.T, fx fixture) {
			if err := os.WriteFile(filepath.Join(fx.recovery, "notes.txt"), []byte("new\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"tracked change": func(t *testing.T, fx fixture) {
			if err := os.WriteFile(filepath.Join(fx.recovery, "feature.txt"), []byte("changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newRecovery(t)
			mutate(t, fx)
			if err := Remove(context.Background(), fx.recovery); err == nil {
				t.Fatal("removal succeeded")
			}
			if _, err := os.Lstat(fx.recovery); err != nil {
				t.Fatalf("recovery not kept: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(fx.bundle, vcs.RetainedRecoveryMarker)); err != nil {
				t.Fatal("marker cleared after a refused removal")
			}
		})
	}
}

func TestRegenerableOnlyIgnoredUntrackedNames(t *testing.T) {
	fx := newRecovery(t)
	ctx := context.Background()
	// A tracked directory with a prescribed name is code, not an artifact.
	if err := os.MkdirAll(filepath.Join(fx.recovery, "pkg", "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.recovery, "pkg", "build", "keep.go"), []byte("package build\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, fx.recovery, "add", "pkg")
	git(t, fx.recovery, "commit", "-q", "-m", "tracked build dir")
	got, err := Regenerable(ctx, fx.recovery, []string{"node_modules", "build"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != filepath.Join(fx.recovery, "node_modules") {
		t.Fatalf("regenerable = %v", got)
	}
	if err := CheckTarget(ctx, got[0], fx.recovery, false); err != nil {
		t.Fatal(err)
	}
	if err := CheckTarget(ctx, fx.recovery, fx.recovery, false); err == nil {
		t.Fatal("strip target equal to the recovery was accepted")
	}
}

func TestDocumentRoundTripAndRefusals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review.json")
	doc, err := Read(path)
	if err != nil || len(doc.Items) != 0 {
		t.Fatalf("missing document = %+v %v", doc, err)
	}
	doc = Document{Schema: DocumentSchema, GeneratedAt: "2026-10-20T00:00:00Z", AuthorityID: AuthorityANX, Workspace: "w", Items: []Item{{
		Recovery: "/s/b/worktree", Device: "1", Inode: "2", StateDigest: "sha256:x", Head: "abc", AskID: "event:1", AskedBy: "agent", AskedAt: "2026-10-20T00:00:00Z",
		Outcome: OutcomeAnswered, Decision: DecisionReclaim, DecidedBy: "actor_ext_david", DecidedAt: "2026-10-20T01:00:00Z",
	}}}
	if err := Write(path, doc); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("document mode = %v %v", info.Mode(), err)
	}
	back, err := Read(path)
	if err != nil || back.Items[0].Decision != DecisionReclaim {
		t.Fatalf("round trip = %+v %v", back, err)
	}
	bad := doc
	bad.Items = []Item{doc.Items[0]}
	bad.Items[0].Decision = "delete"
	if err := Write(path, bad); err == nil {
		t.Fatal("unoffered decision written")
	}
	bad.Items[0] = doc.Items[0]
	bad.Items[0].Recovery = "/s/b/other"
	if err := bad.Validate(); err == nil {
		t.Fatal("non-recovery path accepted")
	}
	if err := os.WriteFile(path, []byte(`{"schema":"hostctl-recovery-review/1","schema":"x","items":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(path); err == nil {
		t.Fatal("duplicate member accepted")
	}
}

func TestAskWarnsAboutIgnoredContentAReclaimLoses(t *testing.T) {
	fx := newRecovery(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(fx.recovery, ".gitignore"), []byte("node_modules/\n.env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, fx.recovery, "commit", "-q", "-am", "ignore env")
	if err := os.WriteFile(filepath.Join(fx.recovery, ".env"), []byte("LOCAL=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, _, _ := Enumerate(ctx, filepath.Dir(fx.bundle))
	measured, err := MeasureItem(ctx, recs[0], []string{"node_modules"})
	if err != nil {
		t.Fatal(err)
	}
	if len(measured.otherIgnored) != 1 || measured.otherIgnored[0] != ".env" {
		t.Fatalf("other ignored = %v", measured.otherIgnored)
	}
	ask := askFor(measured.Item, measured.otherIgnored, "card:c")
	if ask.Recommend != AnswerKeep || !strings.Contains(ask.Body, "`.env`") {
		t.Fatalf("ask = %+v", ask)
	}
}

func TestRemoveAcceptsDetachedHeadPreservedByHostctlPin(t *testing.T) {
	fx := newRecovery(t)
	git(t, fx.recovery, "checkout", "-q", "--detach")
	if err := os.WriteFile(filepath.Join(fx.recovery, "feature.txt"), []byte("pinned\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, fx.recovery, "commit", "-q", "-am", "pinned work")
	head := git(t, fx.recovery, "rev-parse", "HEAD")
	git(t, fx.recovery, "update-ref", "refs/hostctl/reclaimed/lane", head)
	if err := Remove(context.Background(), fx.recovery); err != nil {
		t.Fatal(err)
	}
	if got := git(t, fx.repo, "rev-parse", "refs/hostctl/reclaimed/lane"); got != head {
		t.Fatalf("pin moved: %s", got)
	}
}

func TestRemovePinsAnUnreachableHead(t *testing.T) {
	fx := newRecovery(t)
	git(t, fx.recovery, "checkout", "-q", "--detach")
	if err := os.WriteFile(filepath.Join(fx.recovery, "feature.txt"), []byte("detached\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, fx.recovery, "commit", "-q", "-am", "orphan")
	head := git(t, fx.recovery, "rev-parse", "HEAD")
	if err := Remove(context.Background(), fx.recovery); err != nil {
		t.Fatal(err)
	}
	pin := "refs/hostctl/recovered/" + filepath.Base(fx.bundle)
	if got := git(t, fx.repo, "rev-parse", pin); got != head {
		t.Fatalf("pin %s = %s, want %s", pin, got, head)
	}
}

func TestRemoveCopiedRefusesIntermediateSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	victimContent := []byte("outside-precious-data")
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, victimContent, 0o600); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(base, "bundle")
	if err := os.MkdirAll(filepath.Join(bundle, "untracked", "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "untracked", "sub", "victim.txt"), victimContent, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(base, "recovery")
	if err := os.MkdirAll(rec, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(rec, "sub")); err != nil {
		t.Fatal(err)
	}
	err := removeCopied(bundle, rec, vcs.SalvageFile{
		Path:   "sub/victim.txt",
		Size:   int64(len(victimContent)),
		SHA256: sum(victimContent),
	})
	if err == nil {
		t.Fatal("removeCopied followed intermediate symlink outside recovery")
	}
	if got, readErr := os.ReadFile(victim); readErr != nil || string(got) != string(victimContent) {
		t.Fatalf("outside victim file was disturbed: %q %v", got, readErr)
	}
}

func TestReadBundleAndDocumentRejectSymlinks(t *testing.T) {
	root := t.TempDir()
	// Symlinked manifest.json in a recovery bundle must be rejected as malformed.
	realManifest := filepath.Join(root, "real-manifest.json")
	manifestBytes, err := json.Marshal(vcs.SalvageManifest{Schema: vcs.SalvageSchema, Head: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realManifest, manifestBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(root, "bundle")
	if err := os.MkdirAll(filepath.Join(bundle, "worktree"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, vcs.RetainedRecoveryMarker), markerContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realManifest, filepath.Join(bundle, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := readBundle(bundle)
	if err != nil || !ok || rec.Path != "" {
		t.Fatalf("readBundle accepted symlinked manifest.json: rec=%+v ok=%v err=%v", rec, ok, err)
	}

	// Symlinked review document must be rejected by Read.
	docPath := filepath.Join(root, "real-doc.json")
	if err := Write(docPath, Document{Schema: DocumentSchema, Items: []Item{}}); err != nil {
		t.Fatal(err)
	}
	docLink := filepath.Join(root, "link-doc.json")
	if err := os.Symlink(docPath, docLink); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(docLink); err == nil {
		t.Fatal("Read followed symlinked recovery document")
	}
}

func TestCheckTargetRejectsNonCanonicalTraversalToRecoveryRoot(t *testing.T) {
	root := t.TempDir()
	bundle := filepath.Join(root, "bundle")
	rec := filepath.Join(bundle, "worktree")
	sub := filepath.Join(rec, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, vcs.RetainedRecoveryMarker), markerContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckTarget(context.Background(), rec+"/sub/..", rec, false); err == nil {
		t.Fatal("CheckTarget allowed non-canonical sub/.. strip targeting the whole recovery root")
	}
	if err := CheckTarget(context.Background(), rec+"/..", rec, false); err == nil {
		t.Fatal("CheckTarget allowed non-canonical .. traversal outside recovery")
	}
	if err := CheckTarget(context.Background(), sub, rec, false); err != nil {
		t.Fatalf("CheckTarget rejected valid canonical child: %v", err)
	}
}

func TestAskForTruncatesLongUTF8BranchCleanly(t *testing.T) {
	item := Item{
		Recovery: "/tmp/salvage/bundle/worktree",
		Head:     strings.Repeat("a", 40),
		Branch:   strings.Repeat("日本語-", 40),
	}
	ask := askFor(item, nil, "subject")
	if !utf8.ValidString(ask.Title) {
		t.Fatalf("ask title split UTF-8 sequence: %q", ask.Title)
	}
	if runes := []rune(ask.Title); len(runes) > 100 || !strings.HasSuffix(ask.Title, "...") {
		t.Fatalf("unexpected truncated title (len=%d runes=%d): %q", len(ask.Title), len(runes), ask.Title)
	}
}

func TestReadBundleRejectsOversizedManifestAndWritesRefuseSymlinks(t *testing.T) {
	root := t.TempDir()
	bundle := filepath.Join(root, "bundle")
	if err := os.MkdirAll(filepath.Join(bundle, "worktree"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, vcs.RetainedRecoveryMarker), markerContent, 0o600); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(bundle, "manifest.json")
	f, err := os.OpenFile(manifestPath, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(vcs.MaxManifestBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := readBundle(bundle)
	if err != nil || !ok || rec.Path != "" {
		t.Fatalf("readBundle accepted oversized manifest.json: rec=%+v ok=%v err=%v", rec, ok, err)
	}

	// Write and writeExchangeAsks must refuse to replace symlink destinations.
	victim := filepath.Join(root, "victim.json")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	docLink := filepath.Join(root, "review-link.json")
	if err := os.Symlink(victim, docLink); err != nil {
		t.Fatal(err)
	}
	if err := Write(docLink, Document{Schema: DocumentSchema, Items: []Item{}}); err == nil {
		t.Fatal("Write replaced symlinked review document")
	}
	asksLink := filepath.Join(root, "asks-link.json")
	if err := os.Symlink(victim, asksLink); err != nil {
		t.Fatal(err)
	}
	if err := writeExchangeAsks(asksLink, ExchangeAsks{Schema: AsksSchema, Asker: ExchangeAsker, Asks: []ExchangeAsk{}}); err == nil {
		t.Fatal("writeExchangeAsks replaced symlinked asks file")
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != "keep" {
		t.Fatalf("victim disturbed: %q %v", got, err)
	}
}

func TestRemoveKeepsEarlierUntrackedFileWhenLaterDigestMismatches(t *testing.T) {
	fx := newRecovery(t)
	notes := []byte("notes\n")
	for _, path := range []string{filepath.Join(fx.recovery, "notes.txt"), filepath.Join(fx.bundle, "untracked", "notes.txt")} {
		if err := os.WriteFile(path, notes, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manifestPath := filepath.Join(fx.bundle, "manifest.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest vcs.SalvageManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Untracked = append(manifest.Untracked, vcs.SalvageFile{Path: "notes.txt", Size: int64(len(notes)), SHA256: sum(notes)})
	if data, err = json.Marshal(manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.recovery, "notes.txt"), []byte("edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Remove(context.Background(), fx.recovery)
	if err == nil || !strings.Contains(err.Error(), "recovery kept") {
		t.Fatalf("err=%v", err)
	}
	brief, err := os.ReadFile(filepath.Join(fx.recovery, ".brief.md"))
	if err != nil || string(brief) != "agent brief\n" {
		t.Fatalf("earlier file lost: %q %v", brief, err)
	}
}

func TestRemovePreservesSwappedInodeAndRestoresEarlierFiles(t *testing.T) {
	fx := newRecovery(t)
	notes := []byte("notes\n")
	notesPath := filepath.Join(fx.recovery, "notes.txt")
	for _, path := range []string{notesPath, filepath.Join(fx.bundle, "untracked", "notes.txt")} {
		if err := os.WriteFile(path, notes, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manifestPath := filepath.Join(fx.bundle, "manifest.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest vcs.SalvageManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Untracked = append(manifest.Untracked, vcs.SalvageFile{Path: "notes.txt", Size: int64(len(notes)), SHA256: sum(notes)})
	if data, err = json.Marshal(manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	// After all digests are verified and .brief.md is removed, replace notes.txt
	// with a brand-new inode before its quarantine rename.
	testBeforeQuarantine = func(rel string) {
		if rel != "notes.txt" {
			return
		}
		tmp := filepath.Join(fx.recovery, ".replacement-tmp")
		if err := os.WriteFile(tmp, []byte("replacement\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, notesPath); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { testBeforeQuarantine = nil }()

	err = Remove(context.Background(), fx.recovery)
	if err == nil || !strings.Contains(err.Error(), "live file changed since salvage") {
		t.Fatalf("err=%v", err)
	}
	gotNotes, err := os.ReadFile(notesPath)
	if err != nil || string(gotNotes) != "replacement\n" {
		t.Fatalf("replacement inode disturbed: %q %v", gotNotes, err)
	}
	brief, err := os.ReadFile(filepath.Join(fx.recovery, ".brief.md"))
	if err != nil || string(brief) != "agent brief\n" {
		t.Fatalf("earlier removed file not restored: %q %v", brief, err)
	}
}

func TestRemovePreservesInPlaceEditedFileAndRestoresEarlierFiles(t *testing.T) {
	fx := newRecovery(t)
	notes := []byte("notes\n")
	notesPath := filepath.Join(fx.recovery, "notes.txt")
	for _, path := range []string{notesPath, filepath.Join(fx.bundle, "untracked", "notes.txt")} {
		if err := os.WriteFile(path, notes, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manifestPath := filepath.Join(fx.bundle, "manifest.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest vcs.SalvageManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Untracked = append(manifest.Untracked, vcs.SalvageFile{Path: "notes.txt", Size: int64(len(notes)), SHA256: sum(notes)})
	if data, err = json.Marshal(manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	// After preflight verification and .brief.md removal, overwrite notes.txt in
	// place (keeping the exact same inode) before quarantine.
	testBeforeQuarantine = func(rel string) {
		if rel != "notes.txt" {
			return
		}
		if err := os.WriteFile(notesPath, []byte("in-place-edit\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { testBeforeQuarantine = nil }()

	err = Remove(context.Background(), fx.recovery)
	if err == nil || !strings.Contains(err.Error(), "live file changed since salvage") {
		t.Fatalf("err=%v", err)
	}
	gotNotes, err := os.ReadFile(notesPath)
	if err != nil || string(gotNotes) != "in-place-edit\n" {
		t.Fatalf("in-place edited file disturbed: %q %v", gotNotes, err)
	}
	brief, err := os.ReadFile(filepath.Join(fx.recovery, ".brief.md"))
	if err != nil || string(brief) != "agent brief\n" {
		t.Fatalf("earlier removed file not restored: %q %v", brief, err)
	}
}
