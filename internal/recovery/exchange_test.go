package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeAnswers(t *testing.T, dir string, answers ...ExchangeAnswer) {
	t.Helper()
	if answers == nil {
		answers = []ExchangeAnswer{}
	}
	data, err := json.Marshal(ExchangeAnswers{Schema: AnswersSchema, Answers: answers})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ExchangeAnswersFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The exchange carries a whole review: hostctl asks in asks.json, a decider
// answers in answers.json, and the answer authorises removal only under the
// same bound, fresh, attributable rule as any other authority.
func TestExchangeReviewAsksThenAuthorizesBoundAnswer(t *testing.T) {
	fx := newRecovery(t)
	ctx := context.Background()
	if err := os.RemoveAll(filepath.Join(fx.recovery, "node_modules")); err != nil {
		t.Fatal(err)
	}
	recs, _, err := Enumerate(ctx, filepath.Dir(fx.bundle))
	if err != nil || len(recs) != 1 {
		t.Fatalf("enumerate = %+v %v", recs, err)
	}
	dir := filepath.Join(t.TempDir(), "exchange")
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	clock := now
	opts := ReviewOptions{Authority: &Exchange{Dir: dir, Now: func() time.Time { return clock }}, AuthorityID: AuthorityExchange, RegenerableNames: []string{"node_modules"}, MaxItems: 5, MaxAge: 24 * time.Hour, Now: now}

	doc, stats := Review(ctx, Document{Schema: DocumentSchema}, recs, 0, opts)
	if stats.Asked != 1 || stats.FileErrors != 0 {
		t.Fatalf("ask pass stats=%+v", stats)
	}
	item := doc.Items[0]
	if !strings.HasPrefix(item.AskID, "exchange:") || item.AskedBy != ExchangeAsker || item.Outcome != OutcomePending {
		t.Fatalf("item = %+v", item)
	}
	asks, err := ReadExchangeAsks(filepath.Join(dir, ExchangeAsksFile))
	if err != nil || len(asks.Asks) != 1 {
		t.Fatalf("asks = %+v %v", asks, err)
	}
	ask := asks.Asks[0]
	if ask.AskID != item.AskID || ask.Recovery != fx.recovery || ask.StateDigest != item.StateDigest || ask.Recommend != AnswerReclaim || !strings.Contains(ask.Body, "lane/work") {
		t.Fatalf("ask = %+v", ask)
	}
	if st, err := os.Stat(filepath.Join(dir, ExchangeAsksFile)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("asks file mode = %v %v", st, err)
	}

	// No answers file yet: looked, nothing answered.
	opts.Authority = &Exchange{Dir: dir}
	opts.Now = now.Add(time.Hour)
	doc, stats = Review(ctx, doc, recs, 0, opts)
	if stats.Pending != 1 || stats.ReadErrors != 0 || stats.Asked != 0 {
		t.Fatalf("unanswered pass stats=%+v", stats)
	}

	// The asker cannot answer for itself.
	writeAnswers(t, dir, ExchangeAnswer{AskID: item.AskID, Outcome: OutcomeAnswered, Answer: "Reclaim", Responder: ExchangeAsker, AnsweredAt: now.Add(30 * time.Minute).Format(time.RFC3339)})
	opts.Authority = &Exchange{Dir: dir}
	self, _ := Review(ctx, doc, recs, 0, opts)
	live, liveErr := Bind(ctx, fx.recovery)
	if _, reason := Authorize(self.Items[0], live, liveErr, opts.Now, 24*time.Hour); reason != "recovery_decider_unattributable" {
		t.Fatalf("self-answered reason = %q", reason)
	}

	writeAnswers(t, dir, ExchangeAnswer{AskID: item.AskID, Outcome: OutcomeAnswered, Answer: " reclaim ", Responder: "operator", AnsweredAt: now.Add(30 * time.Minute).Format(time.RFC3339)})
	opts.Authority = &Exchange{Dir: dir}
	doc, stats = Review(ctx, doc, recs, 0, opts)
	if stats.Answered != 1 || doc.Items[0].Decision != DecisionReclaim || doc.Items[0].DecidedBy != "operator" {
		t.Fatalf("answered pass stats=%+v item=%+v", stats, doc.Items[0])
	}
	if err := doc.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, reason := Authorize(doc.Items[0], live, liveErr, opts.Now, 24*time.Hour); reason != "" {
		t.Fatalf("bound fresh exchange answer refused: %s", reason)
	}

	// A changed tree voids the answer and replaces the ask in asks.json.
	if err := os.WriteFile(filepath.Join(fx.recovery, "late.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, changedErr := Bind(ctx, fx.recovery)
	if _, reason := Authorize(doc.Items[0], changed, changedErr, opts.Now, 24*time.Hour); reason != "recovery_state_changed" {
		t.Fatalf("changed tree reason = %q", reason)
	}
	clock = now.Add(2 * time.Hour)
	opts.Authority = &Exchange{Dir: dir, Now: func() time.Time { return clock }}
	doc, stats = Review(ctx, doc, recs, 0, opts)
	if stats.Asked != 1 || doc.Items[0].AskID == item.AskID {
		t.Fatalf("changed tree was not re-asked: stats=%+v item=%+v", stats, doc.Items[0])
	}
	asks, err = ReadExchangeAsks(filepath.Join(dir, ExchangeAsksFile))
	if err != nil || len(asks.Asks) != 1 || asks.Asks[0].AskID != doc.Items[0].AskID {
		t.Fatalf("asks after re-ask = %+v %v", asks, err)
	}
}

func TestExchangeClosedAndUnclearAnswersAuthorizeNothing(t *testing.T) {
	dir := t.TempDir()
	writeAnswers(t, dir,
		ExchangeAnswer{AskID: "exchange:closed", Outcome: OutcomeClosed, Responder: "operator", AnsweredAt: "2026-10-20T12:00:00Z"},
		ExchangeAnswer{AskID: "exchange:other", Outcome: OutcomeAnswered, Answer: "maybe later", Responder: "operator", AnsweredAt: "2026-10-20T12:00:00Z"},
	)
	e := &Exchange{Dir: dir}
	if a, err := e.Read(context.Background(), "exchange:closed"); err != nil || a.Outcome != OutcomeClosed {
		t.Fatalf("closed = %+v %v", a, err)
	}
	a, err := e.Read(context.Background(), "exchange:other")
	if err != nil || a.Outcome != OutcomeAnswered || DecisionFor(a.Text) != "" {
		t.Fatalf("unoffered answer = %+v %v", a, err)
	}
	if a, err := e.Read(context.Background(), "exchange:unknown"); err != nil || a.Outcome != OutcomePending {
		t.Fatalf("unanswered = %+v %v", a, err)
	}
}

// Every way an answers file can be untrustworthy is a read error, never an
// empty answer: the review run reports itself limited and decides nothing.
func TestExchangeAnswersRefusals(t *testing.T) {
	valid := `{"schema":"hostctl-review-answers/1","answers":[{"ask_id":"exchange:a","outcome":"answered","answer":"Keep","responder":"operator","answered_at":"2026-10-20T12:00:00Z"}]}`
	for _, tc := range []struct {
		name    string
		content string
		mode    os.FileMode
		setup   func(t *testing.T, dir string)
	}{
		{name: "group_readable", content: valid, mode: 0o640},
		{name: "world_writable", content: valid, mode: 0o602},
		{name: "symlink", setup: func(t *testing.T, dir string) {
			target := filepath.Join(dir, "elsewhere.json")
			if err := os.WriteFile(target, []byte(valid), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, ExchangeAnswersFile)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "directory", setup: func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, ExchangeAnswersFile), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "oversized", content: `{"schema":"hostctl-review-answers/1","answers":[],"pad":"` + strings.Repeat("x", MaxAnswersBytes) + `"}`, mode: 0o600},
		{name: "malformed", content: `{"schema":`, mode: 0o600},
		{name: "unknown_field", content: `{"schema":"hostctl-review-answers/1","answers":[],"extra":1}`, mode: 0o600},
		{name: "duplicate_key", content: `{"schema":"hostctl-review-answers/1","schema":"hostctl-review-answers/1","answers":[]}`, mode: 0o600},
		{name: "wrong_schema", content: `{"schema":"hostctl-review-answers/2","answers":[]}`, mode: 0o600},
		{name: "answers_missing", content: `{"schema":"hostctl-review-answers/1"}`, mode: 0o600},
		{name: "answers_null", content: `{"schema":"hostctl-review-answers/1","answers":null}`, mode: 0o600},
		{name: "foreign_ask_id", content: strings.Replace(valid, "exchange:a", "event:a", 1), mode: 0o600},
		{name: "bare_prefix", content: strings.Replace(valid, "exchange:a", "exchange:", 1), mode: 0o600},
		{name: "duplicate_ask", content: `{"schema":"hostctl-review-answers/1","answers":[{"ask_id":"exchange:a","outcome":"closed","responder":"o","answered_at":"2026-10-20T12:00:00Z"},{"ask_id":"exchange:a","outcome":"closed","responder":"o","answered_at":"2026-10-20T12:00:00Z"}]}`, mode: 0o600},
		{name: "no_responder", content: strings.Replace(valid, `"operator"`, `" "`, 1), mode: 0o600},
		{name: "local_time", content: strings.Replace(valid, "2026-10-20T12:00:00Z", "2026-10-20T12:00:00+02:00", 1), mode: 0o600},
		{name: "no_time", content: strings.Replace(valid, "2026-10-20T12:00:00Z", "", 1), mode: 0o600},
		{name: "empty_answer", content: strings.Replace(valid, `"Keep"`, `"  "`, 1), mode: 0o600},
		{name: "closed_with_answer", content: strings.Replace(valid, `"answered"`, `"closed"`, 1), mode: 0o600},
		{name: "unknown_outcome", content: strings.Replace(valid, `"answered"`, `"pending"`, 1), mode: 0o600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.setup != nil {
				tc.setup(t, dir)
			} else {
				path := filepath.Join(dir, ExchangeAnswersFile)
				if err := os.WriteFile(path, []byte(tc.content), tc.mode); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, tc.mode); err != nil {
					t.Fatal(err)
				}
			}
			e := &Exchange{Dir: dir}
			if a, err := e.Read(context.Background(), "exchange:a"); err == nil {
				t.Fatalf("untrustworthy answers were read as %+v", a)
			}
		})
	}
}

// An asks file hostctl cannot read back is never overwritten: whatever is
// there stays, and the ask fails.
func TestExchangeNeverOverwritesUnreadableAsks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ExchangeAsksFile)
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := &Exchange{Dir: dir}
	if _, _, err := e.File(context.Background(), Ask{Recovery: "/salvage/b/worktree", StateDigest: "d", Recommend: AnswerKeep}); err == nil {
		t.Fatal("ask filed over an unreadable asks file")
	}
	if data, _ := os.ReadFile(path); string(data) != "not json" {
		t.Fatalf("asks file was replaced: %q", data)
	}
	if _, _, err := e.File(context.Background(), Ask{Recovery: "relative", StateDigest: "d"}); err == nil {
		t.Fatal("ask without a canonical recovery was filed")
	}
}

// Asks about recoveries that no longer exist are dropped when the next ask is
// filed, so the asks file cannot grow without bound.
func TestExchangeDropsAsksForVanishedRecoveries(t *testing.T) {
	dir := t.TempDir()
	gone := filepath.Join(t.TempDir(), "gone", "worktree")
	kept := t.TempDir()
	e := &Exchange{Dir: dir}
	for _, rec := range []string{gone, kept} {
		if _, _, err := e.File(context.Background(), Ask{Recovery: rec, StateDigest: "d", Recommend: AnswerKeep}); err != nil {
			t.Fatal(err)
		}
	}
	asks, err := ReadExchangeAsks(filepath.Join(dir, ExchangeAsksFile))
	if err != nil || len(asks.Asks) != 1 || asks.Asks[0].Recovery != kept {
		t.Fatalf("asks = %+v %v", asks, err)
	}
}

func TestAuthorityForShippedReaders(t *testing.T) {
	if a, err := AuthorityFor(AuthorityANX, "ops", "", "", nil); err != nil || a.(ANX).Workspace != "ops" {
		t.Fatalf("anx = %+v %v", a, err)
	}
	if a, err := AuthorityFor(AuthorityExchange, "", "/x", "/s", nil); err != nil || a.(*Exchange).Dir != "/x" {
		t.Fatalf("exchange = %+v %v", a, err)
	}
	if _, err := AuthorityFor("other", "", "", "", nil); err == nil {
		t.Fatal("unshipped authority was built")
	}
	if AuthorityAssurance(AuthorityANX) == AuthorityAssurance(AuthorityExchange) || AuthorityAssurance("other") != "" {
		t.Fatal("authorities with different responder attribution are indistinguishable")
	}
}

// An exchange directory that resolves into the salvage root, through a
// symlink the lexical config check cannot see, files and reads nothing, so
// no salvaged file named asks.json can be replaced.
func TestExchangeRefusesDirectoryResolvingIntoSalvageRoot(t *testing.T) {
	base := t.TempDir()
	salvage := filepath.Join(base, "salvage")
	if err := os.MkdirAll(salvage, 0o700); err != nil {
		t.Fatal(err)
	}
	salvaged := filepath.Join(salvage, ExchangeAsksFile)
	if err := os.WriteFile(salvaged, []byte("salvaged content"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "review-exchange")
	if err := os.Symlink(salvage, link); err != nil {
		t.Fatal(err)
	}
	e := &Exchange{Dir: link, SalvageRoot: salvage}
	if _, _, err := e.File(context.Background(), Ask{Recovery: filepath.Join(salvage, "b", "worktree"), StateDigest: "d", Recommend: AnswerKeep}); err == nil {
		t.Fatal("ask filed into the salvage root")
	}
	if data, _ := os.ReadFile(salvaged); string(data) != "salvaged content" {
		t.Fatalf("salvaged file replaced: %q", data)
	}
	if _, err := e.Read(context.Background(), "exchange:a"); err == nil {
		t.Fatal("answers read from inside the salvage root")
	}
	inside := &Exchange{Dir: filepath.Join(salvage, "sub"), SalvageRoot: salvage}
	if _, _, err := inside.File(context.Background(), Ask{Recovery: "/x/worktree", StateDigest: "d"}); err == nil {
		t.Fatal("ask filed below the salvage root")
	}
	outside := &Exchange{Dir: filepath.Join(base, "elsewhere"), SalvageRoot: salvage}
	if _, _, err := outside.File(context.Background(), Ask{Recovery: "/x/worktree", StateDigest: "d"}); err != nil {
		t.Fatalf("exchange outside the salvage root refused: %v", err)
	}
}

// TestExchangeCreatesNothingInsideSalvageRoot covers the refusal happening
// before any directory is made: a configured path whose missing tail lies in
// the salvage root, directly or through a symlinked ancestor, is refused
// without creating that tail among salvaged content.
func TestExchangeCreatesNothingInsideSalvageRoot(t *testing.T) {
	base := t.TempDir()
	salvage := filepath.Join(base, "salvage")
	if err := os.MkdirAll(salvage, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(salvage, link); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(base, "dangling")
	if err := os.Symlink(filepath.Join(salvage, "absent"), dangling); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{
		"missing directory below the root":       filepath.Join(salvage, "direct", "deeper"),
		"missing directory below a symlink":      filepath.Join(link, "through", "deeper"),
		"dangling symlink into the root":         dangling,
		"missing directory below a dangling one": filepath.Join(dangling, "deeper"),
	} {
		e := &Exchange{Dir: dir, SalvageRoot: salvage}
		if _, _, err := e.File(context.Background(), Ask{Recovery: "/x/worktree", StateDigest: "d"}); err == nil {
			t.Fatalf("%s: ask filed", name)
		}
	}
	entries, err := os.ReadDir(salvage)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("refused exchange created %q inside the salvage root", entries[0].Name())
	}
}

// A salvage root that does not exist yet is still the place recoveries will
// land, so nothing may be created where it would be.
func TestExchangeCreatesNothingInsideAbsentSalvageRoot(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "parent")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}
	salvage := filepath.Join(parent, "salvage")
	e := &Exchange{Dir: filepath.Join(link, "salvage", "exchange"), SalvageRoot: salvage}
	if _, _, err := e.File(context.Background(), Ask{Recovery: "/x/worktree", StateDigest: "d"}); err == nil {
		t.Fatal("ask filed below a salvage root that does not exist yet")
	}
	if _, err := os.Lstat(salvage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused exchange created the salvage root: %v", err)
	}
	outside := &Exchange{Dir: filepath.Join(base, "exchange"), SalvageRoot: salvage}
	if _, _, err := outside.File(context.Background(), Ask{Recovery: "/x/worktree", StateDigest: "d"}); err != nil {
		t.Fatalf("exchange beside an absent salvage root refused: %v", err)
	}
}
