package config

import (
	"testing"
)

func TestClaimsPublisherDefaultsAndPathRules(t *testing.T) {
	p := ClaimsPublisher{Document: "/state/claims.json", CoverageRoots: []string{"/w"}}
	if p.Refresh() != 60 || p.TTL() != 180 || p.Linger() != 600 {
		t.Fatalf("defaults: %d %d %d", p.Refresh(), p.TTL(), p.Linger())
	}
	refresh := 300
	p.RefreshSeconds = &refresh
	if p.TTL() != 900 {
		t.Fatalf("ttl follows refresh: %d", p.TTL())
	}
	for name, mutate := range map[string]func(*ClaimsPublisher){
		"relative document":      func(p *ClaimsPublisher) { p.Document = "claims.json" },
		"non-canonical document": func(p *ClaimsPublisher) { p.Document = "/state/../claims.json" },
		"filesystem root":        func(p *ClaimsPublisher) { p.CoverageRoots = []string{"/"} },
		"trailing slash root":    func(p *ClaimsPublisher) { p.CoverageRoots = []string{"/w/"} },
		"duplicate roots":        func(p *ClaimsPublisher) { p.CoverageRoots = []string{"/w", "/w"} },
	} {
		candidate := ClaimsPublisher{Document: "/state/claims.json", CoverageRoots: []string{"/w"}}
		mutate(&candidate)
		var codes []string
		validateClaimsPublisher(&Storage{ClaimsPublisher: &candidate}, func(failed bool, code, _, _ string, _ any) {
			if failed {
				codes = append(codes, code)
			}
		})
		if len(codes) == 0 {
			t.Fatalf("%s accepted", name)
		}
	}
	var codes []string
	validateClaimsPublisher(&Storage{ClaimsPublisher: &ClaimsPublisher{Document: "/state/claims.json", CoverageRoots: []string{"/w"}}}, func(failed bool, code, _, _ string, _ any) {
		if failed {
			codes = append(codes, code)
		}
	})
	if len(codes) != 0 {
		t.Fatalf("minimal publisher refused: %v", codes)
	}
}
