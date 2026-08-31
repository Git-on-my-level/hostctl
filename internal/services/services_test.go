package services

import (
	"testing"

	"hostctl/internal/contract"
)

func TestSupervisorStateBoundaryDoesNotImplyWorkloadEffects(t *testing.T) {
	constraints := WithSupervisorStateBoundary(map[string]contract.Constraint{
		"attribute_source": Implementation("fixture", "fixture@1"),
	})
	if got := constraints["attribute_source"].Value; got != "fixture" {
		t.Fatalf("attribute_source=%v", got)
	}
	if got := constraints["observation_scope"].Value; got != "native_supervisor_state_only" {
		t.Fatalf("observation_scope=%v", got)
	}
	for _, name := range []string{"workload_readiness_verified", "external_effect_verified"} {
		constraint, ok := constraints[name]
		if !ok || constraint.Value != false || constraint.Basis != "implementation" {
			t.Fatalf("%s=%#v", name, constraint)
		}
	}
}
