package judgment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func stream(t *testing.T, provider, model string, verdicts []Verdict) []byte {
	t.Helper()
	content, _ := json.Marshal(map[string]any{"verdicts": verdicts})
	msg := map[string]any{"role": "assistant", "provider": provider, "model": model, "stopReason": "stop", "content": []any{map[string]any{"type": "text", "text": string(content)}}}
	start, err := json.Marshal(map[string]any{"type": "message_start", "message": msg})
	if err != nil {
		t.Fatal(err)
	}
	user, _ := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{"role": "user", "content": []any{}}})
	delta, _ := json.Marshal(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "thinking_delta", "delta": "noise"}})
	end, err := json.Marshal(map[string]any{"type": "message_end", "message": msg})
	if err != nil {
		t.Fatal(err)
	}
	return append(append(append(append(append(user, '\n'), start...), '\n'), delta...), append(append([]byte{'\n'}, end...), '\n')...)
}
func TestPublisherWithStub(t *testing.T) {
	for _, kind := range []string{"reclaim", "wrong_model", "invented_evidence", "missing_omp", "echoed_model", "truncated"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			stub := filepath.Join(dir, "omp")
			out := filepath.Join(dir, "stream")
			args := filepath.Join(dir, "args")
			prompt := filepath.Join(dir, "prompt")
			script := "#!/bin/sh\n/usr/bin/printf '%s\\n' \"$@\" > \"$JUDGE_ARGS\"\nfor a in \"$@\"; do case \"$a\" in @*) /bin/cat \"${a#@}\" > \"$JUDGE_PROMPT\";; esac; done\n/bin/cat \"$JUDGE_STREAM\"\n"
			if err := os.WriteFile(stub, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			t.Setenv("JUDGE_STREAM", out)
			t.Setenv("JUDGE_ARGS", args)
			t.Setenv("JUDGE_PROMPT", prompt)
			e := Evidence{Path: "/work/candidate", StateDigest: Digest([]byte("state")), RemoteEvidence: []string{"origin contains HEAD"}}
			v := Verdict{Path: e.Path, StateDigest: e.StateDigest, Decision: "reclaim", RemoteEvidence: e.RemoteEvidence, Reason: "remote evidence"}
			model := "glm-5.3-flash"
			if kind == "wrong_model" {
				model = "substitute"
			}
			if kind == "invented_evidence" {
				v.RemoteEvidence = []string{"fabricated origin ref"}
			}
			if kind == "missing_omp" {
				// Isolate home fallbacks as well as PATH; never launch a real publisher.
				t.Setenv("HOME", t.TempDir())
				t.Setenv("PATH", t.TempDir())
			}
			b := stream(t, "zai", model, []Verdict{v})
			if kind == "echoed_model" {
				b = []byte(`{"type":"tool_result","provider":"zai","model":"glm-5.3-flash"}` + "\n")
			}
			if kind == "truncated" {
				b = []byte(`{"type":"message_start","message":{"role":"assistant"`)
			}
			os.WriteFile(out, b, 0600)
			path := filepath.Join(dir, "verdicts.json")
			d, code, err := Publish(context.Background(), path, "reclaim", []byte("policy"), []Evidence{e}, nil, nil, Publisher{}, e.Path, time.Now(), nil)
			if kind == "reclaim" {
				if err != nil {
					t.Fatalf("%s %v", code, err)
				}
				if len(d.Verdicts) != 1 {
					t.Fatal(d)
				}
				if p := Read(path, "reclaim", Digest([]byte("policy")), time.Now(), 0); !p.Answering {
					t.Fatal(p)
				}
				got, _ := os.ReadFile(args)
				s := string(got)
				if !strings.Contains(s, "--model\nzai/glm-5.3-flash") || !strings.Contains(s, "--thinking=off") || !strings.Contains(s, "@") {
					t.Fatalf("args: %s", got)
				}
				got, _ = os.ReadFile(prompt)
				if !strings.Contains(string(got), Digest([]byte("policy"))) {
					t.Fatal("policy hash absent")
				}
			} else {
				if err == nil {
					t.Fatal("unsafe publisher succeeded")
				}
				if p := Read(path, "reclaim", Digest([]byte("policy")), time.Now(), 0); p.Evaluate(e.Path).Decision == "reclaim" {
					t.Fatal("failed publisher admitted reclaim")
				}
			}
		})
	}
}

// One stale digest row must not fail the batch: the retry covers only the
// offending candidates and the accepted rows are published.
func TestPublishRetriesStaleDigestRow(t *testing.T) {
	dir := t.TempDir()
	stale := Evidence{Path: "/work/stale", StateDigest: Digest([]byte("stale-now"))}
	fresh := Evidence{Path: "/work/fresh", StateDigest: Digest([]byte("fresh"))}
	good := func(e Evidence) Verdict {
		return Verdict{Path: e.Path, StateDigest: e.StateDigest, Decision: "retain", Reason: "keep", RemoteEvidence: []string{}}
	}
	first := append(stream(t, "zai", "glm-5.3-flash", []Verdict{good(fresh), {Path: stale.Path, StateDigest: "digest-from-an-earlier-tick", Decision: "retain", Reason: "stale", RemoteEvidence: []string{}}}), '\n')
	second := append(stream(t, "zai", "glm-5.3-flash", []Verdict{good(stale)}), '\n')
	packs := [][]Evidence{}
	readStream := func(evidence []Evidence) []byte {
		packs = append(packs, evidence)
		b := first
		first = second
		return b
	}
	d, code, err := Publish(context.Background(), filepath.Join(dir, "verdicts.json"), "reclaim", []byte("policy"), []Evidence{stale, fresh}, nil, nil, Publisher{}, "", time.Now(), readStream)
	if err != nil || code != "" {
		t.Fatalf("%s %v", code, err)
	}
	if len(d.Verdicts) != 2 {
		t.Fatalf("verdicts: %+v", d.Verdicts)
	}
	if len(packs) != 2 {
		t.Fatalf("expected one retry, got %d packs", len(packs))
	}
	if len(packs[0]) != 2 || len(packs[1]) != 1 || packs[1][0].Path != stale.Path {
		t.Fatalf("retry must cover only the stale candidate: %+v", packs)
	}
}

// One stale digest row without a retry path must still fail closed.
func TestPublishFailsClosedWhenRetryAlsoStale(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "omp")
	out := filepath.Join(dir, "stream")
	script := "#!/bin/sh\n/bin/cat \"$JUDGE_STREAM\"\n"
	if err := os.WriteFile(stub, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("JUDGE_STREAM", out)
	e := Evidence{Path: "/work/stale", StateDigest: Digest([]byte("current"))}
	bad := Verdict{Path: e.Path, StateDigest: "digest-from-an-earlier-tick", Decision: "retain", Reason: "stale", RemoteEvidence: []string{}}
	b := append(stream(t, "zai", "glm-5.3-flash", []Verdict{bad}), '\n')
	os.WriteFile(out, b, 0600)
	if _, code, err := Publish(context.Background(), filepath.Join(dir, "verdicts.json"), "reclaim", []byte("policy"), []Evidence{e}, nil, nil, Publisher{}, "", time.Now(), nil); err == nil {
		t.Fatal("retry also stale must fail closed")
	} else if code != "judgment_document_invalid" {
		t.Fatal(code)
	}
}

func TestCollectFetchesOnceAndRejectsUniqueLocalCommits(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	origin := filepath.Join(root, "origin.git")
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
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
	run(main, "remote", "add", "origin", origin)
	run(main, "push", "-q", "origin", "HEAD:main")
	run(origin, "symbolic-ref", "HEAD", "refs/heads/main")
	run(main, "worktree", "add", "-qb", "first", first)
	run(main, "worktree", "add", "-qb", "second", second)
	run(second, "commit", "--allow-empty", "-qm", "unique local work")
	ctx := context.Background()
	before, err := Snapshot(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	fetched := map[string]error{}
	e := Collect(ctx, first, fetched)
	if len(e.RemoteEvidence) == 0 || e.Problem != "" || len(fetched) != 1 {
		t.Fatalf("no remote proof: %+v %v", e, fetched)
	}
	after, err := Snapshot(ctx, first)
	if err != nil || after.StateDigest != before.StateDigest {
		t.Fatal("fetch invalidated unchanged local state")
	}
	if err := os.Rename(origin, origin+".offline"); err != nil {
		t.Fatal(err)
	}
	unique := Collect(ctx, second, fetched)
	if len(fetched) != 1 || len(unique.RemoteEvidence) != 0 {
		t.Fatalf("unique work was admitted or a second fetch attempted: %+v %v", unique, fetched)
	}
	if v, decided := HostVerdict(unique); !decided || v.Decision == "reclaim" {
		t.Fatal("unique local work was not protected when live completion evidence became unavailable")
	}
	// A different run must attempt its own fetch and cannot reuse cached refs.
	failed := Collect(ctx, first, map[string]error{})
	if failed.Problem == "" || len(failed.RemoteEvidence) > 0 {
		t.Fatal("stale refs proved remote containment after fetch failure")
	}
}

// A correctly attributed answer followed by trailing text must not fail the
// batch or wipe the previous document; unusable text is retried once and, if
// still unusable, fails closed without invalidating older verdicts.
func TestPublishTakesFirstObjectAndRetriesMalformedOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "verdicts.json")
	e := Evidence{Path: "/work/a", StateDigest: Digest([]byte("a"))}
	v := Verdict{Path: e.Path, StateDigest: e.StateDigest, Decision: "retain", Reason: "keep", RemoteEvidence: []string{}}
	answer, _ := json.Marshal(map[string]any{"verdicts": []Verdict{v}})
	withText := func(text string) []byte {
		msg := map[string]any{"role": "assistant", "provider": "zai", "model": "glm-5.3-flash", "stopReason": "stop", "content": []any{map[string]any{"type": "text", "text": text}}}
		b, _ := json.Marshal(map[string]any{"type": "message_end", "message": msg})
		return append(b, '\n')
	}
	trailing := withText(string(answer) + "\n{\"note\": \"done\"}")
	d, code, err := Publish(context.Background(), path, "reclaim", []byte("policy"), []Evidence{e}, nil, nil, Publisher{}, "", time.Now(), func([]Evidence) []byte { return trailing })
	if err != nil || len(d.Verdicts) != 1 {
		t.Fatalf("trailing object failed the batch: %s %v", code, err)
	}

	calls := 0
	outputs := [][]byte{withText("I cannot comply"), trailing}
	d, code, err = Publish(context.Background(), path, "reclaim", []byte("policy"), []Evidence{e}, nil, nil, Publisher{}, "", time.Now(), func([]Evidence) []byte { calls++; return outputs[calls-1] })
	if err != nil || calls != 2 || len(d.Verdicts) != 1 {
		t.Fatalf("malformed output was not retried once: calls=%d %s %v", calls, code, err)
	}

	// A persistently malformed run publishes no model verdict, keeps carried
	// reclaims under the publisher that attested them, and records the failure.
	earlier := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	carried := Verdict{Path: "/work/b", Decision: "reclaim", RemoteEvidence: []string{"origin contains HEAD"}, Reason: "remote", StateDigest: Digest([]byte("b")), JudgedAt: earlier, Source: SourceModel}
	attested := Publisher{Provider: "zai", Model: "glm-5.3-flash"}
	d, code, err = Publish(context.Background(), path, "reclaim", []byte("policy"), []Evidence{e}, nil, []Verdict{carried}, attested, "", time.Now(), func([]Evidence) []byte { return withText("no json here") })
	if err == nil || code != "judgment_document_invalid" {
		t.Fatalf("persistently malformed output = %s %v", code, err)
	}
	if d.ModelFailure != code || d.Publisher != attested || len(d.Verdicts) != 1 || d.Verdicts[0].Path != carried.Path || d.Verdicts[0].JudgedAt != earlier {
		t.Fatalf("carried reclaim lost or failure hidden: %+v", d)
	}
	if p := Read(path, "reclaim", Digest([]byte("policy")), time.Now(), 0); !p.Answering || p.Evaluate(carried.Path).Decision != "reclaim" {
		t.Fatalf("document after a malformed run = %+v", p)
	}
}

// A model substitution drops every model verdict, carried or new, and keeps
// only host verdicts under the host publisher.
func TestModelSubstitutionKeepsOnlyHostVerdicts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "verdicts.json")
	e := Evidence{Path: "/work/a", StateDigest: Digest([]byte("a"))}
	host := Verdict{Path: "/work/h", Decision: "retain", RemoteEvidence: []string{}, Reason: "no origin", StateDigest: Digest([]byte("h")), Source: SourceHost}
	carried := Verdict{Path: "/work/b", Decision: "reclaim", RemoteEvidence: []string{"origin contains HEAD"}, Reason: "remote", StateDigest: Digest([]byte("b")), JudgedAt: time.Now().UTC().Format(time.RFC3339Nano), Source: SourceModel}
	substituted := stream(t, "zai", "substitute", []Verdict{{Path: e.Path, StateDigest: e.StateDigest, Decision: "retain", Reason: "x", RemoteEvidence: []string{}}})
	d, code, err := Publish(context.Background(), path, "reclaim", []byte("policy"), []Evidence{e}, []Verdict{host}, []Verdict{carried}, Publisher{Provider: "zai", Model: "glm-5.3-flash"}, "", time.Now(), func([]Evidence) []byte { return substituted })
	if err == nil || code != "judgment_publisher_model_mismatch" {
		t.Fatalf("substitution = %s %v", code, err)
	}
	if d.Publisher != HostPublisher || len(d.Verdicts) != 1 || d.Verdicts[0].Path != host.Path {
		t.Fatalf("substitution kept a model verdict: %+v", d)
	}
	if p := Read(path, "reclaim", Digest([]byte("policy")), time.Now(), 0); !p.Answering {
		t.Fatalf("host-only document unreadable: %+v", p)
	}
}

func TestHostVerdictDecidesOnlyWhatNeedsNoJudgment(t *testing.T) {
	digest := Digest([]byte("s"))
	cases := []struct {
		name     string
		e        Evidence
		decided  bool
		decision string
	}{
		{"fetch failed", Evidence{Path: "/w", StateDigest: digest, Problem: "origin fetch failed"}, true, "uncertain"},
		{"no origin citation", Evidence{Path: "/w", StateDigest: digest, Status: "## topic", RemoteEvidence: []string{}}, true, "retain"},
		{"clean and contained", Evidence{Path: "/w", StateDigest: digest, Status: "## topic...origin/topic", RemoteEvidence: []string{"origin contains X via refs/remotes/origin/topic X"}}, true, "reclaim"},
		{"contained but dirty", Evidence{Path: "/w", StateDigest: digest, Status: "## topic\n M tracked.txt", RemoteEvidence: []string{"origin contains X via refs/remotes/origin/topic X"}}, false, ""},
		{"contained but untracked", Evidence{Path: "/w", StateDigest: digest, Status: "## topic\n?? notes.md", RemoteEvidence: []string{"origin contains X via refs/remotes/origin/topic X"}}, false, ""},
	}
	for _, c := range cases {
		v, decided := HostVerdict(c.e)
		if decided != c.decided || v.Decision != c.decision {
			t.Fatalf("%s: decided=%v verdict=%+v", c.name, decided, v)
		}
		if decided && v.Source != SourceHost {
			t.Fatalf("%s: host verdict not marked host: %+v", c.name, v)
		}
	}
}

func TestPublishCarriesHostRetentionAndUncertaintyWithoutRenewal(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-time.Hour).Format(time.RFC3339Nano)
	carry := []Verdict{}
	for _, decision := range []string{"retain", "uncertain"} {
		carry = append(carry, Verdict{Path: "/work/" + decision, Decision: decision, Reason: "outstanding completion evidence", StateDigest: Digest([]byte(decision)), RemoteEvidence: []string{}, Source: SourceHost, JudgedAt: old})
	}
	path := filepath.Join(t.TempDir(), "judgment.json")
	d, code, err := Publish(context.Background(), path, "test", []byte("policy"), nil, nil, carry, HostPublisher, "", now, nil)
	if err != nil || code != "" || len(d.Verdicts) != 2 {
		t.Fatalf("%+v %s %v", d, code, err)
	}
	for _, v := range d.Verdicts {
		if v.JudgedAt != old {
			t.Fatal("retention TTL renewed")
		}
	}
}

func TestPublishCheckpointsHostBeforeSlowModel(t *testing.T) {
	for _, outcome := range []string{"success", "malformed", "substituted", "interrupted"} {
		t.Run(outcome, func(t *testing.T) {
			now := time.Now().UTC()
			path := filepath.Join(t.TempDir(), "judgment.json")
			policy := []byte("policy")
			host := Verdict{Path: "/work/host", Source: SourceHost, Decision: "reclaim", Reason: "host verified", StateDigest: Digest([]byte("host")), RemoteEvidence: []string{"verified host citation"}}
			e := Evidence{Path: "/work/model", StateDigest: Digest([]byte("model")), RemoteEvidence: []string{"verified model citation"}}
			model := Verdict{Path: e.Path, Decision: "reclaim", Reason: "verified", StateDigest: e.StateDigest, RemoteEvidence: e.RemoteEvidence}
			old := now.Add(-time.Duration(DefaultTTL)*time.Second + 30*time.Second).Format(time.RFC3339Nano)
			carry := []Verdict{}
			for _, decision := range []string{"reclaim", "retain", "uncertain"} {
				carry = append(carry, Verdict{Path: "/work/carried-host-" + decision, Source: SourceHost, Decision: decision, Reason: "earlier host", StateDigest: Digest([]byte(decision)), RemoteEvidence: []string{"earlier citation"}, JudgedAt: old})
			}
			for _, source := range []string{SourceModel, ""} {
				carry = append(carry, Verdict{Path: "/work/carried-model-" + source, Source: source, Decision: "reclaim", Reason: "earlier model", StateDigest: Digest([]byte("carried")), RemoteEvidence: []string{"earlier model citation"}, JudgedAt: old})
			}
			attested := Publisher{Provider: "zai", Model: "glm-5.3-flash"}
			providerModel := attested.Model
			if outcome == "substituted" {
				providerModel = "substitute"
			}
			answer := stream(t, attested.Provider, providerModel, []Verdict{model})
			if outcome == "malformed" {
				answer = stream(t, attested.Provider, providerModel, nil)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			started := make(chan struct{}, 1)
			release := make(chan struct{})
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			type result struct {
				d    Document
				code string
				err  error
			}
			done := make(chan result, 1)
			go func() {
				d, code, err := Publish(ctx, path, "test", policy, []Evidence{e}, []Verdict{host}, carry, attested, e.Path, now, func([]Evidence) []byte {
					select {
					case started <- struct{}{}:
					default:
					}
					select {
					case <-ctx.Done():
						return nil
					case <-release:
						return answer
					}
				})
				done <- result{d, code, err}
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("model callback never started")
			}
			p := Read(path, "test", Digest(policy), now, 0)
			if !p.Answering || p.Document.Publisher != attested || len(p.Document.Verdicts) != 6 || p.Document.GeneratedAt != now.Format(time.RFC3339Nano) || p.Document.TTLSeconds != DefaultTTL || p.Document.LastPath != e.Path || p.Document.ModelFailure != "" {
				t.Fatalf("checkpoint while model is blocked: %+v", p)
			}
			if p.Evaluate(host.Path).Decision != "reclaim" || p.Evaluate(e.Path).Decision == "reclaim" {
				t.Fatalf("checkpoint admitted pending model work or withheld verified host work: %+v", p.Document)
			}
			later := Read(path, "test", Digest(policy), now.Add(31*time.Second), 0)
			for _, v := range p.Document.Verdicts {
				if strings.HasPrefix(v.Path, "/work/carried-model-") && v.Source == SourceHost {
					t.Fatalf("model verdict re-attested by checkpoint: %+v", v)
				}
				if v.Path == host.Path {
					if v.JudgedAt != now.Format(time.RFC3339Nano) {
						t.Fatal("fresh host judgment did not use captured timestamp")
					}
				} else if v.JudgedAt != old || !later.Expired(v) {
					t.Fatalf("carried host TTL renewed by checkpoint: %+v", v)
				}
			}
			if outcome == "interrupted" {
				cancel()
			} else {
				close(release)
			}
			var got result
			select {
			case got = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("publisher did not finish")
			}
			p = Read(path, "test", Digest(policy), now, 0)
			if !p.Answering || p.Evaluate(host.Path).Decision != "reclaim" {
				t.Fatalf("final document lost host checkpoint: %s %v %+v", got.code, got.err, p)
			}
			if outcome == "success" {
				if got.err != nil || got.code != "" || p.Document.Publisher != attested || p.Evaluate(e.Path).Decision != "reclaim" {
					t.Fatalf("verified final reconciliation changed: %+v %s %v", p, got.code, got.err)
				}
			} else if got.err == nil || p.Evaluate(e.Path).Decision == "reclaim" || p.Document.ModelFailure != got.code {
				t.Fatalf("failed model admitted new work or hid failure: %+v %s %v", p, got.code, got.err)
			}
			for _, v := range carry {
				if got.code == "judgment_publisher_model_mismatch" && v.Source != SourceHost {
					if p.Evaluate(v.Path).Decision == "reclaim" {
						t.Fatal("model substitution restored a model carry")
					}
					continue
				}
				found := false
				for _, final := range p.Document.Verdicts {
					if final.Path == v.Path {
						found = true
						if final.JudgedAt != old || final.Source != v.Source {
							t.Fatalf("final carry timestamp/source changed: %+v", final)
						}
					}
				}
				if !found {
					t.Fatalf("final reconciliation lost original carry: %+v", v)
				}
			}
		})
	}
}

func TestPublicationFailureReportsActualAtomicWriteState(t *testing.T) {
	for _, kind := range []string{"checkpoint_before_rename", "checkpoint_after_rename", "final_before_rename", "final_after_rename", "final_without_checkpoint"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Now().UTC()
			path := filepath.Join(t.TempDir(), "judgment.json")
			policy := []byte("policy")
			old := Document{Protocol: Protocol, AuthorityID: "test", GeneratedAt: now.Add(-time.Hour).Format(time.RFC3339Nano), TTLSeconds: DefaultTTL, PolicyDigest: Digest(policy), Publisher: HostPublisher, Verdicts: []Verdict{}}
			if err := Write(path, old); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			host := []Verdict{{Path: "/work/host", Source: SourceHost, Decision: "retain", Reason: "host retains", RemoteEvidence: []string{}}}
			if kind == "final_without_checkpoint" {
				host = nil
			}
			e := Evidence{Path: "/work/model", StateDigest: Digest([]byte("model"))}
			answer := stream(t, "zai", "glm-5.3-flash", []Verdict{{Path: e.Path, Decision: "retain", Reason: "model retains", StateDigest: e.StateDigest, RemoteEvidence: []string{}}})
			injected := errors.New("injected atomic write failure")
			writes, modelCalls := 0, 0
			writer := func(path string, d Document) error {
				writes++
				failAt := 2
				if strings.HasPrefix(kind, "checkpoint") || kind == "final_without_checkpoint" {
					failAt = 1
				}
				if writes != failAt {
					return Write(path, d)
				}
				if strings.HasSuffix(kind, "after_rename") {
					return writeDocument(path, d, os.Rename, func(string) error { return injected })
				}
				return writeDocument(path, d, func(string, string) error { return injected }, syncDocumentDirectory)
			}
			published, code, err := publish(context.Background(), path, "test", policy, []Evidence{e}, host, nil, Publisher{}, "", now, func([]Evidence) []byte { modelCalls++; return answer }, writer)
			var failure *PublicationFailure
			if code != "judgment_document_invalid" || !errors.Is(err, injected) || !errors.As(err, &failure) {
				t.Fatalf("write failure shape: %s %v", code, err)
			}
			wantWritten := kind != "checkpoint_before_rename" && kind != "final_without_checkpoint"
			wantDurable := kind == "final_before_rename"
			wantStage := "final"
			if strings.HasPrefix(kind, "checkpoint") {
				wantStage = "checkpoint"
				if modelCalls != 0 {
					t.Fatal("model ran after failed checkpoint write")
				}
			} else if modelCalls != 1 {
				t.Fatalf("model calls=%d", modelCalls)
			}
			if failure.DocumentWritten != wantWritten || failure.DurabilityConfirmed != wantDurable || failure.Stage != wantStage {
				t.Fatalf("failure status=%+v want written=%v durable=%v stage=%s", failure, wantWritten, wantDurable, wantStage)
			}
			p := Read(path, "test", Digest(policy), now, 0)
			if !p.Answering {
				t.Fatalf("atomic write left unusable document: %+v", p)
			}
			if !wantWritten {
				if len(published.Verdicts) != 0 || published.Protocol != "" {
					t.Fatalf("failed publication returned an unwritten document: %+v", published)
				}
				after, _ := os.ReadFile(path)
				if string(before) != string(after) {
					t.Fatal("failed first rename changed previous document")
				}
			} else if kind != "final_after_rename" && (len(p.Document.Verdicts) != 1 || p.Document.Publisher != HostPublisher || p.Document.Verdicts[0].Source != SourceHost) {
				t.Fatalf("successful checkpoint was not retained: %+v", p.Document)
			} else if kind == "final_after_rename" && (len(p.Document.Verdicts) != 2 || p.Document.Publisher == HostPublisher) {
				t.Fatalf("post-rename failure did not report visible verified final document: %+v", p.Document)
			}
			if wantWritten {
				got, _ := json.Marshal(published)
				actual, _ := json.Marshal(p.Document)
				if string(got) != string(actual) {
					t.Fatalf("returned document differs from visible document: returned=%s actual=%s", got, actual)
				}
			}
			matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".judgment-*"))
			if err != nil || len(matches) != 0 {
				t.Fatalf("temporary judgment files leaked: %v %v", matches, err)
			}
		})
	}
}

func TestPublishLargeCandidateSetUsesBoundedDurableBatches(t *testing.T) {
	evidence := make([]Evidence, 80)
	for i := range evidence {
		evidence[i] = Evidence{Path: fmt.Sprintf("/work/%03d", i), StateDigest: Digest([]byte(fmt.Sprint(i)))}
	}
	calls := 0
	hook := func(batch []Evidence) []byte {
		calls++
		if len(batch) > 4 {
			t.Fatal("unbounded model batch", len(batch))
		}
		rows := make([]Verdict, len(batch))
		for i, e := range batch {
			rows[i] = Verdict{Path: e.Path, StateDigest: e.StateDigest, Decision: "retain", Reason: strings.Repeat("r", 32<<10), RemoteEvidence: []string{}}
		}
		return stream(t, "zai", "glm-5.3-flash", rows)
	}
	path := filepath.Join(t.TempDir(), "verdicts.json")
	writes := 0
	writer := func(path string, d Document) error {
		writes++
		if len(d.Verdicts) < 80 && d.LastPath != d.Verdicts[len(d.Verdicts)-1].Path {
			t.Fatal("checkpoint cursor skipped unpublished models", d.LastPath)
		}
		return Write(path, d)
	}
	d, code, err := publish(context.Background(), path, "test", []byte("policy"), evidence, nil, nil, Publisher{}, evidence[79].Path, time.Now(), hook, writer)
	if err != nil || code != "" || len(d.Verdicts) != 80 || calls != 20 || writes != 20 || d.LastPath != evidence[79].Path {
		t.Fatal(code, err, len(d.Verdicts), calls, writes)
	}
	if p := Read(path, "test", Digest([]byte("policy")), time.Now(), 0); !p.Answering {
		t.Fatal(p)
	}
}

func TestPublishOutputLimitSplitsOnlyFailedBatch(t *testing.T) {
	evidence := make([]Evidence, 8)
	for i := range evidence {
		evidence[i] = Evidence{Path: fmt.Sprintf("/work/%03d", i), StateDigest: Digest([]byte(fmt.Sprint(i)))}
	}
	accepted := map[string]int{}
	hook := func(batch []Evidence) []byte {
		if len(batch) > 1 {
			return make([]byte, MaxDocument+1)
		}
		e := batch[0]
		accepted[e.Path]++
		return stream(t, "zai", "glm-5.3-flash", []Verdict{{Path: e.Path, StateDigest: e.StateDigest, Decision: "retain", Reason: "keep", RemoteEvidence: []string{}}})
	}
	d, code, err := Publish(context.Background(), filepath.Join(t.TempDir(), "verdicts.json"), "test", []byte("policy"), evidence, nil, nil, Publisher{}, "", time.Now(), hook)
	if err != nil || code != "" || len(d.Verdicts) != 8 {
		t.Fatal(code, err, len(d.Verdicts))
	}
	for _, n := range accepted {
		if n != 1 {
			t.Fatal("repeated a completed sub-batch")
		}
	}
}

func TestPublishLaterBatchFailurePreservesEarlierModelProgress(t *testing.T) {
	evidence := make([]Evidence, 8)
	for i := range evidence {
		evidence[i] = Evidence{Path: fmt.Sprintf("/work/%03d", i), StateDigest: Digest([]byte(fmt.Sprint(i)))}
	}
	calls := 0
	hook := func(batch []Evidence) []byte {
		calls++
		if calls > 1 {
			return make([]byte, MaxDocument+1)
		}
		rows := []Verdict{}
		for _, e := range batch {
			rows = append(rows, Verdict{Path: e.Path, StateDigest: e.StateDigest, Decision: "retain", Reason: "keep", RemoteEvidence: []string{}})
		}
		return stream(t, "zai", "glm-5.3-flash", rows)
	}
	path := filepath.Join(t.TempDir(), "verdicts.json")
	d, code, err := Publish(context.Background(), path, "test", []byte("policy"), evidence, nil, nil, Publisher{}, evidence[7].Path, time.Now(), hook)
	if err == nil || code != "judgment_publisher_unavailable" || len(d.Verdicts) != 4 || d.ModelFailure != code || d.LastPath != evidence[3].Path {
		t.Fatal(code, err, d)
	}
	p := Read(path, "test", Digest([]byte("policy")), time.Now(), 0)
	if !p.Answering || len(p.Document.Verdicts) != 4 || p.Document.Publisher != (Publisher{"zai", "glm-5.3-flash"}) {
		t.Fatal("partial progress lost attestation", p)
	}
	calls = 0
	resumed, code, err := Publish(context.Background(), path, "test", []byte("policy"), evidence[4:], nil, d.Verdicts, d.Publisher, evidence[7].Path, time.Now(), hook)
	if err != nil || code != "" || len(resumed.Verdicts) != 8 || resumed.LastPath != evidence[7].Path {
		t.Fatal("partial cursor did not converge", code, err, resumed)
	}

}
