package judgment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const agentctlVerdicts = `{"verdicts":[{"path":"/work/candidate","decision":"retain","remote_evidence":[],"reason":"unique local work","state_digest":"abc"}]}`

func agentctlFixture(t *testing.T, mutate func(map[string]any)) []byte {
	t.Helper()
	env := map[string]any{
		"ok": true,
		"result": map[string]any{
			"state":    "completed",
			"resolved": map[string]any{"harness": "cursor-agent", "model": "composer-2.5", "settings": map[string]any{"access": "read_only"}},
			"outcome": map[string]any{"state": "completed", "content": map[string]any{
				"source": "assistant_terminal_result", "text": agentctlVerdicts, "truncated": false,
			}},
		},
	}
	if mutate != nil {
		mutate(env)
	}
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func result(env map[string]any) map[string]any { return env["result"].(map[string]any) }

func TestParseAgentctlAcceptsCompletedReadOnlyResult(t *testing.T) {
	verdicts, observed, code, err := parseAgentctl(agentctlFixture(t, nil), nil)
	if err != nil || code != "" {
		t.Fatalf("code=%q err=%v", code, err)
	}
	if observed != (Publisher{Provider: "agentctl:cursor-agent", Model: "composer-2.5"}) {
		t.Fatalf("observed=%+v", observed)
	}
	if len(verdicts) != 1 || verdicts[0].Decision != "retain" {
		t.Fatalf("verdicts=%+v", verdicts)
	}
}

func TestParseAgentctlFailsClosed(t *testing.T) {
	cases := map[string]struct {
		mutate func(map[string]any)
		code   string
	}{
		"coding access": {func(e map[string]any) {
			result(e)["resolved"].(map[string]any)["settings"] = map[string]any{"access": "coding"}
		}, "judgment_publisher_model_mismatch"},
		"access absent": {func(e map[string]any) {
			delete(result(e)["resolved"].(map[string]any), "settings")
		}, "judgment_publisher_model_mismatch"},
		"no model attested": {func(e map[string]any) {
			result(e)["resolved"].(map[string]any)["model"] = ""
		}, "judgment_publisher_unavailable"},
		"truncated": {func(e map[string]any) {
			result(e)["outcome"].(map[string]any)["content"].(map[string]any)["truncated"] = true
		}, "judgment_publisher_unavailable"},
		"not assistant result": {func(e map[string]any) {
			result(e)["outcome"].(map[string]any)["content"].(map[string]any)["source"] = "native_log_tail"
		}, "judgment_publisher_unavailable"},
		"outcome failed": {func(e map[string]any) {
			result(e)["outcome"].(map[string]any)["state"] = "failed"
		}, "judgment_publisher_unavailable"},
		"malformed text": {func(e map[string]any) {
			result(e)["outcome"].(map[string]any)["content"].(map[string]any)["text"] = "I looked and it seems fine"
		}, "judgment_document_invalid"},
		"not ok": {func(e map[string]any) {
			e["ok"] = false
			e["error"] = map[string]any{"code": "selection_ambiguous", "message": "selector matched two routes", "retryable": false}
		}, "judgment_publisher_unavailable"},
		"capacity": {func(e map[string]any) {
			e["ok"] = false
			e["error"] = map[string]any{"code": "provider_capacity", "message": "Selected model is at capacity", "retryable": true}
		}, "judgment_publisher_rate_limited"},
		"non-retryable quota": {func(e map[string]any) {
			e["ok"] = false
			e["error"] = map[string]any{"code": "quota", "message": "plan exhausted", "retryable": false}
		}, "judgment_publisher_unavailable"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			verdicts, _, code, err := parseAgentctl(agentctlFixture(t, c.mutate), nil)
			if err == nil || code != c.code || verdicts != nil {
				t.Fatalf("code=%q want %q err=%v verdicts=%d", code, c.code, err, len(verdicts))
			}
		})
	}
	if _, _, code, err := parseAgentctl([]byte("not json"), errors.New("exit status 2")); err == nil || code != "judgment_publisher_unavailable" {
		t.Fatalf("unreadable envelope: code=%q err=%v", code, err)
	}
}

func TestContractAccepts(t *testing.T) {
	cursor := Publisher{Provider: "agentctl:cursor-agent", Model: "composer-2.5"}
	cases := []struct {
		name     string
		contract Contract
		p        Publisher
		want     bool
	}{
		{"legacy accepts legacy", Contract{}, legacyPublisher, true},
		{"legacy refuses agentctl", Contract{}, cursor, false},
		{"agentctl refuses legacy", Contract{Adapter: AdapterAgentctl, Selector: Selector{Family: "composer"}}, legacyPublisher, false},
		{"family leaves model to agentctl", Contract{Adapter: AdapterAgentctl, Selector: Selector{Family: "composer"}}, cursor, true},
		{"pinned model must match", Contract{Adapter: AdapterAgentctl, Selector: Selector{Model: "composer-2"}}, cursor, false},
		{"pinned harness must match", Contract{Adapter: AdapterAgentctl, Selector: Selector{Family: "grok", Harness: "codex"}}, cursor, false},
		{"harness required", Contract{Adapter: AdapterAgentctl, Selector: Selector{Family: "composer"}}, Publisher{Provider: "agentctl:", Model: "m"}, false},
		{"host publisher is not a model", Contract{Adapter: AdapterAgentctl, Selector: Selector{Family: "composer"}}, HostPublisher, false},
		{"unknown adapter", Contract{Adapter: "other"}, cursor, false},
	}
	for _, c := range cases {
		if got := c.contract.Accepts(c.p); got != c.want {
			t.Errorf("%s: Accepts=%v want %v", c.name, got, c.want)
		}
	}
}

func TestReadContractBindsDocumentToPrescribedAdapter(t *testing.T) {
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "judgment.json")
	d := fixtureDocument(now)
	d.Publisher = Publisher{Provider: "agentctl:cursor-agent", Model: "composer-2.5"}
	if err := Write(path, d); err != nil {
		t.Fatal(err)
	}
	agentctl := Contract{Adapter: AdapterAgentctl, Selector: Selector{Family: "composer"}}
	if p := ReadContract(path, "reclaim", Digest([]byte("policy")), now, 0, agentctl); !p.Answering {
		t.Fatalf("agentctl contract refused its own document: %s %s", p.Code, p.Reason)
	}
	if p := Read(path, "reclaim", Digest([]byte("policy")), now, 0); p.Answering {
		t.Fatal("legacy contract accepted an agentctl-attested document")
	}
}

func TestAgentctlBoundsStayInsideCallerDeadline(t *testing.T) {
	now := time.Now()
	ctx, cancel := context.WithDeadline(context.Background(), now.Add(2*time.Minute))
	defer cancel()
	bound, agent := agentctlBounds(ctx, now)
	if bound != 2*time.Minute || agent != 105*time.Second {
		t.Fatalf("bound=%v agent=%v", bound, agent)
	}
	bound, agent = agentctlBounds(context.Background(), now)
	if bound != 12*time.Minute || agent >= bound {
		t.Fatalf("unbounded: bound=%v agent=%v", bound, agent)
	}
}

func TestRunAgentctlRequestsReadOnlyAndPassesSelector(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "request.json")
	script := filepath.Join(dir, "agentctl")
	envelope := agentctlFixture(t, nil)
	if err := os.WriteFile(filepath.Join(dir, "envelope.json"), envelope, 0o600); err != nil {
		t.Fatal(err)
	}
	// Like agentctl, refuse a working root that is not symlink-free.
	body := "#!/bin/sh\nwhile [ $# -gt 0 ]; do if [ \"$1\" = --request-file ]; then cp \"$2\" '" + capture + "'; fi; if [ \"$1\" = --cwd ] && [ \"$(cd \"$2\" && pwd -P)\" != \"$2\" ]; then echo '{\"ok\":false,\"error\":{\"message\":\"prompt file must be within the delegate working root\"}}'; exit 2; fi; shift; done\ncat '" + filepath.Join(dir, "envelope.json") + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	// A symlinked temp root reproduces the platform default on macOS.
	realTmp := t.TempDir()
	linkTmp := filepath.Join(t.TempDir(), "tmp-link")
	if err := os.Symlink(realTmp, linkTmp); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", linkTmp)
	saved := agentctlBinary
	agentctlBinary = func() string { return script }
	defer func() { agentctlBinary = saved }()

	verdicts, observed, code, err := runAgentctl(context.Background(), Selector{Family: "composer"}, "prompt")
	if err != nil || code != "" || len(verdicts) != 1 || observed.Model != "composer-2.5" {
		t.Fatalf("code=%q err=%v verdicts=%d observed=%+v", code, err, len(verdicts), observed)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var request struct {
		SchemaVersion int `json:"schema_version"`
		Selector      struct {
			Family   string `json:"family"`
			Model    string `json:"model"`
			Settings struct {
				Access string `json:"access"`
			} `json:"settings"`
		} `json:"selector"`
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	if request.SchemaVersion != 1 || request.Selector.Family != "composer" || request.Selector.Model != "" || request.Selector.Settings.Access != "read_only" {
		t.Fatalf("request=%s", raw)
	}
}

// A worktree with tens of thousands of untracked files produced a 974 KB
// status. Shown whole, that one candidate's prompt overran the model context
// and the argv limit, and every judge run on the host failed. The model now
// sees a bounded head and an explicit omission count; the full status stays on
// the evidence for host decisions and the state digest.
func TestRunPublisherBoundsLargeStatusInPrompt(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "prompt.md")
	script := filepath.Join(dir, "agentctl")
	if err := os.WriteFile(filepath.Join(dir, "envelope.json"), agentctlFixture(t, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\nwhile [ $# -gt 0 ]; do if [ \"$1\" = --prompt-file ]; then cp \"$2\" '" + capture + "'; fi; shift; done\ncat '" + filepath.Join(dir, "envelope.json") + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	saved := agentctlBinary
	agentctlBinary = func() string { return script }
	defer func() { agentctlBinary = saved }()

	var status strings.Builder
	status.WriteString("## feature...origin/feature\n")
	for i := 0; i < 40000; i++ {
		fmt.Fprintf(&status, "?? build/generated/file-%05d.txt\n", i)
	}
	status.WriteString(" M src/main.go")
	e := Evidence{Path: "/scratch/wt", Status: status.String(), StateDigest: "sha256:x", RemoteEvidence: []string{}}
	_, _, _, _ = runPublisher(context.Background(), Contract{Adapter: AdapterAgentctl, Selector: Selector{Family: "composer"}}, []byte("policy"), []Evidence{e}, nil)
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 2*maxModelStatusBytes {
		t.Fatalf("prompt is %d bytes for one candidate", len(raw))
	}
	for _, want := range []string{"## feature...origin/feature", "file-00000.txt", "lines omitted", `\"??\" `, `\" M\" 1`, "evidence is incomplete"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("prompt lacks %q", want)
		}
	}
	if e.Status != status.String() {
		t.Fatal("bounding the prompt changed the evidence itself")
	}
	for _, batch := range modelBatches([]Evidence{e, e, e, e}) {
		size := 0
		for _, candidate := range batch {
			encoded, _ := json.Marshal(modelEvidence(candidate))
			size += len(encoded)
		}
		if size > 64<<10 {
			t.Fatalf("batch of %d candidates encodes to %d bytes", len(batch), size)
		}
	}
}

func TestBoundStatusKeepsSmallStatusExact(t *testing.T) {
	small := "## main...origin/main\n M a.go\n?? b.txt"
	if got := boundStatus(small, 1024); got != small {
		t.Fatalf("got %q", got)
	}
	got := boundStatus("## x\n?? a\n?? b\n?? c", 12)
	if !strings.HasPrefix(got, "## x\n?? a\n") || !strings.Contains(got, "2 of 4 lines omitted") {
		t.Fatalf("got %q", got)
	}
}
