package recovery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeANX writes a stand-in anx that answers from a fixed script, recording
// its argv so the test can assert exactly what crosses the boundary.
func fakeANX(t *testing.T, script string) (ANX, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	bin := filepath.Join(dir, "anx")
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + log + "\n" + script
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return ANX{Workspace: "omi", Binary: bin}, log
}

func TestANXFileSendsOfferedAnswersAndReturnsAskID(t *testing.T) {
	a, log := fakeANX(t, `echo '{"ok":true,"result":{"body":{"actor_id":"agent_h","event":{"id":"ev_1"}}}}'`)
	id, by, err := a.File(context.Background(), Ask{Title: "t", Body: "b", SubjectRef: "card:c", Recommend: AnswerKeep})
	if err != nil || id != "event:ev_1" || by != "agent_h" {
		t.Fatalf("id=%q by=%q err=%v", id, by, err)
	}
	argv, _ := os.ReadFile(log)
	if strings.Contains(string(argv), "--alt Keep") {
		t.Fatalf("recommended answer repeated as an alternative: %q", argv)
	}
	for _, want := range []string{"--json --workspace omi ask t", "--recommend " + AnswerKeep, "--alt Reclaim", "--subject-ref card:c", "--delivery none"} {
		if !strings.Contains(string(argv), want) {
			t.Fatalf("argv %q lacks %q", argv, want)
		}
	}
}

func TestANXReadOutcomes(t *testing.T) {
	cases := map[string]struct {
		script  string
		outcome string
		err     bool
	}{
		"answered":     {`echo '{"ok":true,"result":{"ask_id":"event:ev_1","outcome":"answered","answer":"Keep","responder":"actor_ext_d","response":{"at":"2026-10-20T03:00:00.5Z"}}}'`, OutcomeAnswered, false},
		"pending":      {`exit 8`, OutcomePending, false},
		"withdrawn":    {`exit 11`, OutcomeClosed, false},
		"other ask":    {`echo '{"ok":true,"result":{"ask_id":"event:ev_2","outcome":"answered","answer":"Keep","responder":"r","response":{"at":"2026-10-20T03:00:00Z"}}}'`, "", true},
		"unknown exit": {`exit 3`, "", true},
		"garbage":      {`echo not-json`, "", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			a, _ := fakeANX(t, tc.script)
			got, err := a.Read(context.Background(), "event:ev_1")
			if (err != nil) != tc.err || got.Outcome != tc.outcome {
				t.Fatalf("answer=%+v err=%v", got, err)
			}
			if tc.outcome == OutcomeAnswered && (got.Responder != "actor_ext_d" || got.At != "2026-10-20T03:00:00.5Z" || DecisionFor(got.Text) != DecisionKeep) {
				t.Fatalf("answer fields = %+v", got)
			}
		})
	}
}

func TestDecisionForAcceptsOnlyOfferedAnswers(t *testing.T) {
	for text, want := range map[string]string{
		"Reclaim": DecisionReclaim, "  strip artifacts, keep code ": "", "KEEP": DecisionKeep,
		"reclaim please": "", "": "", "yes": "",
	} {
		if got := DecisionFor(text); got != want {
			t.Errorf("DecisionFor(%q) = %q, want %q", text, got, want)
		}
	}
}
