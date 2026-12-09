package config

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// ProcessClaimsAuthorityID is the fixed authority id the built-in publisher
// writes. It mirrors claims.ProcessAuthorityID; config cannot import claims.
const ProcessClaimsAuthorityID = "hostctl-processes"

// ClaimsPublisher prescribes hostctl's built-in process-observation claims
// publisher. It names data only: where to publish and which locations the
// observer speaks for. The schedule is derived from RefreshMinutes.
type ClaimsPublisher struct {
	Document       string   `json:"document"`
	CoverageRoots  []string `json:"coverage_roots"`
	RefreshMinutes *int     `json:"refresh_minutes,omitempty"`
	TTLSeconds     *int     `json:"ttl_seconds,omitempty"`
	LingerSeconds  *int     `json:"linger_seconds,omitempty"`
}

const (
	defaultClaimsRefreshMinutes = 1
	defaultClaimsLingerSeconds  = 600
)

// Refresh is the derived unit's interval in minutes. Whole minutes, because
// the derived unit shares the supervisor's minute-granular schedule.
func (p ClaimsPublisher) Refresh() int {
	if p.RefreshMinutes != nil {
		return *p.RefreshMinutes
	}
	return defaultClaimsRefreshMinutes
}

// TTL is the published ttl_seconds; by default three refresh intervals, so
// one missed tick does not expire the document.
func (p ClaimsPublisher) TTL() int {
	if p.TTLSeconds != nil {
		return *p.TTLSeconds
	}
	return 3 * 60 * p.Refresh()
}

// Linger is how long a path stays claimed after its last process left.
func (p ClaimsPublisher) Linger() int {
	if p.LingerSeconds != nil {
		return *p.LingerSeconds
	}
	return defaultClaimsLingerSeconds
}

func canonicalAbsolute(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path
}

func pathWithin(root, path string) bool {
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}

// validateClaimsPublisher checks the publisher and the classes that read its
// document. A class naming the publisher's document under another authority,
// or the publisher's authority at another document, or a root the publisher
// does not cover, would be permanently indeterminate; lint says so instead.
func validateClaimsPublisher(s *Storage, check func(bool, string, string, string, any)) {
	p := s.ClaimsPublisher
	if p == nil {
		return
	}
	const base = "/claims_publisher"
	check(!canonicalAbsolute(p.Document), "config_value_invalid", "claims publisher document must be a canonical absolute path", base+"/document", p.Document)
	check(len(p.CoverageRoots) == 0, "config_value_required", "claims publisher coverage_roots must be a non-empty array", base+"/coverage_roots", nil)
	check(hasDuplicates(p.CoverageRoots), "config_value_invalid", "claims publisher coverage_roots entries must be unique", base+"/coverage_roots", nil)
	for i, root := range p.CoverageRoots {
		check(!canonicalAbsolute(root) || root == "/", "config_value_invalid", "claims publisher coverage roots must be canonical absolute paths other than /", fmt.Sprintf("%s/coverage_roots/%d", base, i), root)
	}
	refresh, ttl, linger := p.Refresh(), p.TTL(), p.Linger()
	check(refresh < 1 || refresh > 15, "config_value_out_of_range", "claims publisher refresh_minutes must be between 1 and 15", base+"/refresh_minutes", refresh)
	check(ttl < 2*60*refresh || ttl > 3600, "config_value_out_of_range", "claims publisher ttl_seconds must be at least two refresh intervals and at most 3600", base+"/ttl_seconds", ttl)
	check(linger < 0 || linger > 86400, "config_value_out_of_range", "claims publisher linger_seconds must be between 0 and 86400", base+"/linger_seconds", linger)

	names := make([]string, 0, len(s.Classes))
	for name := range s.Classes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		class := s.Classes[name]
		claim := class.ActiveClaim
		if claim == nil {
			continue
		}
		path := joinPointer("/classes", name) + "/active_claim"
		ours := claim.Document == p.Document
		check(ours && claim.AuthorityID != ProcessClaimsAuthorityID, "config_claims_publisher_mismatch", fmt.Sprintf("class %s reads the built-in publisher's document, which is always published by authority %s", name, ProcessClaimsAuthorityID), path+"/authority_id", claim.AuthorityID)
		check(!ours && claim.AuthorityID == ProcessClaimsAuthorityID, "config_claims_publisher_mismatch", fmt.Sprintf("class %s names authority %s at a document the built-in publisher does not write", name, ProcessClaimsAuthorityID), path+"/document", claim.Document)
		if !ours {
			continue
		}
		for i, root := range class.Roots {
			covered := false
			for _, coverage := range p.CoverageRoots {
				covered = covered || pathWithin(coverage, root.Path)
			}
			check(!covered, "config_claims_publisher_coverage_gap", fmt.Sprintf("class %s root is outside every claims publisher coverage root, so its candidates could never pass the claim gate", name), fmt.Sprintf("%s/roots/%d/path", joinPointer("/classes", name), i), root.Path)
		}
	}
}

// checkClaimsPublisherShape is the raw-document half: required members,
// unknown members and integer types, before the typed decode.
func checkClaimsPublisherShape(c *diagnosticCollector, top map[string]any) {
	raw, exists := top["claims_publisher"]
	if !exists {
		return
	}
	object, ok := raw.(map[string]any)
	if !ok {
		c.add("config_type_invalid", "claims_publisher must be an object", "/claims_publisher", safeValue(raw))
		return
	}
	requireKeys(c, object, "/claims_publisher", "document", "coverage_roots")
	rejectUnknown(c, object, "/claims_publisher", "document", "coverage_roots", "refresh_minutes", "ttl_seconds", "linger_seconds")
	checkIntegers(c, object, "/claims_publisher", "refresh_minutes", "ttl_seconds", "linger_seconds")
	for _, key := range []string{"refresh_minutes", "ttl_seconds", "linger_seconds"} {
		if value, present := object[key]; present && value == nil {
			c.add("config_type_invalid", key+" must be an integer", joinPointer("/claims_publisher", key), nil)
		}
	}
}
