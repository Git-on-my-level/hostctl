package judgment

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These characterise where the shipped adapters find their executables and
// which attested identities each contract accepts. Hosts already depend on
// both; a change here moves which documents answer for which classes.

func installTool(t *testing.T, dir, name string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 0\n"), mode); err != nil {
		t.Fatal(err)
	}
}

func isolateLookup(t *testing.T) (home, bin string) {
	t.Helper()
	home, bin = t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	return home, bin
}

func TestLegacyAdapterLookup(t *testing.T) {
	legacy := Contract{}
	for _, tc := range []struct {
		name    string
		install func(home, bin string)
		want    bool
	}{
		{"absent", func(string, string) {}, false},
		{"path", func(home, bin string) { installTool(t, bin, "omp", 0o755) }, true},
		{"bun", func(home, bin string) { installTool(t, filepath.Join(home, ".bun", "bin"), "omp", 0o755) }, true},
		{"local", func(home, bin string) { installTool(t, filepath.Join(home, ".local", "bin"), "omp", 0o755) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, bin := isolateLookup(t)
			tc.install(home, bin)
			if got := legacy.Available(); got != tc.want {
				t.Fatalf("Available = %v, want %v", got, tc.want)
			}
			if got := (Contract{Adapter: AdapterOMP}).Available(); got != tc.want {
				t.Fatalf("explicit omp Available = %v, want %v", got, tc.want)
			}
			if !strings.Contains(legacy.MissingReason(), "omp") {
				t.Fatalf("missing reason does not name the legacy tool: %q", legacy.MissingReason())
			}
		})
	}
}

func TestAgentctlAdapterLookup(t *testing.T) {
	c := Contract{Adapter: AdapterAgentctl, Selector: Selector{Family: "glm-flash"}}
	saved := agentctlBinary
	defer func() { agentctlBinary = saved }()
	for _, tc := range []struct {
		name    string
		install func(home, bin string)
		want    bool
	}{
		{"absent", func(string, string) {}, false},
		{"path", func(home, bin string) { installTool(t, bin, "agentctl", 0o755) }, true},
		{"local", func(home, bin string) { installTool(t, filepath.Join(home, ".local", "bin"), "agentctl", 0o755) }, true},
		{"local_not_executable", func(home, bin string) { installTool(t, filepath.Join(home, ".local", "bin"), "agentctl", 0o644) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, bin := isolateLookup(t)
			tc.install(home, bin)
			agentctlBinary = saved
			if got := c.Available(); got != tc.want {
				t.Fatalf("Available = %v, want %v", got, tc.want)
			}
			if !strings.Contains(c.MissingReason(), "agentctl") {
				t.Fatalf("missing reason does not name agentctl: %q", c.MissingReason())
			}
		})
	}
}

func TestShippedAdapterIdentityAcceptance(t *testing.T) {
	legacy := Contract{}
	family := Contract{Adapter: AdapterAgentctl, Selector: Selector{Family: "glm-flash"}}
	pinned := Contract{Adapter: AdapterAgentctl, Selector: Selector{Model: "m1", Harness: "h1"}}
	for _, tc := range []struct {
		name     string
		contract Contract
		identity Publisher
		want     bool
	}{
		{"legacy_fixed_identity", legacy, legacyPublisher, true},
		{"explicit_omp_fixed_identity", Contract{Adapter: AdapterOMP}, legacyPublisher, true},
		{"legacy_refuses_other_model", legacy, Publisher{Provider: "zai", Model: "other"}, false},
		{"legacy_refuses_agentctl", legacy, Publisher{Provider: "agentctl:h1", Model: "m1"}, false},
		{"family_accepts_any_resolution", family, Publisher{Provider: "agentctl:h9", Model: "m9"}, true},
		{"family_refuses_legacy", family, legacyPublisher, false},
		{"family_refuses_empty_harness", family, Publisher{Provider: "agentctl:", Model: "m9"}, false},
		{"pinned_accepts_match", pinned, Publisher{Provider: "agentctl:h1", Model: "m1"}, true},
		{"pinned_refuses_harness", pinned, Publisher{Provider: "agentctl:h2", Model: "m1"}, false},
		{"pinned_refuses_model", pinned, Publisher{Provider: "agentctl:h1", Model: "m2"}, false},
		{"host_identity_is_not_a_model", family, HostPublisher, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.contract.Accepts(tc.identity); got != tc.want {
				t.Fatalf("Accepts(%+v) = %v, want %v", tc.identity, got, tc.want)
			}
		})
	}
}
