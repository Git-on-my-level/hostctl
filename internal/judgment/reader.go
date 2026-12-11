// Package judgment reads an external admission document. It never invokes a publisher.
package judgment

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/Git-on-my-level/hostctl/internal/strictjson"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const Protocol = "judgment-v1"

// Verdict sources. A host verdict is decided deterministically by hostctl from
// host-collected evidence, without the model; a model verdict (or an absent
// source, for documents written before sources existed) came from the
// attested publisher.
const (
	SourceHost  = "host"
	SourceModel = "model"
)

// HostPublisher attests a document whose every verdict is host-decided.
var HostPublisher = Publisher{Provider: "hostctl", Model: "host-evidence-v1"}

const DefaultTTL = 21600
const MaxDocument = 4 << 20

type Publisher struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}
type Verdict struct {
	TransientFailures int      `json:"transient_failures,omitempty"`
	RetryAfter        string   `json:"retry_after,omitempty"`
	Path              string   `json:"path"`
	Decision          string   `json:"decision"`
	RemoteEvidence    []string `json:"remote_evidence"`
	Reason            string   `json:"reason"`
	// StateDigest binds admission to the exact local HEAD/status observed by judge.
	StateDigest string `json:"state_digest"`
	// JudgedAt is when this verdict was produced. A verdict carried forward
	// into a later document keeps its original time and expires on its own
	// TTL, so carrying never renews it. Absent means the document's time.
	JudgedAt string `json:"judged_at,omitempty"`
	// Source is "host" for a deterministic hostctl decision, else the model.
	Source string `json:"source,omitempty"`
}
type Document struct {
	Protocol     string    `json:"protocol"`
	AuthorityID  string    `json:"authority_id"`
	GeneratedAt  string    `json:"generated_at"`
	TTLSeconds   int64     `json:"ttl_seconds"`
	PolicyDigest string    `json:"policy_digest"`
	Publisher    Publisher `json:"publisher"`
	Verdicts     []Verdict `json:"verdicts"`
	LastPath     string    `json:"last_path,omitempty"`
	// ModelFailure is the closed code of a publisher run that failed while
	// this document was written. Host verdicts were still published; the
	// candidates that needed the model wait.
	ModelFailure       string `json:"model_failure,omitempty"`
	SkippedRateLimited int    `json:"skipped_rate_limited,omitempty"`
	ResetAt            string `json:"reset_at,omitempty"`
}
type Answer struct {
	Decision    string
	Code        string
	Reason      string
	StateDigest string
}
type Probe struct {
	Document  Document
	Code      string
	Reason    string
	Answering bool
	// Refusals is the removal-refusal ledger read with this probe; a ledger
	// that could not be read sets RefusalsUnreadable and withholds every
	// judged candidate.
	Refusals           map[string]Refusal
	RefusalsUnreadable string
	// now and lifetime let Evaluate expire individual carried verdicts.
	now      time.Time
	lifetime time.Duration
}

func Digest(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// Read checks a document against the legacy publisher contract.
func Read(path, authority, policyDigest string, now time.Time, maxAge int64) Probe {
	return ReadContract(path, authority, policyDigest, now, maxAge, Contract{})
}

// ReadContract checks a document whose model verdicts must be attested by the
// class's prescribed publisher adapter.
func ReadContract(path, authority, policyDigest string, now time.Time, maxAge int64, contract Contract) Probe {
	fail := func(code, reason string) Probe { return Probe{Code: code, Reason: reason, now: now} }
	data, err := readFile(path, true, MaxDocument)
	if os.IsNotExist(err) {
		return fail("judgment_document_missing", "the judgment authority has not published a document")
	}
	if err != nil {
		return fail("judgment_document_invalid", "judgment must be an owned, bounded, mode-0600 regular file")
	}
	var d Document
	if err = strictjson.Decode(data, &d); err != nil {
		return fail("judgment_document_invalid", "judgment JSON is malformed or has duplicate/unknown fields")
	}
	if d.Protocol != Protocol || d.AuthorityID != authority || authority == "" || d.Verdicts == nil || len(d.PolicyDigest) != 64 || d.PolicyDigest != policyDigest || d.TTLSeconds <= 0 || d.TTLSeconds > DefaultTTL {
		return fail("judgment_document_invalid", "judgment protocol, authority, policy digest, verdicts, or TTL differs from its contract")
	}
	hostOnly := d.Publisher == HostPublisher
	if !hostOnly && !contract.Accepts(d.Publisher) {
		return fail("judgment_publisher_model_mismatch", "publisher did not attest the required provider and model")
	}
	at, err := time.Parse(time.RFC3339Nano, d.GeneratedAt)
	if maxAge <= 0 {
		maxAge = DefaultTTL
	}
	if err != nil || at.After(now.Add(5*time.Minute)) || !now.Before(at.Add(time.Duration(d.TTLSeconds)*time.Second)) || !now.Before(at.Add(time.Duration(maxAge)*time.Second)) {
		return fail("judgment_document_stale", "judgment heartbeat expired or its timestamp is invalid")
	}
	lifetime := time.Duration(d.TTLSeconds) * time.Second
	if cap := time.Duration(maxAge) * time.Second; cap < lifetime {
		lifetime = cap
	}
	seen := map[string]bool{}
	for _, v := range d.Verdicts {
		if v.JudgedAt != "" {
			judged, err := time.Parse(time.RFC3339Nano, v.JudgedAt)
			if err != nil || judged.After(at.Add(5*time.Minute)) {
				return fail("judgment_document_invalid", "verdict judged_at is invalid or later than its document")
			}
		}
		if !filepath.IsAbs(v.Path) || filepath.Clean(v.Path) != v.Path || seen[v.Path] || strings.TrimSpace(v.Reason) == "" || (v.Decision != "reclaim" && v.Decision != "retain" && v.Decision != "uncertain") || v.RemoteEvidence == nil {
			return fail("judgment_document_invalid", "invalid or duplicate candidate verdict")
		}
		if v.TransientFailures < 0 || v.TransientFailures > 16 || ((v.TransientFailures > 0 || v.RetryAfter != "") && !TransientVerdict(v)) {
			return fail("judgment_document_invalid", "retry metadata is not a bounded host evidence failure")
		}
		if v.RetryAfter != "" {
			retry, err := time.Parse(time.RFC3339Nano, v.RetryAfter)
			judged := at
			if v.JudgedAt != "" {
				judged, _ = time.Parse(time.RFC3339Nano, v.JudgedAt)
			}
			if err != nil || v.TransientFailures < 2 || retry.After(judged.Add(15*time.Minute)) {
				return fail("judgment_document_invalid", "candidate evidence retry deadline is invalid or excessive")
			}
		}
		seen[v.Path] = true
		if v.Source != "" && v.Source != SourceHost && v.Source != SourceModel {
			return fail("judgment_document_invalid", "verdict source is not host or model")
		}
		if hostOnly && v.Source != SourceHost {
			return fail("judgment_publisher_model_mismatch", "a host-attested document carries a model verdict")
		}
		if v.Decision == "reclaim" && (len(v.RemoteEvidence) == 0 || len(v.StateDigest) != 64) {
			return fail("judgment_document_invalid", "reclaim lacks remote evidence or local state binding")
		}
		for _, e := range v.RemoteEvidence {
			if strings.TrimSpace(e) == "" {
				return fail("judgment_document_invalid", "empty remote evidence citation")
			}
		}
	}
	return Probe{Document: d, Answering: true, now: now, lifetime: lifetime}
}

// Expired reports whether one verdict has outlived its own lifetime. A
// document can be fresh while a verdict it carried forward is not.
func (p Probe) Expired(v Verdict) bool {
	judged := p.Document.GeneratedAt
	if v.JudgedAt != "" {
		judged = v.JudgedAt
	}
	at, err := time.Parse(time.RFC3339Nano, judged)
	return err != nil || p.lifetime <= 0 || !p.now.Before(at.Add(p.lifetime))
}

// ExpiresWithin is a scheduling hint only; it cannot extend admission lifetime.
func (p Probe) ExpiresWithin(v Verdict, window time.Duration) bool {
	p.now = p.now.Add(window)
	return p.Expired(v)
}

// CandidateSkipCodes is the closed vocabulary for judgment action skips.
// The generic gate also covers retained, uncertain or unreadable answers.
// Registry conformance checks it in both directions.
func CandidateSkipCodes() []string {
	return []string{"needs_judgment", "judgment_candidate_missing", "judgment_verdict_expired"}
}

func (p Probe) Evaluate(path string) Answer {
	if !p.Answering {
		return Answer{Decision: "indeterminate", Code: p.Code, Reason: p.Reason}
	}
	for _, v := range p.Document.Verdicts {
		if v.Path == path {
			if p.Expired(v) {
				return Answer{Decision: "indeterminate", Code: "judgment_verdict_expired", Reason: "the verdict for this candidate has expired"}
			}
			code := "judgment_retain"
			if v.Decision == "reclaim" {
				code = "judgment_reclaim"
			}
			if v.Decision == "uncertain" {
				code = "judgment_uncertain"
			}
			return Answer{v.Decision, code, v.Reason, v.StateDigest}
		}
	}
	return Answer{Decision: "indeterminate", Code: "judgment_candidate_missing", Reason: "the authority did not evaluate this exact candidate"}
}
func readFile(path string, private bool, limit int64) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	owner, ok := st.Sys().(*syscall.Stat_t)
	if !st.Mode().IsRegular() || st.Size() > limit || (private && (st.Mode() != 0600 || !ok || int(owner.Uid) != os.Geteuid())) {
		return nil, errors.New("unsafe file")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("file exceeds bound")
	}
	return b, err
}

// Policy reads bytes only, rooted in the config checkout; no prose is executable.
func Policy(root, relative string) ([]byte, error) {
	if root == "" || !filepath.IsLocal(relative) {
		return nil, errors.New("policy must be relative to a config checkout")
	}
	// The checkout itself may be reached through a platform alias such as
	// macOS's /var. Check policy traversal below the canonical checkout, rather
	// than treating an alias in its ancestry as a link inside the policy path.
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(canonical, relative)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(canonical, resolved)
	if err != nil || !filepath.IsLocal(rel) || resolved != path {
		return nil, errors.New("policy may not escape checkout or traverse symlinks")
	}
	return readFile(path, false, 256<<10)
}
