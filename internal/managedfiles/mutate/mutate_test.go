package mutate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	managedplan "github.com/Git-on-my-level/hostctl/internal/managedfiles/plan"
)

func TestForwardReverseForwardExactAbsence(t *testing.T) {
	artifact, target := fixtureArtifact(t, "absent", "")
	result, err := Execute(artifact, "forward", false, time.Now())
	if err != nil || !result.Mutated {
		t.Fatalf("forward=%+v err=%v", result, err)
	}
	if link, err := os.Readlink(target); err != nil || link != artifact.Actions[0].DesiredLinkText {
		t.Fatalf("link=%q err=%v", link, err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) == "" || contains(string(encoded), "source\\n") {
		t.Fatal("source content appeared in mutation result")
	}
	result, err = Execute(artifact, "reverse", false, time.Now())
	if err != nil || !result.Mutated {
		t.Fatalf("reverse=%+v err=%v", result, err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("reverse did not restore absence: %v", err)
	}
	result, err = Execute(artifact, "forward", false, time.Now())
	if err != nil || !result.Mutated {
		t.Fatalf("second forward=%+v err=%v", result, err)
	}
}

func contains(value, fragment string) bool { return strings.Contains(value, fragment) }

func TestReverseRestoresExactPriorLinkText(t *testing.T) {
	artifact, target := fixtureArtifact(t, "wrong_link", "/prior/exact-text")
	if _, err := Execute(artifact, "forward", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := Execute(artifact, "reverse", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(target); err != nil || link != "/prior/exact-text" {
		t.Fatalf("link=%q err=%v", link, err)
	}
}

func TestPreconditionChangeAndMissingReversalReceiptFailClosed(t *testing.T) {
	artifact, target := fixtureArtifact(t, "absent", "")
	if err := os.Symlink("/other", target); err != nil {
		t.Fatal(err)
	}
	if _, err := Execute(artifact, "forward", true, time.Now()); err == nil {
		t.Fatal("changed target passed dry run")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(artifact.Actions[0].DesiredLinkText, target); err != nil {
		t.Fatal(err)
	}
	if _, err := Execute(artifact, "reverse", true, time.Now()); err == nil {
		t.Fatal("reversal without receipt passed")
	}
}

func TestUncertainIntentAndStagingCollisionBlockRetry(t *testing.T) {
	artifact, target := fixtureArtifact(t, "absent", "")
	receiptPath, err := ReceiptPath(artifact.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(receiptPath), 0o700); err != nil {
		t.Fatal(err)
	}
	receipt := Receipt{SchemaVersion: receiptSchemaVersion, PlanDigest: artifact.Digest, Actions: map[string]ActionReceipt{"doc": {Name: "doc", State: "applying", UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)}}}
	data, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receiptPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Execute(artifact, "forward", false, time.Now()); err == nil {
		t.Fatal("uncertain intent did not block retry")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("uncertain retry mutated target: %v", err)
	}
	if err := os.Remove(receiptPath); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(filepath.Dir(target), tempName(artifact.Digest, "doc"))
	if err := os.Symlink("/foreign", stage); err != nil {
		t.Fatal(err)
	}
	if _, err := Execute(artifact, "forward", true, time.Now()); err == nil {
		t.Fatal("staging collision passed dry run")
	}
}

func fixtureArtifact(t *testing.T, prior, priorLink string) (managedplan.Artifact, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "linux" {
		t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	}
	runtimeDir, err := runtimeDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	target := filepath.Join(parent, "target")
	source := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(source, []byte("source\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	parentIdentity, err := managedplan.InspectParent(parent)
	if err != nil {
		t.Fatal(err)
	}
	priorTarget := managedplan.PriorTarget{State: prior}
	if prior == "wrong_link" {
		if err := os.Symlink(priorLink, target); err != nil {
			t.Fatal(err)
		}
		identity, err := managedplan.InspectSymlink(target)
		if err != nil {
			t.Fatal(err)
		}
		priorTarget.LinkText, priorTarget.Identity = &priorLink, &identity
	}
	artifact := managedplan.Artifact{SchemaVersion: managedplan.SchemaVersion, HostID: "fixture", Class: "managed-files", AdapterID: "fixture", CreatedAt: time.Now().UTC().Format(time.RFC3339), ExpiresAt: time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339), Prescription: managedplan.ConfigBinding{Source: "/config", Digest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, CapabilityDigest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", ReferenceCount: 1, Actions: []managedplan.Action{{Name: "doc", SourcePath: source, SourceSHA256: "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", TargetPath: target, DesiredLinkText: source, Parent: parentIdentity, Prior: priorTarget}}}
	artifact.Digest, err = managedplan.Digest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	return artifact, target
}

func runtimeDirectory() (string, error) {
	if runtime.GOOS == "darwin" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, "Library", "Application Support", "hostctl", "runtime"), nil
	}
	state := os.Getenv("XDG_STATE_HOME")
	return filepath.Join(state, "hostctl", "runtime"), nil
}

func TestMutateRefusesSymlinkedReceiptAndNilWrongLinkPrior(t *testing.T) {
	artifact, _ := fixtureArtifact(t, "absent", "")
	receiptPath, err := ReceiptPath(artifact.Digest)
	if err != nil {
		t.Fatal(err)
	}
	// Symlinked receipts directory must be refused.
	realDir := filepath.Join(t.TempDir(), "real-receipts")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(filepath.Dir(receiptPath)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, filepath.Dir(receiptPath)); err != nil {
		t.Fatal(err)
	}
	if _, err := Execute(artifact, "forward", false, time.Now()); err == nil {
		t.Fatal("Execute wrote into symlinked receipts directory")
	}
	if err := os.Remove(filepath.Dir(receiptPath)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(receiptPath), 0o700); err != nil {
		t.Fatal(err)
	}
	// Symlinked receipt file must be refused.
	realFile := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(realFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realFile, receiptPath); err != nil {
		t.Fatal(err)
	}
	if _, err := Execute(artifact, "forward", false, time.Now()); err == nil {
		t.Fatal("Execute forward followed symlinked receipt file")
	}
	if _, err := Execute(artifact, "reverse", true, time.Now()); err == nil {
		t.Fatal("Execute reverse followed symlinked receipt file")
	}

	// Malformed wrong_link action with nil Prior.LinkText / Prior.Identity must return error, not panic.
	bad, _ := fixtureArtifact(t, "wrong_link", "/prior")
	bad.Actions[0].Prior.LinkText = nil
	bad.Actions[0].Prior.Identity = nil
	bad.Digest, err = managedplan.Digest(bad)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Execute(bad, "forward", true, time.Now()); err == nil {
		t.Fatal("malformed wrong_link with nil prior fields succeeded")
	}
}

func TestSaveReceiptRejectsOversizedAndSymlinkedTarget(t *testing.T) {
	artifact, _ := fixtureArtifact(t, "absent", "")
	receiptPath, err := ReceiptPath(artifact.Digest)
	if err != nil {
		t.Fatal(err)
	}
	oversized := Receipt{
		SchemaVersion: receiptSchemaVersion,
		PlanDigest:    artifact.Digest,
		Actions: map[string]ActionReceipt{
			strings.Repeat("x", maxReceiptBytes): {Name: "doc", State: "applied", UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)},
		},
	}
	if err := saveReceipt(receiptPath, oversized); err == nil {
		t.Fatal("saveReceipt accepted receipt exceeding maxReceiptBytes")
	}

	if err := os.MkdirAll(filepath.Dir(receiptPath), 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim.json")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, receiptPath); err != nil {
		t.Fatal(err)
	}
	valid := Receipt{SchemaVersion: receiptSchemaVersion, PlanDigest: artifact.Digest, Actions: map[string]ActionReceipt{}}
	if err := saveReceipt(receiptPath, valid); err == nil {
		t.Fatal("saveReceipt replaced symlinked receipt")
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != "keep" {
		t.Fatalf("victim disturbed: %q %v", got, err)
	}
}

func TestAbsentTargetIsNotReplaced(t *testing.T) {
	artifact, target := fixtureArtifact(t, "absent", "")
	testBeforeMutate = func(managedplan.Action) {
		if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { testBeforeMutate = nil }()
	if _, err := Execute(artifact, "forward", false, time.Now()); err == nil {
		t.Fatal("apply replaced a new file")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "keep" {
		t.Fatalf("target=%q err=%v", data, err)
	}
}

func TestRenameErrorRestoresReceipt(t *testing.T) {
	artifact, _ := fixtureArtifact(t, "wrong_link", "/prior/one")
	parent := t.TempDir()
	target := filepath.Join(parent, "second")
	if err := os.Symlink("/prior/two", target); err != nil {
		t.Fatal(err)
	}
	parentIdentity, err := managedplan.InspectParent(parent)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := managedplan.InspectSymlink(target)
	if err != nil {
		t.Fatal(err)
	}
	link := "/prior/two"
	second := artifact.Actions[0]
	second.Name, second.TargetPath, second.Parent = "second", target, parentIdentity
	second.Prior = managedplan.PriorTarget{State: "wrong_link", LinkText: &link, Identity: &identity}
	artifact.Actions, artifact.ReferenceCount = append(artifact.Actions, second), 2
	if artifact.Digest, err = managedplan.Digest(artifact); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	testBeforeMutate = func(action managedplan.Action) {
		if action.Name == "second" {
			if err := os.Chmod(parent, 0o500); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer func() { testBeforeMutate = nil }()
	defer os.Chmod(parent, original.Mode().Perm())
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	result, err := Execute(artifact, "forward", false, time.Now())
	if err == nil {
		t.Fatal("second action succeeded")
	}
	receipt, err := loadReceipt(result.ReceiptPath, artifact)
	if err != nil {
		t.Fatal(err)
	}
	if _, recorded := receipt.Actions["second"]; recorded || receipt.Actions["doc"].State != "applied" {
		t.Fatalf("receipt=%+v", receipt.Actions)
	}
	testBeforeMutate = nil
	if err := os.Chmod(parent, original.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	// Reversing immediately after a partial apply (both dry-run and real) rolls
	// back the applied first action without choking on the unapplied second action.
	if _, err := Execute(artifact, "reverse", true, time.Now()); err != nil {
		t.Fatalf("dry-run reverse after partial apply: %v", err)
	}
	if _, err := Execute(artifact, "reverse", false, time.Now()); err != nil {
		t.Fatalf("reverse after partial apply: %v", err)
	}
	if got, err := os.Readlink(artifact.Actions[0].TargetPath); err != nil || got != "/prior/one" {
		t.Fatalf("first link after immediate reverse=%q err=%v", got, err)
	}
	if got, err := os.Readlink(target); err != nil || got != "/prior/two" {
		t.Fatalf("second link after immediate reverse=%q err=%v", got, err)
	}
}
