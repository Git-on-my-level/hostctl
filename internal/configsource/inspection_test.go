package configsource

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInspectGitFailuresAreUnavailable(t *testing.T) {
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, newRemote(t, "linux:ONE"), "main", time.Now()); err != nil {
		t.Fatal(err)
	}
	original := gitExec
	t.Cleanup(func() { gitExec = original })
	for _, probe := range []string{"check-ref-format", "status", "rev-parse HEAD", "remote get-url origin", "rev-parse --verify"} {
		t.Run(probe, func(t *testing.T) {
			gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
				if strings.Contains(strings.Join(args, " "), probe) {
					return "", fmt.Errorf("sandbox denied probe")
				}
				return original(ctx, dir, args...)
			}
			status := Inspect(paths, nil)
			if status.State != "unavailable" || status.InSync || len(status.Diagnostics) == 0 {
				t.Fatalf("failed %s probe reported %+v", probe, status)
			}
		})
	}
}

func TestInspectUnreadableStateIsUnavailable(t *testing.T) {
	paths := testPaths(t.TempDir())
	// Reading a directory as a file fails on both supported platforms, even as root.
	paths.State = paths.Base
	got := Inspect(paths, nil)
	if got.State != "unavailable" || !got.Configured || got.InSync {
		t.Fatalf("unreadable state=%+v", got)
	}
}

func TestPrescriptionMatchesDoesNotHideReadDenial(t *testing.T) {
	root := t.TempDir()
	hosts := filepath.Join(root, "hosts")
	if err := os.Mkdir(hosts, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(hosts, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(hosts, 0o700) })
	if _, err := os.ReadDir(hosts); !errors.Is(err, os.ErrPermission) {
		t.Skip("host does not enforce mode read denial")
	}
	if _, err := PrescriptionMatches(root, "linux:ONE"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("read denial hidden: %v", err)
	}
}

func TestFailedAncestryProbeDoesNotClaimDivergence(t *testing.T) {
	original := gitExec
	t.Cleanup(func() { gitExec = original })
	gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] == "rev-parse" {
			return strings.Repeat("b", 40), nil
		}
		return "", fmt.Errorf("ancestry probe denied")
	}
	if got := refRelation(context.Background(), "unused", strings.Repeat("a", 40), "reviewed"); got != "unknown" {
		t.Fatalf("failed ancestry probe reported %s", got)
	}
}

func TestPrescriptionMatchesIgnoresHostDirectoryDocumentation(t *testing.T) {
	root := t.TempDir()
	hosts := filepath.Join(root, "hosts")
	if err := os.Mkdir(hosts, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hosts, "README.md"), []byte("Host roots live here."), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := PrescriptionMatches(root, "linux:ONE")
	if err != nil || len(got) != 0 {
		t.Fatalf("matches=%v err=%v", got, err)
	}
}

func TestReadStateRejectsTrailingJSONSymlinkAndNonUTCTimestamp(t *testing.T) {
	base := t.TempDir()
	paths := testPaths(base)
	valid := fmt.Sprintf(`{"schema_version":"1.0","remote":"/tmp/r","ref":"main","applied_commit":"%s","applied_at":"2026-09-08T00:00:00Z"}`, strings.Repeat("a", 40))

	// Trailing JSON token must be rejected.
	if err := os.WriteFile(paths.State, []byte(valid+` {"extra":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadState(paths); err == nil {
		t.Fatal("ReadState accepted trailing JSON token")
	}

	// Non-Z UTC offset (+00:00) must be rejected consistently across timezones.
	nonZ := strings.ReplaceAll(valid, "2026-09-08T00:00:00Z", "2026-09-08T00:00:00+00:00")
	if err := os.WriteFile(paths.State, []byte(nonZ), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadState(paths); err == nil {
		t.Fatal("ReadState accepted non-Z timestamp")
	}

	// Symlinked state.json must be rejected.
	realState := filepath.Join(base, "real-state.json")
	if err := os.WriteFile(realState, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(paths.State); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realState, paths.State); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadState(paths); err == nil {
		t.Fatal("ReadState followed symlinked state.json")
	}

	// jsonHostID must reject trailing tokens.
	if _, err := jsonHostID([]byte(`{"host_id":"linux:ONE"} {"extra":1}`)); err == nil {
		t.Fatal("jsonHostID accepted trailing JSON token")
	}

	// InspectContext must tolerate a nil context without panicking.
	absent := testPaths(filepath.Join(base, "absent"))
	var nilCtx context.Context
	if got := InspectContext(nilCtx, absent, nil); got.State != "absent" {
		t.Fatalf("InspectContext(nil) = %+v, want absent", got)
	}
}

func TestWriteStateBoundsAndInitRollsBackCheckoutOnStateWriteFailure(t *testing.T) {
	base := t.TempDir()
	paths := testPaths(base)
	oversized := State{
		SchemaVersion: StateSchemaVersion,
		Remote:        strings.Repeat("a", maxStateBytes),
		Ref:           "main",
		AppliedCommit: strings.Repeat("b", 40),
		AppliedAt:     "2026-09-08T00:00:00Z",
	}
	if err := WriteState(paths, oversized); err == nil {
		t.Fatal("WriteState accepted state exceeding maxStateBytes")
	}

	// Symlinked destination must be refused by WriteState.
	target := filepath.Join(base, "target.json")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, paths.State); err != nil {
		t.Fatal(err)
	}
	valid := State{
		SchemaVersion: StateSchemaVersion,
		Remote:        "/tmp/r",
		Ref:           "main",
		AppliedCommit: strings.Repeat("b", 40),
		AppliedAt:     "2026-09-08T00:00:00Z",
	}
	if err := WriteState(paths, valid); err == nil {
		t.Fatal("WriteState replaced symlinked state.json")
	}

	// If WriteState fails after checkout activation in Init, checkout must be
	// rolled back so retries are not wedged on config_source_checkout_exists.
	failBase := filepath.Join(t.TempDir(), "managed")
	failPaths := Paths{
		Base:     failBase,
		Checkout: filepath.Join(failBase, "checkout"),
		State:    filepath.Join(failBase, "missing-dir", "state.json"),
	}
	if _, err := Init(failPaths, newRemote(t, "linux:ONE"), "main", time.Now()); err == nil {
		t.Fatal("Init succeeded despite unwritable state destination")
	}
	if _, err := os.Lstat(failPaths.Checkout); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed Init left orphaned checkout behind: %v", err)
	}
}
