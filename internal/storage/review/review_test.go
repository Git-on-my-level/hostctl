package review

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	hostID   = "darwin:FIXTURE"
	digest   = "sha256:" + "aa" + "00000000000000000000000000000000000000000000000000000000000000"
	selector = "sha256:bb00000000000000000000000000000000000000000000000000000000000000"
)

func at(t *testing.T, stamp string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// issue builds a signed, acknowledged sheet for one real directory, which is
// the only way to get a real device and inode into it.
func issue(t *testing.T, now time.Time) (Document, string) {
	t.Helper()
	root := t.TempDir()
	candidate := filepath.Join(root, "concluded")
	if err := os.Mkdir(candidate, 0o755); err != nil {
		t.Fatal(err)
	}
	document, err := Issue("worktrees", hostID, digest, selector, []Issued{{
		Path: candidate, Identifier: "concluded", SizeBytes: 1 << 20, AgeAt: "2026-08-01T00:00:00Z",
		GatesPassed: []string{"worktree_registered", "vcs_clean", "vcs_synced:origin"},
	}}, now)
	if err != nil {
		t.Fatal(err)
	}
	return document, candidate
}

func sign(document Document, by string) Document {
	document.AcknowledgedBy = by
	for i := range document.Candidates {
		document.Candidates[i].Acknowledged = true
	}
	return document
}

func writeDocument(t *testing.T, document Document) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ack.json")
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// An issued sheet approves nothing. If it did, running `storage review` would
// itself be the act of authorising destruction.
func TestIssuedSheetAuthorisesNothing(t *testing.T) {
	now := at(t, "2026-08-26T12:00:00Z")
	document, _ := issue(t, now)
	if document.AcknowledgedBy != "" {
		t.Fatalf("an issued sheet was pre-signed by %q", document.AcknowledgedBy)
	}
	if document.IssuedBy == "" {
		t.Fatal("an issued sheet recorded no provenance")
	}
	for _, candidate := range document.Candidates {
		if candidate.Acknowledged {
			t.Fatalf("%s arrived pre-approved", candidate.Path)
		}
		if candidate.Identity.Device == "" || candidate.Identity.Inode == "" {
			t.Fatalf("%s carries no identity to bind approval to", candidate.Path)
		}
		if len(candidate.GatesPassed) == 0 {
			t.Fatalf("%s asks for approval without saying what it proved", candidate.Path)
		}
	}
	binding, err := Bind(document, "worktrees", hostID, digest, selector, now)
	if err != nil {
		t.Fatalf("an unsigned sheet was refused rather than simply approving nothing: %v", err)
	}
	if len(binding.Approved) != 0 {
		t.Fatalf("an unsigned sheet approved %d candidates", len(binding.Approved))
	}
}

func TestBindFailsClosedWithAttributedCodes(t *testing.T) {
	now := at(t, "2026-08-26T12:00:00Z")
	tests := []struct {
		name string
		// mutate edits the signed document before it is bound.
		mutate func(Document) Document
		// bindAt overrides the binding clock.
		bindAt   string
		class    string
		hostID   string
		digest   string
		selector string
		want     string
	}{
		{
			name: "issued for another class",
			want: CodeUnbound, class: "other",
		},
		{
			name: "issued on another host",
			want: CodeUnbound, hostID: "darwin:SOMEWHERE-ELSE",
		},
		{
			name: "the prescription moved under it",
			want: CodeUnbound, digest: "sha256:cc00000000000000000000000000000000000000000000000000000000000000",
		},
		{
			name: "the class selector moved under it",
			want: CodeUnbound, selector: "sha256:dd00000000000000000000000000000000000000000000000000000000000000",
		},
		{
			name: "past its own expiry", want: CodeExpired, bindAt: "2026-08-27T12:00:01Z",
		},
		{
			name:   "approves candidates but names nobody",
			want:   CodeUnattributed,
			mutate: func(d Document) Document { d.AcknowledgedBy = "   "; return d },
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			document, _ := issue(t, now)
			document = sign(document, "david")
			if test.mutate != nil {
				document = test.mutate(document)
			}
			class, host, prescription, sel := "worktrees", hostID, digest, selector
			if test.class != "" {
				class = test.class
			}
			if test.hostID != "" {
				host = test.hostID
			}
			if test.digest != "" {
				prescription = test.digest
			}
			if test.selector != "" {
				sel = test.selector
			}
			bindAt := now
			if test.bindAt != "" {
				bindAt = at(t, test.bindAt)
			}
			_, err := Bind(document, class, host, prescription, sel, bindAt)
			if err == nil {
				t.Fatal("a document that does not bind was accepted")
			}
			if err.Code != test.want {
				t.Fatalf("code = %q, want %q (%s)", err.Code, test.want, err.Message)
			}
			if len(err.Details) < 2 {
				t.Fatalf("refusal details carry nothing actionable: %v", err.Details)
			}
		})
	}
}

func TestLoadFailsClosedWithAttributedCodes(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{"not json", `{`, CodeMalformed},
		{"wrong protocol", `{"protocol":"review-acknowledgement-v2","class":"c","host_id":"h","prescription_digest":"d","selector_digest":"s","issued_at":"2026-08-26T12:00:00Z","expires_at":"2026-08-27T12:00:00Z","candidates":[]}`, CodeMalformed},
		{"omits a binding field", `{"protocol":"review-acknowledgement-v1","class":"c","host_id":"h","prescription_digest":"","selector_digest":"s","issued_at":"2026-08-26T12:00:00Z","expires_at":"2026-08-27T12:00:00Z","candidates":[]}`, CodeMalformed},
		{"omits candidates", `{"protocol":"review-acknowledgement-v1","class":"c","host_id":"h","prescription_digest":"d","selector_digest":"s","issued_at":"2026-08-26T12:00:00Z","expires_at":"2026-08-27T12:00:00Z"}`, CodeMalformed},
		{"unparseable expiry", `{"protocol":"review-acknowledgement-v1","class":"c","host_id":"h","prescription_digest":"d","selector_digest":"s","issued_at":"2026-08-26T12:00:00Z","expires_at":"tomorrow","candidates":[]}`, CodeMalformed},
		{"relative candidate path", `{"protocol":"review-acknowledgement-v1","class":"c","host_id":"h","prescription_digest":"d","selector_digest":"s","issued_at":"2026-08-26T12:00:00Z","expires_at":"2026-08-27T12:00:00Z","candidates":[{"path":"rel","identity":{"device":"1","inode":"2"},"acknowledged":true}]}`, CodeMalformed},
		{"one path with two answers", `{"protocol":"review-acknowledgement-v1","class":"c","host_id":"h","prescription_digest":"d","selector_digest":"s","issued_at":"2026-08-26T12:00:00Z","expires_at":"2026-08-27T12:00:00Z","candidates":[{"path":"/a","identity":{"device":"1","inode":"2"},"acknowledged":true},{"path":"/a","identity":{"device":"1","inode":"2"},"acknowledged":false}]}`, CodeMalformed},
		{"candidate with no identity", `{"protocol":"review-acknowledgement-v1","class":"c","host_id":"h","prescription_digest":"d","selector_digest":"s","issued_at":"2026-08-26T12:00:00Z","expires_at":"2026-08-27T12:00:00Z","candidates":[{"path":"/a","identity":{"device":"","inode":""},"acknowledged":true}]}`, CodeMalformed},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ack.json")
			if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if err == nil {
				t.Fatal("a document that cannot be trusted was accepted")
			}
			if err.Code != test.want {
				t.Fatalf("code = %q, want %q (%s)", err.Code, test.want, err.Message)
			}
			if _, ok := err.Details["defect"]; !ok {
				t.Fatalf("a malformed refusal did not name the defect: %v", err.Details)
			}
		})
	}
	if _, err := Load(filepath.Join(t.TempDir(), "absent.json")); err == nil || err.Code != CodeUnreadable {
		t.Fatalf("a missing acknowledgement was not refused as unreadable: %v", err)
	}
}

// The identity binding is the one that matters most, because it is the only
// one that catches a path being reused between review and plan. Approval was
// given to a directory, not to a name.
func TestRestrictHonoursIdentityAndCurrentGates(t *testing.T) {
	now := at(t, "2026-08-26T12:00:00Z")
	document, candidate := issue(t, now)
	document = sign(document, "david")
	binding, err := Bind(document, "worktrees", hostID, digest, selector, now)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("unchanged candidate is authorised", func(t *testing.T) {
		restricted, dropped := binding.Restrict([]string{candidate})
		if len(restricted.Approved) != 1 || len(dropped) != 0 {
			t.Fatalf("approved=%d dropped=%+v", len(restricted.Approved), dropped)
		}
		if restricted.AcknowledgedBy != "david" || restricted.DocumentDigest == "" {
			t.Fatalf("the restriction lost who approved it: %+v", restricted)
		}
	})

	t.Run("candidate no longer reviewable is dropped", func(t *testing.T) {
		restricted, dropped := binding.Restrict(nil)
		if len(restricted.Approved) != 0 || len(dropped) != 1 {
			t.Fatalf("approved=%d dropped=%+v", len(restricted.Approved), dropped)
		}
		if dropped[0].Path != candidate || dropped[0].Reason == "" {
			t.Fatalf("drop did not explain itself: %+v", dropped[0])
		}
	})

	t.Run("path reused by a different directory is dropped", func(t *testing.T) {
		// Allocate the replacement while the reviewed directory still exists,
		// then rename it into place. Remove-then-mkdir is not a valid identity
		// fixture: overlayfs may immediately reuse the freed inode, making the
		// path look unchanged even though the directory was replaced.
		replacement := filepath.Join(filepath.Dir(candidate), "replacement")
		if err := os.Mkdir(replacement, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(candidate); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, candidate); err != nil {
			t.Fatal(err)
		}
		restricted, dropped := binding.Restrict([]string{candidate})
		if len(restricted.Approved) != 0 {
			t.Fatal("approval transferred to a directory nobody reviewed")
		}
		if len(dropped) != 1 || dropped[0].Reason == "" {
			t.Fatalf("dropped=%+v", dropped)
		}
	})

	t.Run("vanished candidate is dropped", func(t *testing.T) {
		if err := os.Remove(candidate); err != nil {
			t.Fatal(err)
		}
		restricted, dropped := binding.Restrict([]string{candidate})
		if len(restricted.Approved) != 0 || len(dropped) != 1 {
			t.Fatalf("approved=%d dropped=%+v", len(restricted.Approved), dropped)
		}
	})
}

func TestRoundTripThroughDisk(t *testing.T) {
	now := at(t, "2026-08-26T12:00:00Z")
	document, candidate := issue(t, now)
	loaded, err := Load(writeDocument(t, sign(document, "david")))
	if err != nil {
		t.Fatalf("a sheet hostctl issued did not load: %v", err)
	}
	binding, bindErr := Bind(loaded, "worktrees", hostID, digest, selector, now)
	if bindErr != nil {
		t.Fatalf("a sheet hostctl issued did not bind: %v", bindErr)
	}
	restricted, dropped := binding.Restrict([]string{candidate})
	if len(restricted.Approved) != 1 || len(dropped) != 0 {
		t.Fatalf("approved=%d dropped=%+v", len(restricted.Approved), dropped)
	}
}

func TestLoadStrictJSONAndDeterministicDefects(t *testing.T) {
	base := `{"protocol":"review-acknowledgement-v1","class":"c","host_id":"h","prescription_digest":"d","selector_digest":"s","issued_at":"2026-08-26T12:00:00Z","expires_at":"2026-08-27T12:00:00Z","candidates":[]}`
	for _, tc := range []struct{ name, body string }{
		{"unknown field", strings.Replace(base, `"candidates":[]`, `"extra":true,"candidates":[]`, 1)},
		{"trailing token", base + ` {"extra":1}`},
		{"duplicate key", strings.Replace(base, `"class":"c"`, `"class":"c","class":"c"`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ack.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil || err.Code != CodeMalformed {
				t.Fatalf("Load(%s) = %v, want %s", tc.name, err, CodeMalformed)
			}
		})
	}
	if _, err := Load(t.TempDir()); err == nil || err.Code != CodeUnreadable {
		t.Fatalf("Load(dir) = %v, want %s", err, CodeUnreadable)
	}
	empty := Document{Protocol: Protocol, Candidates: []Candidate{}}
	for i := 0; i < 20; i++ {
		if got := empty.defects(); got != "omits class" {
			t.Fatalf("iter %d: defects() = %q, want deterministic %q", i, got, "omits class")
		}
	}
}
