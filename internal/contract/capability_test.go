package contract

import (
	"strings"
	"testing"
	"time"
)

func validCapabilities(now time.Time) CapabilitySet {
	set := CapabilitySet{}
	for name, keys := range StorageBaselines {
		constraints := map[string]Constraint{}
		for _, key := range keys {
			evidence := "fixture-direct-v1"
			constraints[key] = Constraint{Value: true, Basis: "probe", Evidence: &evidence, EvidenceKind: "direct"}
		}
		set[name] = Capability{Status: "supported", Executable: true, Constraints: constraints, ProbedAt: now.Add(-time.Second).Format(time.RFC3339), ValidUntil: now.Add(time.Minute).Format(time.RFC3339), ProbeState: "complete"}
	}
	return set
}

func TestCapabilityAssuranceRejections(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		edit func(CapabilitySet)
		want string
	}{
		{"omitted baseline assurance", func(set CapabilitySet) {
			c := set["free_space"]
			delete(c.Constraints, "shared_free_pool")
			set["free_space"] = c
		}, "omits baseline assurance"},
		{"inferred evidence labelled probed", func(set CapabilitySet) {
			c := set["free_space"]
			v := c.Constraints["shared_free_pool"]
			v.EvidenceKind = "inferred"
			c.Constraints["shared_free_pool"] = v
			set["free_space"] = c
		}, "labels inferred evidence as probed"},
		{"expired evidence", func(set CapabilitySet) {
			c := set["free_space"]
			c.ProbedAt = now.Add(-time.Minute).Format(time.RFC3339)
			c.ValidUntil = now.Add(-time.Second).Format(time.RFC3339)
			set["free_space"] = c
		}, "expired evidence"},
		{"supported after timeout", func(set CapabilitySet) { c := set["free_space"]; c.ProbeState = "timeout"; set["free_space"] = c }, "supported after probe timeout"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			set := validCapabilities(now)
			test.edit(set)
			err := ValidateCapabilities(set, StorageBaselines, now)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestRequirementNeedsStrongBasisAndExactValue(t *testing.T) {
	now := time.Now().UTC()
	set := validCapabilities(now)
	c := set["free_space"]
	value := c.Constraints["shared_free_pool"]
	value.Value = true
	c.Constraints["shared_free_pool"] = value
	set["free_space"] = c
	matched, err := MatchRequirement(set, "free_space.shared_free_pool=true")
	if err != nil || !matched.Matched {
		t.Fatalf("matched=%v err=%v", matched, err)
	}
	value.Basis = "inferred"
	c.Constraints["shared_free_pool"] = value
	set["free_space"] = c
	unmatched, err := MatchRequirement(set, "free_space.shared_free_pool=true")
	if err != nil || unmatched.Matched {
		t.Fatalf("unmatched=%v err=%v", unmatched, err)
	}
}
