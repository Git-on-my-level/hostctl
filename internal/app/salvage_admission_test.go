package app

import (
	"bytes"
	"context"
	"encoding/json"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestPatchAdmissionCombinedBoundDiffersFromRawSnapshot(t *testing.T) {
	f, _, path, cl, d := appJudgmentFixture(t)
	data := make([]byte, 1<<20)
	_, _ = rand.New(rand.NewSource(1)).Read(data)
	if err := os.WriteFile(filepath.Join(path, "tracked.txt"), data, 0600); err != nil {
		t.Fatal(err)
	}
	untracked := filepath.Join(path, "private-notes")
	if err := os.WriteFile(untracked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(untracked, (62<<20)+(3<<18)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	e, err := judgment.Snapshot(context.Background(), path)
	if err != nil {
		t.Fatal("fixture must fit raw source/index snapshot bound", err)
	}
	d.Verdicts[0].StateDigest = e.StateDigest
	if err := judgment.Write(cl.Judgment.Document, d); err != nil {
		t.Fatal(err)
	}
	cl.Destroy.Salvage, cl.Destroy.SalvageRoot = "patch", filepath.Join(f.root, "salvage")
	report := storageeval.Evaluate("targets", cl, f.now)
	if report.EligibleCandidates != 0 || len(report.Withheld) != 1 || !strings.Contains(report.Withheld[0].Reason, "local content exceeds the 64 MiB salvage bound") {
		t.Fatalf("raw snapshot was mistaken for rendered capture capacity: %+v", report)
	}
	if _, err := os.Stat(cl.Destroy.SalvageRoot); !os.IsNotExist(err) {
		t.Fatalf("read-only admission wrote salvage: %v", err)
	}
}

func TestPatchCaptureAdmissionDoesNotStarveSafeSmallerCandidate(t *testing.T) {
	f, a, big, cl, d := appJudgmentFixture(t)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", big, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	small := filepath.Join(filepath.Dir(big), "small")
	run("worktree", "add", "-qb", "small", small, "HEAD")
	if err := os.WriteFile(filepath.Join(big, "large-source"), bytes.Repeat([]byte("source line\n"), 500000), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(big, "remaining-source"), bytes.Repeat([]byte("x"), 512<<10), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-qm", "synthetic source")
	// Use modified content: pure deletions are recorded as paths and no longer
	// consume the patch budget. Oversized added/modified work still must not
	// starve a smaller eligible candidate.
	if err := os.WriteFile(filepath.Join(big, "large-source"), bytes.Repeat([]byte("changed source line\n"), 500000), 0600); err != nil {
		t.Fatal(err)
	}
	cl.Destroy.Salvage, cl.Destroy.SalvageRoot = "patch", filepath.Join(f.root, "salvage")
	d.Publisher, d.Verdicts = judgment.HostPublisher, nil
	for _, path := range []string{big, small} {
		if err := os.Chtimes(path, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour)); err != nil {
			t.Fatal(err)
		}
		e, err := judgment.Snapshot(context.Background(), path)
		if err != nil {
			t.Fatal("raw state snapshot refused fixture before patch capture", err)
		}
		d.Verdicts = append(d.Verdicts, judgment.Verdict{Path: path, Decision: "reclaim", Reason: "fixture existing conclusion", Source: judgment.SourceHost, StateDigest: e.StateDigest, RemoteEvidence: []string{"fixture existing conclusion"}, JudgedAt: f.now.Format(time.RFC3339Nano)})
	}
	if err := judgment.Write(cl.Judgment.Document, d); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["classes"] = map[string]config.Class{"targets": cl}
	cfg["automatic"].(map[string]any)["max_items"] = 1
	cfg["automatic"].(map[string]any)["selection_order"] = "largest_candidate_bytes"
	raw, _ = json.Marshal(cfg)
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	commitFixtureConfig(t, f.configDir)
	before := appSnapshot(t, filepath.Dir(big))
	for i := 0; i < 2; i++ {
		artifact := f.planWithApp(t, a)
		counts := artifact.ClassCounts["targets"]
		if len(artifact.Actions) != 1 || artifact.Actions[0].Path != small || counts.MatchedCandidates != 2 || counts.EligibleCandidates != 1 {
			t.Fatalf("oversized larger tree consumed budget: %+v", artifact)
		}
		report := evaluateClassesContext(context.Background(), &config.Storage{Classes: map[string]config.Class{"targets": cl}}, f.now, nil, a.Storage)["targets"]
		if len(report.Withheld) != 1 || !strings.Contains(report.Withheld[0].Reason, "worktree_patch_not_preservable: tracked patch or Git metadata exceeds the 4 MiB salvage bound") || len(report.Retained) != 0 {
			t.Fatalf("refusal hidden: %+v", report)
		}
		if gate := storageeval.RecheckCandidateContext(context.Background(), big, cl, f.now); gate.Passed || !strings.Contains(gate.Reason, "4 MiB") {
			t.Fatalf("live recheck admitted oversized capture: %+v", gate)
		}
	}
	if after := appSnapshot(t, filepath.Dir(big)); after != before {
		t.Fatal("read-only admission mutated source")
	}
	if _, err := os.Stat(cl.Destroy.SalvageRoot); !os.IsNotExist(err) {
		t.Fatalf("preflight published a bundle: %v", err)
	}
	ledger, err := judgment.ReadRefusals()
	if err != nil || len(ledger.Refusals) != 0 {
		t.Fatalf("preflight persisted refusal: %+v %v", ledger, err)
	}
	// Existing logical withholding must retain its original reason rather than
	// executing the expensive capture for an inadmissible tree.
	for _, mode := range []string{"retain", "uncertain", "missing", "pin", "young", "claim"} {
		t.Run(mode, func(t *testing.T) {
			local := cl
			doc := d
			doc.Verdicts = append([]judgment.Verdict(nil), d.Verdicts...)
			if mode == "retain" || mode == "uncertain" {
				doc.Verdicts[0].Decision = mode
			}
			if mode == "missing" {
				doc.Verdicts = nil
			}
			if mode == "pin" {
				local.ExactPins = []string{filepath.Base(big)}
			}
			if mode == "young" {
				local.Age.MinAgeHours = 72
			}
			if mode == "claim" {
				b, _ := json.Marshal(map[string]any{"protocol": "claims-v1", "authority_id": "claims", "generated_at": f.now.Format(time.RFC3339Nano), "ttl_seconds": 3600, "coverage_roots": []string{filepath.Dir(big)}, "claims": []any{map[string]string{"path": big, "holder": "live", "state": "working"}}})
				if err := os.WriteFile(local.ActiveClaim.Document, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := judgment.Write(local.Judgment.Document, doc); err != nil {
				t.Fatal(err)
			}
			gate := storageeval.RecheckCandidateContext(context.Background(), big, local, f.now)
			if gate.Passed || strings.Contains(gate.Reason, "salvage bound") {
				t.Fatalf("capture ran before logical admission: %+v", gate)
			}
		})
	}
}
