package eval

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
)

func TestIgnoredAdmissionRunsOnlyAfterMechanicalAdmission(t *testing.T) {
	for _, kind := range []string{"admit", "primary_copy", "retention_below_floor", "missing_judgment", "retain", "expired", "claimed", "pinned", "young"} {
		t.Run(kind, func(t *testing.T) {
			path, cl, now := judgmentFixture(t)
			switch kind {
			case "primary_copy":
				cl.Destroy.IgnoredCopiesOf = "primary_worktree"
			case "retention_below_floor":
				cl.Age.MinAgeHours = 72
				cl.Retention = &config.RetentionPolicy{SizeFloorMiB: 1, BelowFloorMinAgeHours: 24}
			case "missing_judgment":
				if err := os.Remove(cl.Judgment.Document); err != nil {
					t.Fatal(err)
				}
			case "retain":
				d := JudgmentProbe(cl, now).Document
				d.Verdicts[0].Decision = "retain"
				if err := judgment.Write(cl.Judgment.Document, d); err != nil {
					t.Fatal(err)
				}
			case "expired":
				now = now.Add(2 * time.Hour)
				writeJudgmentClaims(t, cl.ActiveClaim.Document, filepath.Dir(path), now, "")
			case "claimed":
				writeJudgmentClaims(t, cl.ActiveClaim.Document, filepath.Dir(path), now, path)
			case "pinned":
				cl.ExactPins = []string{filepath.Base(path)}
			case "young":
				cl.Age.MinAgeHours = 72
			}
			calls := 0
			gate := func(ctx context.Context, actual string, copies bool) (bool, string) {
				calls++
				if ctx.Err() != nil || actual != path || copies != (kind == "primary_copy") {
					t.Fatalf("wrong gate context/path/prescription: %v %q %v", ctx.Err(), actual, copies)
				}
				return true, "ignored-content admission completed"
			}
			r := EvaluateContextWithAdmissionGates(context.Background(), "worktrees", cl, now, nil, nil, nil, gate)
			want := kind == "admit" || kind == "primary_copy" || kind == "retention_below_floor"
			if (calls == 1) != want || (len(r.Candidates) == 1) != want {
				t.Fatalf("kind=%s calls=%d candidates=%+v withheld=%+v", kind, calls, r.Candidates, r.Withheld)
			}
			if want {
				baseline := Evaluate("worktrees", cl, now)
				if !reflect.DeepEqual(r.Candidates, baseline.Candidates) || !reflect.DeepEqual(r.EvidenceSample, baseline.EvidenceSample) {
					t.Fatalf("successful read changed candidate conclusion/evidence: after=%+v before=%+v", r.Candidates, baseline.Candidates)
				}
			}
		})
	}
}

func TestIgnoredAdmissionCancellationIsVisibleAndFailClosed(t *testing.T) {
	_, cl, now := judgmentFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gate := func(child context.Context, _ string, _ bool) (bool, string) {
		cancel()
		<-child.Done()
		return false, "indeterminate:worktree_probe_timeout: ignored admission interrupted"
	}
	r := EvaluateContextWithAdmissionGates(ctx, "worktrees", cl, now, nil, nil, nil, gate)
	if r.State != "indeterminate" || len(r.Candidates) != 0 || len(r.Withheld) != 1 || !strings.Contains(r.Withheld[0].Reason, "worktree_probe_timeout") {
		t.Fatalf("interruption admitted or hid candidate: %+v", r)
	}
}
