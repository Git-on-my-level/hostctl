package judgment

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixtureDocument(now time.Time) Document {
	return Document{Protocol: Protocol, AuthorityID: "reclaim", GeneratedAt: now.Format(time.RFC3339Nano), TTLSeconds: DefaultTTL, PolicyDigest: Digest([]byte("policy")), Publisher: Publisher{"zai", "glm-5.3-flash"}, Verdicts: []Verdict{{Path: "/work/candidate", Decision: "reclaim", RemoteEvidence: []string{"origin contains HEAD"}, Reason: "work is remote", StateDigest: Digest([]byte("state"))}}}
}
func TestReaderFailClosed(t *testing.T) {
	now := time.Now().UTC()
	for _, kind := range []string{"reclaim", "retain", "uncertain", "missing_path", "stale", "future", "symlink", "bad_mode", "special_mode", "directory", "oversize", "unknown", "duplicate", "duplicate_path", "no_evidence", "no_state", "policy", "model"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "judgment.json")
			d := fixtureDocument(now)
			switch kind {
			case "retain", "uncertain":
				d.Verdicts[0].Decision = kind
			case "stale":
				d.GeneratedAt = now.Add(-7 * time.Hour).Format(time.RFC3339Nano)
			case "future":
				d.GeneratedAt = now.Add(time.Hour).Format(time.RFC3339Nano)
			case "duplicate_path":
				d.Verdicts = append(d.Verdicts, d.Verdicts[0])
			case "no_evidence":
				d.Verdicts[0].RemoteEvidence = []string{}
			case "no_state":
				d.Verdicts[0].StateDigest = ""
			case "policy":
				d.PolicyDigest = Digest([]byte("changed"))
			case "model":
				d.Publisher.Model = "substitute"
			}
			if err := Write(path, d); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "symlink":
				if err := os.Rename(path, path+".real"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".real", path); err != nil {
					t.Fatal(err)
				}
			case "bad_mode":
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			case "special_mode":
				if err := os.Chmod(path, 0600|os.ModeSetuid); err != nil {
					t.Fatal(err)
				}
				st, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if st.Mode()&os.ModeSetuid == 0 {
					t.Skip("fixture filesystem did not retain the setuid bit; this case requires a filesystem that can represent it")
				}

			case "directory":
				os.Remove(path)
				os.Mkdir(path, 0700)
			case "oversize":
				os.WriteFile(path, []byte(strings.Repeat(" ", MaxDocument+1)), 0600)
			case "unknown", "duplicate":
				b, _ := os.ReadFile(path)
				extra := `"unexpected":true,`
				if kind == "duplicate" {
					extra = `"protocol":"judgment-v1",`
				}
				os.WriteFile(path, append([]byte("{"+extra), b[1:]...), 0600)
			}
			p := Read(path, "reclaim", Digest([]byte("policy")), now, 0)
			candidate := "/work/candidate"
			if kind == "missing_path" {
				candidate += "-other"
			}
			answer := p.Evaluate(candidate)
			if kind == "reclaim" || kind == "retain" || kind == "uncertain" {
				if answer.Decision != kind {
					t.Fatalf("%+v %+v", p, answer)
				}
			} else if answer.Decision != "indeterminate" {
				t.Fatalf("unsafe admission: %+v", answer)
			}
		})
	}
	p := Read(filepath.Join(t.TempDir(), "missing"), "reclaim", Digest([]byte("policy")), now, 0)
	if p.Code != "judgment_document_missing" {
		t.Fatalf("%+v", p)
	}
}
func TestPolicyBoundedInCheckout(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "policy.md"), []byte("policy"), 0600)
	if _, err := Policy(root, "policy.md"); err != nil {
		t.Fatal(err)
	}
	os.Symlink(filepath.Join(root, "policy.md"), filepath.Join(root, "link.md"))
	for _, p := range []string{"../escape", "/absolute", "link.md"} {
		if _, err := Policy(root, p); err == nil {
			t.Fatalf("accepted %s", p)
		}
	}
}

func TestPolicyCheckoutAliasKeepsInternalSymlinkRefusals(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "policies"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "policies", "review.md"), []byte("reviewed policy"), 0600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"file-link.md":   filepath.Join(root, "policies", "review.md"),
		"directory-link": filepath.Join(root, "policies"),
		"outside-link":   t.TempDir(),
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, checkout := range []string{root, alias} {
		data, err := Policy(checkout, "policies/review.md")
		if err != nil || string(data) != "reviewed policy" {
			t.Fatalf("checkout %s: data=%q err=%v", checkout, data, err)
		}
		for _, relative := range []string{"file-link.md", "directory-link/review.md", "outside-link", "../escape", "/absolute"} {
			if _, err := Policy(checkout, relative); err == nil {
				t.Fatalf("checkout %s accepted %s", checkout, relative)
			}
		}
	}
}

func TestCarriedVerdictExpiresOnItsOwnTimeInsideAFreshDocument(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "verdicts.json")
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	digest := Digest([]byte("state"))
	d := Document{Protocol: Protocol, AuthorityID: "reclaim", GeneratedAt: now.Format(time.RFC3339Nano), TTLSeconds: DefaultTTL, PolicyDigest: Digest([]byte("policy")), Publisher: Publisher{Provider: "zai", Model: "glm-5.3-flash"}, Verdicts: []Verdict{
		{Path: "/work/carried", Decision: "reclaim", RemoteEvidence: []string{"origin contains HEAD"}, Reason: "remote", StateDigest: digest, JudgedAt: now.Add(-5 * time.Hour).Format(time.RFC3339Nano)},
		{Path: "/work/fresh", Decision: "reclaim", RemoteEvidence: []string{"origin contains HEAD"}, Reason: "remote", StateDigest: digest, JudgedAt: now.Format(time.RFC3339Nano)},
	}}
	if err := Write(path, d); err != nil {
		t.Fatal(err)
	}
	p := Read(path, "reclaim", Digest([]byte("policy")), now.Add(90*time.Minute), 0)
	if !p.Answering {
		t.Fatal(p)
	}
	if got := p.Evaluate("/work/carried"); got.Decision != "indeterminate" || got.Code != "judgment_verdict_expired" {
		t.Fatalf("a carried verdict past its own TTL still admitted: %+v", got)
	}
	if got := p.Evaluate("/work/fresh"); got.Decision != "reclaim" {
		t.Fatalf("fresh verdict = %+v", got)
	}
	// max_age_seconds narrows every verdict's lifetime, carried or not.
	if got := Read(path, "reclaim", Digest([]byte("policy")), now.Add(90*time.Minute), 3600).Evaluate("/work/fresh"); got.Decision == "reclaim" {
		t.Fatalf("max_age_seconds did not narrow the verdict: %+v", got)
	}
	d.Verdicts[1].JudgedAt = now.Add(time.Hour).Format(time.RFC3339Nano)
	if err := Write(path, d); err != nil {
		t.Fatal(err)
	}
	if p := Read(path, "reclaim", Digest([]byte("policy")), now, 0); p.Answering || p.Code != "judgment_document_invalid" {
		t.Fatalf("a verdict judged after its document was accepted: %+v", p)
	}
}

func TestCandidateSkipCodesMatchReaderOutcomes(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	d := fixtureDocument(now)
	d.Verdicts[0].JudgedAt = now.Add(-6 * time.Hour).Format(time.RFC3339Nano)
	path := filepath.Join(t.TempDir(), "judgment.json")
	if err := Write(path, d); err != nil {
		t.Fatal(err)
	}
	p := Read(path, "reclaim", d.PolicyDigest, now, 0)
	if !p.Answering {
		t.Fatal(p)
	}
	got := map[string]bool{"needs_judgment": true} // Generic gate for non-reclaim answers.
	for _, path := range []string{"/missing", d.Verdicts[0].Path} {
		answer := p.Evaluate(path)
		if answer.Decision != "indeterminate" || answer.StateDigest != "" {
			t.Fatal(answer)
		}
		got[answer.Code] = true
	}
	for _, code := range CandidateSkipCodes() {
		if !got[code] {
			t.Errorf("enumerated code %q is not a reader outcome", code)
		}
		delete(got, code)
	}
	if len(got) != 0 {
		t.Fatal("unregistered reader outcomes", got)
	}
}
