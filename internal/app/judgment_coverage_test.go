package app

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/schema"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/judgment"
)

func coverageStream(rows []judgment.Evidence) []byte {
	verdicts := []judgment.Verdict{}
	for _, e := range rows {
		verdicts = append(verdicts, judgment.Verdict{Path: e.Path, Decision: "retain", RemoteEvidence: []string{}, Reason: "local changes need retention", StateDigest: e.StateDigest})
	}
	data, _ := json.Marshal(map[string]any{"verdicts": verdicts})
	message := map[string]any{"role": "assistant", "provider": "zai", "model": "glm-5.3-flash", "stopReason": "stop", "content": []any{map[string]any{"type": "text", "text": string(data)}}}
	start, _ := json.Marshal(map[string]any{"type": "message_start", "message": message})
	end, _ := json.Marshal(map[string]any{"type": "message_end", "message": message})
	return append(append(start, '\n'), end...)
}

func coverageEvidence(paths []string, carry []judgment.Verdict) []judgment.Evidence {
	prior := verdictsByPath(carry)
	out := []judgment.Evidence{}
	for _, path := range paths {
		e := judgment.Evidence{Path: path, StateDigest: judgment.Digest([]byte(path)), Status: "## topic\n M tracked", RemoteEvidence: []string{"origin contains HEAD"}}
		e.Unchanged = prior[path].StateDigest == e.StateDigest
		out = append(out, e)
	}
	return out
}

func TestJudgeCoverageConvergesWithinCeilingOfModelBudget(t *testing.T) {
	const n, budget = 7, 3
	path := filepath.Join(t.TempDir(), "judgment.json")
	policy := []byte("fixture")
	now := time.Now().UTC()
	paths := []string{"/old-valid"}
	sizes := map[string]int64{"/old-valid": 1 << 40}
	for i := 0; i < n; i++ {
		p := fmt.Sprintf("/tree-%d", i)
		paths = append(paths, p)
		sizes[p] = int64(i+1) << 30
	}
	oldTime := now.Add(-time.Hour).Format(time.RFC3339Nano)
	old := judgment.Verdict{Path: "/old-valid", StateDigest: judgment.Digest([]byte("/old-valid")), Decision: "retain", Reason: "retain local work", RemoteEvidence: []string{}, Source: judgment.SourceHost, JudgedAt: oldTime}
	d := judgment.Document{Protocol: judgment.Protocol, AuthorityID: "fixture", GeneratedAt: now.Format(time.RFC3339Nano), TTLSeconds: judgment.DefaultTTL, PolicyDigest: judgment.Digest(policy), Publisher: judgment.HostPublisher, Verdicts: []judgment.Verdict{old}}
	if err := judgment.Write(path, d); err != nil {
		t.Fatal(err)
	}
	judged := map[string]int{}
	for run := 0; run < (n+budget-1)/budget; run++ {
		previous := judgment.Read(path, "fixture", judgment.Digest(policy), now, 0)
		carry := carriedVerdicts(previous)
		orderJudgePaths(paths, previous, sizes)
		window := judgeEvidenceWindow(context.Background(), coverageEvidence(paths, carry), judgment.HostPolicy{}, budget)
		if len(window.Model) != min(budget, n-run*budget) {
			t.Fatalf("run %d repeated known trees: %+v", run, window)
		}
		for _, e := range window.Model {
			judged[e.Path]++
			if e.Path == "/old-valid" {
				t.Fatal("valid unchanged retain consumed model slot")
			}
		}
		if run == 0 && window.Model[0].Path != "/tree-6" {
			t.Fatalf("largest uncovered tree not first: %+v", window.Model)
		}
		_, code, err := judgment.Publish(context.Background(), path, "fixture", policy, window.Model, window.Host, carry, previous.Document.Publisher, "", now, coverageStream)
		if err != nil {
			t.Fatal(code, err)
		}
		published := judgment.Read(path, "fixture", judgment.Digest(policy), now, 0)
		metrics := judgeClassResult{}
		judgeCoverage(&metrics, paths, published)
		if !metrics.CoverageKnown || metrics.UnevaluatedRemaining != max(0, n-(run+1)*budget) {
			t.Fatal(metrics)
		}
		if verdictsByPath(published.Document.Verdicts)[old.Path].JudgedAt != oldTime {
			t.Fatal("carrying renewed TTL")
		}
	}
	if len(judged) != n {
		t.Fatal(judged)
	}
	for _, count := range judged {
		if count != 1 {
			t.Fatal(judged)
		}
	}
}

func TestJudgeDeadlineResumesUnpublishedCandidatesBeforeCarriedRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "judgment.json")
	policy := []byte("fixture")
	now := time.Now().UTC()
	paths := []string{"/a", "/b", "/c", "/d", "/e", "/f", "/g"}
	evidence := coverageEvidence(paths, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, _, err := judgment.Publish(ctx, path, "fixture", policy, evidence, nil, nil, judgment.Publisher{}, "/g", now, func(batch []judgment.Evidence) []byte { cancel(); return coverageStream(batch) })
	if err == nil {
		t.Fatal("deadline hidden")
	}
	previous := judgment.Read(path, "fixture", judgment.Digest(policy), now, 0)
	if !previous.Answering || len(previous.Document.Verdicts) != 4 {
		t.Fatalf("completed sub-batch lost: %+v", previous)
	}
	sizes := map[string]int64{}
	for _, p := range paths {
		sizes[p] = 1
	}
	orderJudgePaths(paths, previous, sizes)
	if !reflect.DeepEqual(paths[:3], []string{"/e", "/f", "/g"}) {
		t.Fatal(paths)
	}
	carry := carriedVerdicts(previous)
	window := judgeEvidenceWindow(context.Background(), coverageEvidence(paths, carry), judgment.HostPolicy{}, 4)
	if len(window.Model) != 3 {
		t.Fatal(window)
	}
	_, code, err := judgment.Publish(context.Background(), path, "fixture", policy, window.Model, nil, carry, previous.Document.Publisher, "", now, coverageStream)
	if err != nil {
		t.Fatal(code, err)
	}
	metrics := judgeClassResult{}
	judgeCoverage(&metrics, paths, judgment.Read(path, "fixture", judgment.Digest(policy), now, 0))
	if metrics.UnevaluatedRemaining != 0 {
		t.Fatal(metrics)
	}
}

func TestJudgeOrdersExpiredAndUnseenBeforeTransientAndValid(t *testing.T) {
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "judgment.json")
	policy := []byte("fixture")
	d := judgment.Document{Protocol: judgment.Protocol, AuthorityID: "fixture", GeneratedAt: now.Format(time.RFC3339Nano), TTLSeconds: judgment.DefaultTTL, PolicyDigest: judgment.Digest(policy), Publisher: judgment.HostPublisher, Verdicts: []judgment.Verdict{}}
	for _, name := range []string{"expired", "transient", "valid"} {
		v := judgment.Verdict{Path: "/" + name, Decision: "retain", Reason: "retain", StateDigest: strings.Repeat("a", 64), RemoteEvidence: []string{}, Source: judgment.SourceHost}
		if name == "expired" {
			v.JudgedAt = now.Add(-7 * time.Hour).Format(time.RFC3339Nano)
		}
		if name == "transient" {
			v.Decision = "uncertain"
			v.Reason = "host evidence incomplete: origin fetch failed"
		}
		d.Verdicts = append(d.Verdicts, v)
	}
	if err := judgment.Write(path, d); err != nil {
		t.Fatal(err)
	}
	paths := []string{"/valid", "/transient", "/unseen", "/expired"}
	orderJudgePaths(paths, judgment.Read(path, "fixture", d.PolicyDigest, now, 0), map[string]int64{"/valid": 100, "/transient": 90, "/unseen": 1, "/expired": 2})
	if !reflect.DeepEqual(paths, []string{"/expired", "/unseen", "/transient", "/valid"}) {
		t.Fatal(paths)
	}
}

func TestJudgeCarriesUnchangedRetainButRefreshesChangedTree(t *testing.T) {
	_, _, path, _, d := appJudgmentFixture(t)
	previous := d.Verdicts[0]
	previous.Decision = "retain"
	collected := collectPassEvidenceWithPrevious(context.Background(), judgment.NewCollector(), []string{path}, "origin", map[string]judgment.Verdict{path: previous})
	if !collected[0].Unchanged {
		t.Fatal(collected)
	}
	if err := os.WriteFile(filepath.Join(path, "tracked.txt"), []byte("different local content\n"), 0600); err != nil {
		t.Fatal(err)
	}
	collected = collectPassEvidenceWithPrevious(context.Background(), judgment.NewCollector(), []string{path}, "origin", map[string]judgment.Verdict{path: previous})
	if collected[0].Unchanged || collected[0].StateDigest == previous.StateDigest {
		t.Fatal("changed state reused old verdict", collected)
	}
}

func TestJudgeSizesUseContentBytesAndReportIncompleteMeasurements(t *testing.T) {
	root := t.TempDir()
	small, large := filepath.Join(root, "small"), filepath.Join(root, "large")
	for path, size := range map[string]int64{small: 1024, large: 1 << 30} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(filepath.Join(path, "data"))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(size); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()
	}
	sizes, incomplete := judgeSizes(context.Background(), []string{small, large})
	if incomplete != 0 || sizes[small] != 1024 || sizes[large] != 1<<30 {
		t.Fatal(sizes, incomplete)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, incomplete = judgeSizes(ctx, []string{small, large})
	if incomplete != 2 {
		t.Fatal("sizing cancellation hidden", incomplete)
	}
}

func TestJudgeRetriesTransientFailureNextRunAndReportsCooldown(t *testing.T) {
	f, a, path, cl, _ := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	if err := os.Remove(cl.Judgment.Document); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(f.root, "missing-origin.git")
	command := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(gittool.Path, append([]string{"-C", path}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	command("remote", "set-url", "origin", bad)
	clock := f.now
	a.Now = func() time.Time { return clock }
	for run := 0; run < 3; run++ {
		env, exit := a.Run(Request{Command: "storage.judge", ConfigPath: f.configDir})
		if exit != contract.ExitOK {
			t.Fatal(exit, env)
		}
		result := env.Result.(judgeResult)
		r := result.Classes[0]
		if !r.CoverageKnown || r.UnevaluatedRemaining != 0 || r.TransientRemaining != 1 || r.ModelJudged != 0 {
			t.Fatal(r)
		}
		if run == 0 && (r.TransientRetries != 0 || r.HostDecided != 1) {
			t.Fatal(r)
		}
		if run == 1 && (r.TransientRetries != 1 || r.HostDecided != 1) {
			t.Fatal("not retried on next run", r)
		}
		if run == 2 && (r.TransientRetries != 0 || r.TransientDeferred != 1 || r.HostDecided != 0) {
			t.Fatal("repeated failure did not back off", r)
		}
		p := storageeval.JudgmentProbe(cl, clock)
		if p.Evaluate(path).Decision != "uncertain" {
			t.Fatal("failed evidence became reclaim", p)
		}
		data, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		validator, err := schema.NewValidator()
		if err != nil {
			t.Fatal(err)
		}
		if errors := validator.ValidateJSON("hostctl/storage-judge/1.0", data); len(errors) != 0 {
			t.Fatal(errors)
		}
	}
	// A new live collection after the per-tree deadline supplies every proof.
	command("remote", "set-url", "origin", filepath.Join(f.root, "origin.git"))
	command("restore", "tracked.txt")
	clock = clock.Add(2 * time.Minute)
	env, exit := a.Run(Request{Command: "storage.judge", ConfigPath: f.configDir})
	if exit != contract.ExitOK {
		t.Fatal(exit, env)
	}
	r := env.Result.(judgeResult).Classes[0]
	p := storageeval.JudgmentProbe(cl, clock)
	if r.TransientRetries != 1 || r.TransientRemaining != 0 || p.Evaluate(path).Decision != "reclaim" {
		t.Fatal("fresh evidence did not recover", r, p)
	}
	if v := verdictsByPath(p.Document.Verdicts)[path]; v.TransientFailures != 0 || v.RetryAfter != "" {
		t.Fatal(v)
	}
}

func TestJudgeCollectionBoundsConcurrentFetchWork(t *testing.T) {
	paths := make([]string, 20)
	for i := range paths {
		paths[i] = fmt.Sprintf("/work/%d", i)
	}
	var active, peak atomic.Int32
	started := make(chan struct{}, len(paths))
	release := make(chan struct{})
	done := make(chan []judgment.Evidence, 1)
	go func() {
		done <- collectPassEvidenceUsing(context.Background(), paths, "origin", nil, func(_ context.Context, path, remote string) judgment.Evidence {
			n := active.Add(1)
			for p := peak.Load(); n > p; p = peak.Load() {
				if peak.CompareAndSwap(p, n) {
					break
				}
			}
			started <- struct{}{}
			<-release
			active.Add(-1)
			return judgment.Evidence{Path: path}
		}, nil)
	}()
	for i := 0; i < judgeCollectWorkers; i++ {
		<-started
	}
	close(release)
	got := <-done
	if len(got) != len(paths) || peak.Load() > judgeCollectWorkers || peak.Load() != 4 {
		t.Fatal(len(got), peak.Load())
	}
	for i, e := range got {
		if e.Path != paths[i] {
			t.Fatal("collection order changed", got)
		}
	}
}

func TestJudgeCoverageUnknownNeverLooksComplete(t *testing.T) {
	metrics := judgeClassResult{}
	judgeCoverage(&metrics, []string{"/a", "/b"}, judgment.Probe{Code: "judgment_document_invalid"})
	if metrics.CoverageKnown || metrics.UnevaluatedRemaining != 2 || metrics.Matched != 2 {
		t.Fatal(metrics)
	}
}

func TestJudgeRecollectsRemoteProbeFailuresDespiteUnchangedLocalState(t *testing.T) {
	for _, problem := range []string{
		"prescribed remote default branch evidence unavailable",
		"open pull request head ancestry unavailable",
		"prescribed remote fetch identity changed during evidence collection",
	} {
		t.Run(problem, func(t *testing.T) {
			e := judgment.Evidence{Path: "/work/a", StateDigest: judgment.Digest([]byte("unchanged local state")), Status: "## topic", Completion: "concluded", RemoteEvidence: []string{"origin contains HEAD"}, Problem: problem}
			previous, ok := judgment.HostVerdict(e)
			if !ok || previous.Decision != "uncertain" {
				t.Fatal(previous)
			}
			calls := 0
			collected := collectPassEvidenceUsing(context.Background(), []string{e.Path}, "origin", map[string]judgment.Verdict{e.Path: previous}, func(_ context.Context, path, remote string) judgment.Evidence {
				calls++
				fresh := e
				fresh.Problem = ""
				return fresh
			}, func(context.Context, string) (judgment.Evidence, error) {
				t.Error("failed remote evidence was reused on an unchanged local snapshot")
				return e, nil
			})
			window := judgeEvidenceWindow(context.Background(), collected, judgment.HostPolicy{}, 1)
			if calls != 1 || collected[0].Unchanged || len(window.Host) != 1 || window.Host[0].Decision != "reclaim" || len(window.Model) != 0 {
				t.Fatal("next run did not collect fresh remote proof", calls, collected, window)
			}
		})
	}
}

func TestJudgeRefreshesExpiringReclaimFromFreshRemoteEvidence(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 20, 0, 0, time.UTC)
	d := judgment.Document{Protocol: judgment.Protocol, AuthorityID: "fixture", GeneratedAt: now.Format(time.RFC3339Nano), TTLSeconds: judgment.DefaultTTL, PolicyDigest: judgment.Digest([]byte("policy")), Publisher: judgment.HostPublisher, Verdicts: []judgment.Verdict{}}
	for _, item := range []struct {
		path, decision string
		age            time.Duration
	}{
		{"/expiring", "reclaim", 5*time.Hour + 55*time.Minute},
		{"/usable", "reclaim", time.Hour},
		{"/retain", "retain", 5*time.Hour + 55*time.Minute},
	} {
		d.Verdicts = append(d.Verdicts, judgment.Verdict{Path: item.path, Decision: item.decision, Source: judgment.SourceHost, StateDigest: judgment.Digest([]byte(item.path)), Reason: "previous", RemoteEvidence: []string{"previous remote proof"}, JudgedAt: now.Add(-item.age).Format(time.RFC3339Nano)})
	}
	path := filepath.Join(t.TempDir(), "judgment.json")
	if err := judgment.Write(path, d); err != nil {
		t.Fatal(err)
	}
	previous := judgment.Read(path, "fixture", d.PolicyDigest, now, 0)
	if !previous.Answering {
		t.Fatal(previous)
	}
	carry := carriedVerdicts(previous)
	reusable := reusableJudgeVerdicts(previous, carry, 45*time.Minute)
	if len(reusable) != 2 || reusable["/usable"].Path == "" || reusable["/retain"].Path == "" {
		t.Fatal(reusable)
	}
	paths := []string{"/usable", "/retain", "/expiring"}
	orderJudgePaths(paths, previous, nil, 45*time.Minute)
	if paths[0] != "/expiring" {
		t.Fatal(paths)
	}
	calls := 0
	collected := collectPassEvidenceUsing(context.Background(), []string{"/expiring"}, "origin", reusable, func(_ context.Context, path, remote string) judgment.Evidence {
		calls++
		return judgment.Evidence{Path: path, StateDigest: judgment.Digest([]byte(path)), Problem: "remote unavailable"}
	}, func(context.Context, string) (judgment.Evidence, error) {
		t.Fatal("local equality bypassed fresh remote collection")
		return judgment.Evidence{}, nil
	})
	if calls != 1 || collected[0].Unchanged || collected[0].Problem == "" {
		t.Fatal(collected)
	}
	// Scheduling never renews a carry, and a newly unavailable remote cannot
	// silently turn old evidence into a fresh reclaim.
	if previous.ExpiresWithin(d.Verdicts[0], 4*time.Minute) || !previous.ExpiresWithin(d.Verdicts[0], 5*time.Minute) || carry[0].JudgedAt != d.Verdicts[0].JudgedAt {
		t.Fatal("TTL boundary changed")
	}
	window := judgeEvidenceWindow(context.Background(), collected, judgment.HostPolicy{}, 1)
	if len(window.Host) != 1 || window.Host[0].Decision != "uncertain" {
		t.Fatal(window)
	}
}

func TestJudgeRemoteRefreshKeepsValidCarryUntilReplaced(t *testing.T) {
	v := judgment.Verdict{Path: "/work/a", StateDigest: judgment.Digest([]byte("same local state")), JudgedAt: "2026-10-23T08:00:00Z", Decision: "reclaim"}
	prior := map[string]judgment.Verdict{v.Path: v}
	for _, unchanged := range []bool{false, true} {
		e := judgment.Evidence{Path: v.Path, StateDigest: v.StateDigest, Unchanged: unchanged}
		if !judgeCarryMatches(e, prior) {
			t.Fatal("fresh remote collection erased a matching carry", e)
		}
		e.StateDigest = judgment.Digest([]byte("changed local state"))
		if judgeCarryMatches(e, prior) {
			t.Fatal("changed local state reused old admission")
		}
		e.StateDigest = ""
		if judgeCarryMatches(e, prior) {
			t.Fatal("unobserved state reused old admission")
		}
	}
	if judgeCarryMatches(judgment.Evidence{Path: "/missing", StateDigest: v.StateDigest}, prior) {
		t.Fatal("carry crossed candidate paths")
	}
}
