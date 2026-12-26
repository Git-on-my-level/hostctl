// Package claims reads the claims-v1 documents that answer SPEC §11.3's
// active-claim predicate.
//
// The integration surface is deliberately a published file and nothing else.
// A prescription names an authority by id and a literal path; hostctl ships
// this reader. It MUST NOT name, discover, or invoke a tool, so a host that has
// never heard of any particular agent supervisor reports the authority
// unavailable and carries on.
//
// Every verdict other than Passed means the gate did not pass. That asymmetry
// is the point: a claim authority that is not answering is exactly the moment a
// cleanup tool is most likely to delete live work, and a claim-marker file
// cannot distinguish "no claim" from "nobody wrote anything". A document
// carrying its own freshness can.
//
// The document is read once per class evaluation, not once per candidate.
// Gating is candidate-atomic (SPEC §6): a run must not be able to see one
// document for the first candidate and a different one for the last.
package claims

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

// Verdict is one candidate's active-claim outcome.
type Verdict string

const (
	// Passed means the authority answered, speaks for this candidate, and
	// holds no claim overlapping it.
	Passed Verdict = "passed"
	// Claimed means the authority holds a claim at, above, or below the
	// candidate. The gate did not pass, and this is a definite answer: the
	// class is working, not saturated.
	Claimed Verdict = "claimed"
	// Indeterminate means the authority did not answer for this candidate:
	// the document is missing, unreadable, malformed, mis-attributed, stale,
	// or does not declare coverage of the candidate's location. The gate did
	// not pass.
	Indeterminate Verdict = "indeterminate"
)

// Protocol is the only document schema this reader accepts.
const Protocol = "claims-v1"

// The registered codes for every way an authority can fail to answer. Each is
// a distinct remediation, so they are distinct codes: "start the authority",
// "fix the permissions", "fix the writer", "fix whichever of the two names is
// wrong", and "the refresh loop or the clock stopped" are five different
// instructions to five different people.
const (
	CodeAbsent            = "active_claim_document_absent"
	CodeUnreadable        = "active_claim_document_unreadable"
	CodeMalformed         = "active_claim_document_malformed"
	CodeAuthorityMismatch = "active_claim_authority_mismatch"
	CodeStale             = "active_claim_document_stale"
)

const (
	// MaxTTLSeconds bounds what an authority may claim about its own
	// freshness. The protocol requires a synchronous rewrite when work starts
	// or stops and treats the TTL as a backstop; a document declaring a day of
	// validity has converted the backstop into the mechanism and is
	// indistinguishable from an authority that died an hour ago. An hour is
	// generous for a backstop tick and short enough that "fresh" still means
	// "answering".
	MaxTTLSeconds = 3600
	// MaxClockSkew is the future-dating tolerance, matching the plan
	// artifact's. A document generated meaningfully in the future has not
	// proved its freshness; it has proved that two clocks disagree.
	MaxClockSkew = 300 * time.Second
)

// Document is a claims-v1 document as published by an authority.
type Document struct {
	Protocol      string        `json:"protocol"`
	AuthorityID   string        `json:"authority_id"`
	GeneratedAt   string        `json:"generated_at"`
	TTLSeconds    int64         `json:"ttl_seconds"`
	CoverageRoots []string      `json:"coverage_roots"`
	Claims        []Claim       `json:"claims"`
	Coordination  *Coordination `json:"coordination,omitempty"`
}

// Claim is one location the authority currently considers held by
// non-terminal work.
type Claim struct {
	Path   string `json:"path"`
	Holder string `json:"holder"`
	State  string `json:"state"`
}

// Answer is the result of asking one authority about one candidate. Reason is
// always populated, because a gate that did not pass must be able to say why in
// the same terms an operator reads in doctor.
type Answer struct {
	Verdict     Verdict
	Reason      string
	AuthorityID string
	Holder      string
	// Code names the probe failure when the authority is not answering at all.
	// It is empty for Passed, for Claimed, and for the one per-candidate
	// indeterminacy that is not a probe failure: an uncovered location.
	Code string
	// FreshFor is how long the document remains valid at the time it was read.
	FreshFor time.Duration
}

// Probe is one authority asked once. It carries either a trusted document or
// the single reason no document could be trusted, and it answers per-candidate
// questions from that fixed state.
type Probe struct {
	// Path and ExpectedAuthority are what the prescription named.
	Path              string
	ExpectedAuthority string
	// Answering reports whether a trusted, fresh document was obtained. When
	// it is false, every candidate is Indeterminate for the same reason.
	Answering bool
	Code      string
	Reason    string
	Details   map[string]any
	Document  Document
	// GeneratedAt, ExpiresAt and FreshFor are zero unless Answering.
	GeneratedAt time.Time
	ExpiresAt   time.Time
	FreshFor    time.Duration
	// ObservedAt is the instant the probe was taken, which is also the instant
	// every candidate verdict is computed against.
	ObservedAt time.Time
}

// Ask reads and validates one authority's document once. Every failure is
// fail-closed and carries its own code and populated details: a caller must be
// able to tell an absent authority from a broken one without re-deriving it
// from a sentence.
func Ask(path, authorityID string, now time.Time) Probe {
	probe := Probe{Path: path, ExpectedAuthority: authorityID, ObservedAt: now}
	base := map[string]any{"document": path, "authority_id": authorityID}
	fail := func(code, reason string, extra map[string]any) Probe {
		details := map[string]any{}
		for key, value := range base {
			details[key] = value
		}
		for key, value := range extra {
			details[key] = value
		}
		probe.Code, probe.Reason, probe.Details = code, reason, details
		return probe
	}

	data, err := readDocument(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fail(CodeAbsent, "no claims document exists at the prescribed path, so no authority is answering", map[string]any{"error": err.Error()})
		}
		return fail(CodeUnreadable, "the claims document exists but could not be read", map[string]any{"error": err.Error()})
	}
	document, defect := decode(data)
	if defect != "" {
		return fail(CodeMalformed, "the claims document does not conform to "+Protocol, map[string]any{"defect": defect})
	}
	if document.AuthorityID != authorityID {
		return fail(CodeAuthorityMismatch, "the claims document is published by a different authority than the prescription names", map[string]any{"document_authority_id": document.AuthorityID})
	}
	generated, err := time.Parse(time.RFC3339, document.GeneratedAt)
	if err != nil {
		return fail(CodeMalformed, "the claims document does not conform to "+Protocol, map[string]any{"defect": "generated_at is not an RFC 3339 timestamp: " + document.GeneratedAt})
	}
	generated = generated.UTC()
	expires := generated.Add(time.Duration(document.TTLSeconds) * time.Second)
	freshness := map[string]any{
		"generated_at": generated.Format(time.RFC3339),
		"ttl_seconds":  document.TTLSeconds,
		"expires_at":   expires.Format(time.RFC3339),
		"observed_at":  now.UTC().Format(time.RFC3339),
	}
	if skew := generated.Sub(now); skew > MaxClockSkew {
		freshness["skew_seconds"] = int64(skew.Seconds())
		freshness["max_skew_seconds"] = int64(MaxClockSkew.Seconds())
		return fail(CodeStale, "the claims document is dated further in the future than clock skew allows, so its freshness is not evidence of anything", freshness)
	}
	if !now.Before(expires) {
		freshness["stale_by_seconds"] = int64(now.Sub(expires).Seconds())
		return fail(CodeStale, "the claims document expired, so the authority has stopped answering", freshness)
	}

	probe.Answering, probe.Document = true, document
	probe.GeneratedAt, probe.ExpiresAt, probe.FreshFor = generated, expires, expires.Sub(now)
	probe.Reason = "the authority published a fresh claims-v1 document"
	return probe
}

// decode validates every shape that would otherwise become a silent "no claim".
// It returns a defect sentence rather than an error so the caller can put it in
// details under one code.
func decode(data []byte) (Document, string) {
	var document Document
	if err := strictjson.Decode(data, &document); err != nil {
		return document, "not valid JSON: " + err.Error()
	}
	if document.Protocol != Protocol {
		return document, fmt.Sprintf("declares protocol %q, want %q", document.Protocol, Protocol)
	}
	if strings.TrimSpace(document.AuthorityID) == "" {
		return document, "names no authority"
	}
	if document.TTLSeconds <= 0 {
		return document, fmt.Sprintf("declares ttl_seconds %d; a document with no positive lifetime can never be fresh", document.TTLSeconds)
	}
	if document.TTLSeconds > MaxTTLSeconds {
		return document, fmt.Sprintf("declares ttl_seconds %d, above the %d-second protocol maximum; a TTL that long makes a dead authority indistinguishable from a live one", document.TTLSeconds, MaxTTLSeconds)
	}
	if strings.TrimSpace(document.GeneratedAt) == "" {
		return document, "omits generated_at"
	}
	if document.CoverageRoots == nil {
		return document, "omits coverage_roots; an absent list cannot be told from an empty one, and an authority that speaks for nothing must say so"
	}
	for index, root := range document.CoverageRoots {
		if !filepath.IsAbs(root) {
			return document, fmt.Sprintf("coverage_roots[%d] %q is not absolute", index, root)
		}
	}
	if document.Claims == nil {
		return document, "omits claims; an omitted list is not an empty one"
	}
	for index, claim := range document.Claims {
		if !filepath.IsAbs(claim.Path) {
			return document, fmt.Sprintf("claims[%d] path %q is not absolute", index, claim.Path)
		}
		if strings.TrimSpace(claim.Holder) == "" {
			return document, fmt.Sprintf("claims[%d] names no holder; a claim nobody holds cannot be chased down", index)
		}
	}
	return document, ""
}

// Evaluate answers the active-claim question for one candidate against the
// single document this probe read.
//
// It never returns Passed on a probe that is not answering, and never on a
// candidate whose location the authority does not declare coverage of: the
// authority did not answer that question, and treating silence as permission is
// the failure this predicate exists to prevent.
func (p Probe) Evaluate(candidate string) Answer {
	answer := Answer{AuthorityID: p.ExpectedAuthority, FreshFor: p.FreshFor}
	if !p.Answering {
		answer.Verdict, answer.Reason, answer.Code = Indeterminate, p.Reason, p.Code
		return answer
	}
	answer.AuthorityID = p.Document.AuthorityID

	candidate = filepath.Clean(candidate)
	covered := false
	for _, root := range p.Document.CoverageRoots {
		if contains(filepath.Clean(root), candidate) {
			covered = true
			break
		}
	}
	if !covered {
		answer.Verdict = Indeterminate
		answer.Reason = "the authority does not declare coverage of this candidate's location, so it did not answer for it"
		return answer
	}

	// A claim at or below the candidate blocks it, because removing the
	// candidate would remove the claimed work. A claim at or above it blocks it
	// too: an authority holding a parent is holding this.
	for _, claim := range p.Document.Claims {
		claimed := filepath.Clean(claim.Path)
		if contains(claimed, candidate) || contains(candidate, claimed) {
			answer.Verdict, answer.Holder = Claimed, claim.Holder
			answer.Reason = fmt.Sprintf("%s is claimed by %s (state %s)", claimed, claim.Holder, claim.State)
			return answer
		}
	}
	answer.Verdict = Passed
	answer.Reason = "the authority answered, covers this location, and holds no overlapping claim"
	return answer
}

// contains reports whether descendant is ancestor itself or lies beneath it.
// String prefixes alone would make /a/bc look like a child of /a/b.
func contains(ancestor, descendant string) bool {
	if ancestor == descendant {
		return true
	}
	return strings.HasPrefix(descendant, strings.TrimSuffix(ancestor, string(filepath.Separator))+string(filepath.Separator))
}

// Observation-only documents can answer candidate-specific admission. Optional
// coordination attests a stronger writer protocol; see VerifyCoordination.
func readDocument(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !ok || int(owner.Uid) != os.Geteuid() || info.Size() > localstate.MaxBytes {
		return nil, errors.New("claims document is not an owned mode-0600 bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, localstate.MaxBytes+1))
	if len(data) > localstate.MaxBytes {
		return nil, errors.New("claims document exceeds 4 MiB")
	}
	return data, err
}
