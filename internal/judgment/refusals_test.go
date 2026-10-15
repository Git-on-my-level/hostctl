package judgment

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"hostctl/internal/localstate"
)

func TestRemovalRefusalPersistenceAndLegacyRead(t *testing.T) {
	for _, tc := range []struct {
		detail     string
		persistent bool
	}{
		{"salvage before removal failed: untracked entry X is not a regular file", true},
		{"untracked file X: salvage entry is not a regular file", true},
		{"non-force worktree removal refused: exit status 128\nfatal: worktree contains modified or untracked files, use --force to delete it", true},
		{"contains modified files", true},
		{"unique local content; non-force deletion withheld", true},
		{"apply_time_active_claim_claimed: claimed by uid-501-cwd (state running)", false},
		{"active_claim:claimed:owner", false},
		{"final worktree gates refused; worktree kept: active_claim:claimed", false},
		{"path X exceeded max entries 100000: directory measurement exceeded traversal limit", false},
		{"apply_operation_timeout: deadline exceeded", false},
		{"context canceled", false},
		{"in_use: open handles", false},
		{"device or resource busy", false},
		{"needs_judgment:pending", false},
		{"authority unavailable", false},
		{"non-force worktree removal refused: context deadline exceeded", false},
		{"non-force worktree removal refused: permission denied", false},
		{"unknown operational failure", false},
	} {
		t.Run(tc.detail, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
			path, err := RefusalPath()
			if err != nil {
				t.Fatal(err)
			}
			refusal := Refusal{StateDigest: "same-state", Code: "git_worktree_remove_refused", Detail: tc.detail, At: "2026-10-15T09:26:15Z"}
			// Bypass the writer to reproduce a pre-upgrade ledger exactly.
			if err := localstate.Write(path, RefusalLedger{SchemaVersion: RefusalSchema, Refusals: map[string]Refusal{"/candidate": refusal}}); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			ledger, err := ReadRefusals()
			if err != nil {
				t.Fatal(err)
			}
			_, present := ledger.Refusals["/candidate"]
			if present != tc.persistent {
				t.Fatalf("legacy persistence=%v want=%v", present, tc.persistent)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("read mutated ledger: %v", err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := UpdateRefusal("/candidate", &refusal); err != nil {
				t.Fatal(err)
			}
			ledger, err = ReadRefusals()
			if err != nil {
				t.Fatal(err)
			}
			_, present = ledger.Refusals["/candidate"]
			if present != tc.persistent {
				t.Fatalf("new persistence=%v want=%v", present, tc.persistent)
			}
			if !tc.persistent {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("transient created ledger: %v", err)
				}
			}
		})
	}
}
