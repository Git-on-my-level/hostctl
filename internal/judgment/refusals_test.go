package judgment

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
)

func refusalTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	path, err := RefusalPath()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCodedRemovalRefusalPersistenceIgnoresDiagnostics(t *testing.T) {
	transient := []string{
		"removal_deadline", "removal_canceled", "apply_operation_timeout", "measurement_limit", "traversal_limit_exceeded", "candidate_measurement_overflow",
		"apply_probe_timeout", "leftover_probe_timeout", "worktree_probe_timeout", "git_probe_timeout", "open_handle_tool_missing", "open_handle_probe_permission_denied", "open_handle_probe_ambiguous", "worktree_admin_open_handle_tool_missing", "worktree_admin_open_handle_probe_failed", "worktree_admin_open_handle_probe_timeout", "worktree_admin_open_handle_probe_permission_denied", "worktree_admin_open_handle_probe_ambiguous", "worktree_registration_indeterminate", "worktree_admin_probe_failed", "git_tool_missing", "git_probe_permission_denied", "git_probe_ambiguous", "git_probe_failed",
		"open_handle_present", "worktree_admin_open_handle_present", "open_handle_probe_failed", "open_handle_probe_timeout", "in_use", "needs_judgment", "authority_unavailable",
		"active_claim_claimed", "active_claim_indeterminate", "active_claim_document_absent", "active_claim_document_unreadable", "active_claim_document_malformed", "active_claim_authority_mismatch", "active_claim_document_stale",
		"apply_time_active_claim_claimed", "apply_time_active_claim_indeterminate", "apply_time_active_claim_document_absent", "apply_time_active_claim_document_unreadable", "apply_time_active_claim_document_malformed", "apply_time_active_claim_authority_mismatch", "apply_time_active_claim_document_stale",
	}
	for _, code := range append(transient, "ignored_credential_marker", "ignored_content_not_allowlisted", "ignored_secret_pattern", "credential_probe_partial", "credential_probe_lstat_failed", "salvage_index_flags", "salvage_staged_unstaged", "salvage_content_filter", "salvage_byte_limit", "git_worktree_remove_refused", "git_worktree_remove_refused_after_submodule_release", "submodule_release_incomplete", "future_unknown", "removal_unknown", "") {
		t.Run(code, func(t *testing.T) {
			file := refusalTestHome(t)
			persistent := true
			for _, c := range transient {
				if c == code {
					persistent = false
				}
			}
			// Even contradictory/truncated diagnostics cannot change a structured code.
			r := Refusal{StateDigest: "same", Code: code, Detail: strings.Repeat("/timeout/open file/measurement/unavailable", 30)[:512], At: "2026-10-15T09:26:15Z"}
			if err := UpdateRefusal("/candidate", &r); err != nil {
				t.Fatal(err)
			}
			ledger, err := ReadRefusals()
			if err != nil {
				t.Fatal(err)
			}
			_, present := ledger.Refusals["/candidate"]
			if present != persistent {
				t.Fatalf("code %q persisted=%v want=%v", code, present, persistent)
			}
			if !persistent {
				if _, err := os.Stat(file); !os.IsNotExist(err) {
					t.Fatalf("transient wrote ledger: %v", err)
				}
			}
			// A previous/foreign writer may have stored a transient code already.
			if err := localstate.Write(file, RefusalLedger{SchemaVersion: RefusalSchema, Refusals: map[string]Refusal{"/candidate": r}}); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			ledger, err = ReadRefusals()
			if err != nil {
				t.Fatal(err)
			}
			_, present = ledger.Refusals["/candidate"]
			if present != persistent {
				t.Fatalf("stored code %q persisted=%v", code, present)
			}
			after, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("read mutated ledger: %v", err)
			}
		})
	}
}

func TestLegacyRefusalMigrationIsConservativeAndReadOnly(t *testing.T) {
	for _, tc := range []struct {
		detail string
		keep   bool
	}{
		{"apply_time_active_claim_claimed: owner", false},
		{"active_claim:claimed:owner", false},
		{"worktree_candidate_recheck: active_claim:claimed:owner", false},
		{"final worktree gates refused; worktree kept: active_claim:claimed:owner", false},
		{"path X exceeded max entries 100000: directory measurement exceeded traversal limit", false},
		{"apply_operation_timeout: context deadline exceeded", false},
		{"context deadline exceeded", false},
		{"needs_judgment:pending", false},
		{"final worktree gates refused; worktree kept: ignored_credential_marker: .env", true},
		{"ignored_content_not_allowlisted: cache", true},
		{"credential_probe_partial: timeout", true},
		{"salvage before removal failed; worktree kept: untracked entry timeout is not a regular file", true},
		{"non-force worktree removal refused: /timeout/open file/measurement contains modified or untracked files", true},
		{"path X exceeded max entries: directory measurement exceeded traversal limit; ignored_secret_pattern", true},
		{"unknown operational failure", true},
		{"authority unavailable", true},
		{"/timeout/open file/measurement: unknown", true},
		{strings.Repeat("/timeout/", 70), true},
		{"tracked index flags can hide local content; worktree kept", true},
		{"distinct staged and unstaged content is not preserved by patch salvage; worktree kept", true},
		{"tracked content filter is not preserved by patch salvage; worktree kept", true},
		{"unique local content exceeds the 67108864-byte salvage bound", true},
	} {
		t.Run(tc.detail, func(t *testing.T) {
			file := refusalTestHome(t)
			// Old releases stored either no code or the generic Git code for all errors.
			for _, code := range []string{"", "git_worktree_remove_refused"} {
				r := Refusal{Code: code, Detail: tc.detail, StateDigest: "same"}
				if err := localstate.Write(file, RefusalLedger{SchemaVersion: 1, Refusals: map[string]Refusal{"/candidate": r}}); err != nil {
					t.Fatal(err)
				}
				before, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				ledger, err := ReadRefusals()
				if err != nil {
					t.Fatal(err)
				}
				_, present := ledger.Refusals["/candidate"]
				if present != tc.keep {
					t.Fatalf("legacy keep=%v want=%v", present, tc.keep)
				}
				after, err := os.ReadFile(file)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("read mutated ledger: %v", err)
				}
			}
		})
	}
}

// Refusals the pre-discard remover recorded for a recovery transfer must not
// keep an unchanged tree forever once the remover can perform that transfer.
// The same record written by a current remover, and every other record from
// the old schema, still vetoes; reading never rewrites the ledger.
func TestObsoleteRecoveryTransferRefusalIsDroppedOnlyFromOldLedgers(t *testing.T) {
	obsolete := Refusal{StateDigest: "same", Code: "ignored_content_not_allowlisted", Detail: obsoleteRecoveryTransferRefusal, At: "2026-10-22T20:15:04Z"}
	other := Refusal{StateDigest: "same", Code: "ignored_content_not_allowlisted", Detail: "ignored_content_not_allowlisted: cache", At: "2026-10-22T20:15:04Z"}
	for _, tc := range []struct {
		schema       int
		keepObsolete bool
	}{{1, false}, {2, false}, {RefusalSchema, true}} {
		file := refusalTestHome(t)
		if err := localstate.Write(file, RefusalLedger{SchemaVersion: tc.schema, Refusals: map[string]Refusal{"/obsolete": obsolete, "/other": other}}); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		ledger, err := ReadRefusals()
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := ledger.Refusals["/obsolete"]; ok != tc.keepObsolete {
			t.Fatalf("schema %d: obsolete refusal kept=%v want %v", tc.schema, ok, tc.keepObsolete)
		}
		if _, ok := ledger.Refusals["/other"]; !ok {
			t.Fatalf("schema %d: unrelated refusal dropped", tc.schema)
		}
		if after, err := os.ReadFile(file); err != nil || !bytes.Equal(before, after) {
			t.Fatalf("schema %d: read mutated ledger: %v", tc.schema, err)
		}
	}
	file := refusalTestHome(t)
	if err := localstate.Write(file, RefusalLedger{SchemaVersion: RefusalSchema + 1, Refusals: map[string]Refusal{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRefusals(); err == nil {
		t.Fatal("a ledger from a newer writer was accepted")
	}
}

func TestRefusalActiveRetryWindow(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, at, digest string
		want             bool
	}{
		{"fresh", now.Format(time.RFC3339Nano), "same", true},
		{"boundary", now.Add(-6 * time.Hour).Format(time.RFC3339Nano), "same", true},
		{"expired", now.Add(-6*time.Hour - time.Nanosecond).Format(time.RFC3339Nano), "same", false},
		{"changed", now.Format(time.RFC3339Nano), "different", false},
		{"invalid", "invalid", "same", true},
		{"future", now.Add(time.Hour).Format(time.RFC3339Nano), "same", true},
		{"empty digest", now.Format(time.RFC3339Nano), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := Probe{now: now, Refusals: map[string]Refusal{"/tree": {StateDigest: "same", At: tc.at}}}
			if got := p.RefusalActive("/tree", tc.digest); got != tc.want {
				t.Fatalf("active=%v want=%v", got, tc.want)
			}
			if p.RefusalActive("/missing", tc.digest) {
				t.Fatal("absent refusal active")
			}
		})
	}
	// Missing documents must still use the supplied clock for refusal expiry.
	p := Read(filepath.Join(t.TempDir(), "absent"), "test", "policy", now, 0)
	p.Refusals = map[string]Refusal{"/tree": {StateDigest: "same", At: now.Add(-7 * time.Hour).Format(time.RFC3339Nano)}}
	if p.RefusalActive("/tree", "same") {
		t.Fatal("missing document lost refusal clock")
	}
}

func TestUpdateRefusalEvictionTieBreaksDeterministically(t *testing.T) {
	path := refusalTestHome(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	stamp := "2026-11-03T12:00:00Z"
	seed := RefusalLedger{SchemaVersion: RefusalSchema, Refusals: make(map[string]Refusal, maxRefusals)}
	for i := 0; i < maxRefusals; i++ {
		p := fmt.Sprintf("/work/%05d", i)
		seed.Refusals[p] = Refusal{StateDigest: "d", Code: "unique_local_content", Detail: "d", At: stamp}
	}
	for round := 0; round < 5; round++ {
		if err := localstate.Write(path, seed); err != nil {
			t.Fatal(err)
		}
		if err := UpdateRefusal("/work/zzzzz", &Refusal{StateDigest: "d", Code: "unique_local_content", Detail: "d", At: stamp}); err != nil {
			t.Fatal(err)
		}
		got, err := ReadRefusals()
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := got.Refusals["/work/00000"]; exists {
			t.Fatalf("round %d: expected lexicographically smallest tie /work/00000 to be evicted", round)
		}
		if _, exists := got.Refusals["/work/00001"]; !exists {
			t.Fatalf("round %d: expected /work/00001 to remain", round)
		}
	}
}
