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
