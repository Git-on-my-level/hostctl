package darwinapfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func snapshotDirectory(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "leaf"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func snapshotFixture(path string) []byte {
	return []byte("p42\x00\nf3\x00tREG\x00k1\x00n" + path + "\x00\n")
}

func TestSnapshotBatchesDirectoriesAndRefreshesFinalGate(t *testing.T) {
	a := newQuiet()
	a.snapshot = &openSnapshot{mount: func(string) (string, error) { return "/", nil }}
	first, second, busy := snapshotDirectory(t), snapshotDirectory(t), snapshotDirectory(t)
	calls, claims := 0, 0
	a.ApplyRunner = applyRunnerFunc(func(_ context.Context, name string, args ...string) (ApplyProbeOutput, error) {
		if name != lsofPath || strings.Join(args, " ") != "-nP -F0ftkn +f -- /" {
			t.Fatalf("unexpected invocation %v", args)
		}
		calls++
		if calls == 1 {
			return ApplyProbeOutput{Stdout: append(snapshotFixture(first+"-sibling/leaf"), snapshotFixture(busy+"/leaf")...)}, nil
		}
		return ApplyProbeOutput{Stdout: snapshotFixture(first)}, nil
	})
	a.processClaims = func(_ context.Context, path string) (bool, error) { claims++; return path == second, nil }
	for _, probe := range []struct{ path, code string }{
		{first, "open_handle_probe_clear"}, {second, "open_handle_present"}, {busy, "open_handle_present"}, {first, "open_handle_present"},
	} {
		v := a.ProbeOpenHandles(context.Background(), probe.path, true)
		if v.Code != probe.code || v.Safe != (probe.code == "open_handle_probe_clear") {
			t.Fatal(v)
		}
	}
	if calls != 2 || claims != 2 {
		t.Fatalf("snapshots=%d process scans=%d", calls, claims)
	}
}

func TestSnapshotAmbiguityRequiresExactFallback(t *testing.T) {
	dir := snapshotDirectory(t)
	valid := snapshotFixture("/elsewhere")
	for _, tc := range []struct {
		name string
		out  ApplyProbeOutput
		err  error
	}{
		{"empty", ApplyProbeOutput{}, nil},
		{"malformed", ApplyProbeOutput{Stdout: []byte("p42\x00\nf3\x00\n")}, nil},
		{"truncated", ApplyProbeOutput{Stdout: valid[:len(valid)-1]}, nil},
		{"hardlink", ApplyProbeOutput{Stdout: []byte(strings.Replace(string(valid), "k1", "k2", 1))}, nil},
		{"permission", ApplyProbeOutput{Stdout: valid, Stderr: []byte("Permission denied")}, nil},
		{"diagnostic", ApplyProbeOutput{Stdout: valid, Stderr: []byte("warning")}, nil},
		{"timeout", ApplyProbeOutput{Stdout: valid}, context.DeadlineExceeded},
		{"missing", ApplyProbeOutput{}, os.ErrNotExist},
		{"nonzero", ApplyProbeOutput{Stdout: valid, ExitCode: 1}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, deny := range []bool{true, false} {
				a := newQuiet()
				a.snapshot = &openSnapshot{mount: func(string) (string, error) { return "/", nil }}
				calls := 0
				a.ApplyRunner = applyRunnerFunc(func(_ context.Context, _ string, args ...string) (ApplyProbeOutput, error) {
					calls++
					if calls == 1 {
						return tc.out, tc.err
					}
					if strings.Join(args, " ") != "-nP -F0 +D "+dir {
						t.Fatal(args)
					}
					out := ApplyProbeOutput{ExitCode: 1}
					if deny {
						out.Stderr = []byte("permission denied")
					}
					return out, errors.New("exit status 1")
				})
				v := a.ProbeOpenHandles(context.Background(), dir, true)
				if calls != 2 || v.Safe == deny || deny && v.Code != "open_handle_probe_permission_denied" {
					t.Fatalf("fallback calls=%d verdict=%+v", calls, v)
				}
			}
		})
	}
}

func TestSnapshotCannotOverrideProcessScanError(t *testing.T) {
	a := newQuiet()
	a.snapshot = &openSnapshot{mount: func(string) (string, error) { return "/", nil }}
	a.ApplyRunner = applyRunnerFunc(func(context.Context, string, ...string) (ApplyProbeOutput, error) {
		return ApplyProbeOutput{Stdout: snapshotFixture("/elsewhere")}, nil
	})
	a.processClaims = func(context.Context, string) (bool, error) { return false, errors.New("unreadable process") }
	if v := a.ProbeOpenHandles(context.Background(), snapshotDirectory(t), true); v.Safe || v.Code != "open_handle_probe_failed" {
		t.Fatal(v)
	}
}
