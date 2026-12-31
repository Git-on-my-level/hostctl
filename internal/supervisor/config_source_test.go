package supervisor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestConfigSourceDerivedArgvIsEnrolledUpdateOnly(t *testing.T) {
	paths := Paths{Home: "/home/alice", Binary: "/opt/hostctl/bin/hostctl"}
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			artifacts, err := DeriveConfigSource(New(goos, &fakeRunner{}), paths)
			if err != nil {
				t.Fatal(err)
			}
			if len(artifacts) == 0 {
				t.Fatal("no artifacts")
			}
			joined := ""
			for _, artifact := range artifacts {
				if !strings.Contains(artifact.Content, Marker) {
					t.Fatalf("missing ownership marker: %s", artifact.Name)
				}
				joined += artifact.Content
			}
			if !strings.Contains(joined, "config") || !strings.Contains(joined, "source") || !strings.Contains(joined, "update") {
				t.Fatalf("derived argv missing config source update:\n%s", joined)
			}
			for _, forbidden := range []string{"storage auto", "source init", "--remote", "--ref", "--config", "latest"} {
				if strings.Contains(joined, forbidden) {
					t.Fatalf("derived unit contains %q:\n%s", forbidden, joined)
				}
			}
			if !strings.Contains(joined, strconv.Itoa(ConfigSourceTimeoutSeconds)) {
				t.Fatal("derived unit omitted the finite timeout")
			}
			if strings.Contains(joined, "dev.hostctl.storage-auto") || strings.Contains(joined, "hostctl-storage-auto") {
				t.Fatal("config-source unit reused the storage-auto identity")
			}
		})
	}
}

func TestConfigSourceScheduleDoesNotChangeStorageDerivation(t *testing.T) {
	spec, paths := fixture()
	storage, err := New("darwin", &fakeRunner{}).Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	source, err := DeriveConfigSource(New("darwin", &fakeRunner{}), paths)
	if err != nil {
		t.Fatal(err)
	}
	if storage[0].Name == source[0].Name || storage[0].Path == source[0].Path {
		t.Fatal("config-source unit collided with storage-auto identity")
	}
}

func TestConfigSourcePlanRefusesCutoverAndBindsEmptyIncumbent(t *testing.T) {
	paths := Paths{Home: "/home/alice", Binary: "/opt/hostctl/bin/hostctl"}
	adapter := New("linux", &fakeRunner{})
	if _, err := BuildConfigSourcePlan("cutover", adapter, paths); err == nil {
		t.Fatal("cutover was accepted")
	}
	plan, err := BuildConfigSourcePlan("install", adapter, paths)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Incumbent.Unit != "" || plan.Incumbent.Path != "" {
		t.Fatalf("plan carried an incumbent: %+v", plan.Incumbent)
	}
	data, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodePlan(data)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Digest != plan.Digest {
		t.Fatal("round-trip digest changed")
	}
}

func TestConfigSourceDisableTargetsDerivedUnitNotStorageAuto(t *testing.T) {
	home := t.TempDir()
	paths := Paths{Home: home, Binary: "/bin/hostctl"}
	r := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{}}
	adapter := New("darwin", r)
	artifacts, err := DeriveConfigSource(adapter, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(artifacts[0].Path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifacts[0].Path, []byte(artifacts[0].Content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := adapter.Apply("disable", config.Supervisor{}, paths, artifacts); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(r.calls, "\n")
	if !strings.Contains(joined, ConfigSourceLabel) {
		t.Fatalf("disable did not target the config-source unit: %v", r.calls)
	}
	if strings.Contains(joined, "storage-auto") {
		t.Fatalf("disable targeted storage-auto: %v", r.calls)
	}
}

func TestConfigSourceEnableSkipsIncumbentGate(t *testing.T) {
	home := t.TempDir()
	paths := Paths{Home: home, Binary: "/bin/hostctl"}
	r := newLaunchdSim()
	adapter := New("darwin", r)
	artifacts, err := DeriveConfigSource(adapter, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "Library/Logs/hostctl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := adapter.Apply("install", config.Supervisor{}, paths, artifacts); err != nil {
		t.Fatal(err)
	}
	outcomes, err := ApplyReport(adapter, "enable", config.Supervisor{}, paths, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 1 || outcomes[0].Unit != ConfigSourceLabel || outcomes[0].Outcome != UnitBootstrapped {
		t.Fatalf("outcomes=%+v", outcomes)
	}
	for _, call := range r.calls {
		if strings.Contains(call, "launchctl print") && !strings.Contains(call, ConfigSourceLabel) {
			t.Fatalf("enable consulted an incumbent: %v", r.calls)
		}
	}
}
