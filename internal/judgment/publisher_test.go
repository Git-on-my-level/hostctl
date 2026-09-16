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
	for _, kind := range []string{"reclaim", "wrong_model", "invented_evidence", "missing_key", "echoed_model", "truncated"} {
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
			t.Setenv("ZAI_API_KEY", "test-placeholder")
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
			if kind == "missing_key" {
				t.Setenv("ZAI_API_KEY", "")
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
			d, code, err := Publish(context.Background(), path, "reclaim", []byte("policy"), []Evidence{e}, e.Path, time.Now())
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
	if len(fetched) != 1 || len(unique.RemoteEvidence) != 0 || unique.Problem != "" {
		t.Fatalf("unique work was admitted or a second fetch attempted: %+v %v", unique, fetched)
	}
	// A different run must attempt its own fetch and cannot reuse cached refs.
	failed := Collect(ctx, first, map[string]error{})
	if failed.Problem == "" || len(failed.RemoteEvidence) > 0 {
		t.Fatal("stale refs proved remote containment after fetch failure")
	}
}
