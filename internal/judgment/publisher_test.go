package judgment

import (
	"context"
	"encoding/json"
	"hostctl/internal/vcs/gittool"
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
