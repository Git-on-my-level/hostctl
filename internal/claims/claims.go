// Package claims reads the claims-v1 documents that answer SPEC §11.3's
// active-claim predicate.
//
// The integration surface is deliberately a published file and nothing else.
// A prescription names an authority by id and a literal path; hostctl ships
// this reader. It MUST NOT name, discover, or invoke a tool, so a host that has
// never heard of any particular agent supervisor reports the capability
// unavailable and carries on.
//
// Every verdict other than Passed means the gate did not pass. That asymmetry
// is the point: a claim authority that is not answering is exactly the moment a
// cleanup tool is most likely to delete live work, and a claim-marker file
// cannot distinguish "no claim" from "nobody wrote anything". A document
// carrying its own freshness can.
package claims

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Verdict is one candidate's active-claim outcome.
type Verdict string

const (
	// Passed means the authority answered, speaks for this candidate, and
	// holds no claim overlapping it.
	Passed Verdict = "passed"
	// Claimed means the authority holds a claim at, above, or below the
	// candidate. The gate did not pass.
	Claimed Verdict = "claimed"
	// Indeterminate means the authority did not answer for this candidate:
	// the document is missing, unreadable, malformed, stale, or does not
	// declare coverage of the candidate's location. The gate did not pass.
	Indeterminate Verdict = "indeterminate"
)

// Protocol is the only document schema this reader accepts.
const Protocol = "claims-v1"

// Document is a claims-v1 document as published by an authority.
type Document struct {
	Protocol      string   `json:"protocol"`
	AuthorityID   string   `json:"authority_id"`
	GeneratedAt   string   `json:"generated_at"`
	TTLSeconds    int64    `json:"ttl_seconds"`
	CoverageRoots []string `json:"coverage_roots"`
	Claims        []Claim  `json:"claims"`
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
	// FreshFor is how long the document remains valid at the time it was read.
	// Negative means it was already stale, which is Indeterminate.
	FreshFor time.Duration
}

// Read loads a claims-v1 document. A caller that wants per-candidate verdicts
// calls Evaluate with the result; separating them keeps one document read per
// run rather than one per candidate, while leaving the freshness check where
// the answer is produced.
func Read(path string) (Document, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Document{}, fmt.Errorf("claims document %s does not exist: %w", path, err)
		}
		return Document{}, fmt.Errorf("read claims document %s: %w", path, err)
	}
	var document Document
	if err := json.Unmarshal(data, &document); err != nil {
		return Document{}, fmt.Errorf("claims document %s is not valid JSON: %w", path, err)
	}
	if document.Protocol != Protocol {
		return Document{}, fmt.Errorf("claims document %s declares protocol %q, want %q", path, document.Protocol, Protocol)
	}
	if strings.TrimSpace(document.AuthorityID) == "" {
		return Document{}, fmt.Errorf("claims document %s names no authority", path)
	}
	if document.TTLSeconds <= 0 {
		return Document{}, fmt.Errorf("claims document %s declares ttl_seconds %d; a document with no positive lifetime can never be fresh", path, document.TTLSeconds)
	}
	if _, err := time.Parse(time.RFC3339, document.GeneratedAt); err != nil {
		return Document{}, fmt.Errorf("claims document %s has unparseable generated_at %q: %w", path, document.GeneratedAt, err)
	}
	if document.CoverageRoots == nil {
		return Document{}, fmt.Errorf("claims document %s omits coverage_roots; an absent list cannot be told from an empty one, and an authority that speaks for nothing must say so", path)
	}
	for index, root := range document.CoverageRoots {
		if !filepath.IsAbs(root) {
			return Document{}, fmt.Errorf("claims document %s coverage_roots[%d] %q is not absolute", path, index, root)
		}
	}
	if document.Claims == nil {
		return Document{}, fmt.Errorf("claims document %s omits claims; an omitted list is not an empty one", path)
	}
	for index, claim := range document.Claims {
		if !filepath.IsAbs(claim.Path) {
			return Document{}, fmt.Errorf("claims document %s claims[%d] path %q is not absolute", path, index, claim.Path)
		}
	}
	return document, nil
}

// Evaluate answers the active-claim question for one candidate.
//
// It never returns Passed on a document it could not fully trust. An expired
// document, or one whose authority does not declare coverage of the candidate,
// is Indeterminate rather than "no claim": the authority did not answer this
// question, and treating silence as permission is the failure this predicate
// exists to prevent.
func Evaluate(document Document, candidate string, now time.Time) Answer {
	answer := Answer{AuthorityID: document.AuthorityID}
	generated, err := time.Parse(time.RFC3339, document.GeneratedAt)
	if err != nil {
		answer.Verdict, answer.Reason = Indeterminate, "claims document generated_at is unparseable"
		return answer
	}
	expiry := generated.Add(time.Duration(document.TTLSeconds) * time.Second)
	answer.FreshFor = expiry.Sub(now)
	if !now.Before(expiry) {
		answer.Verdict = Indeterminate
		answer.Reason = fmt.Sprintf("claims document expired at %s; the authority is not answering", expiry.UTC().Format(time.RFC3339))
		return answer
	}

	candidate = filepath.Clean(candidate)
	covered := false
	for _, root := range document.CoverageRoots {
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
	for _, claim := range document.Claims {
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
