package supervisor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

// TestUnattendedExamplesDeriveInstallPlans holds docs/examples/storage-unattended
// and storage-unattended-all to what their READMEs promise: on each platform, supervisor plan --operation
// install derives the maintenance unit and the claims publisher unit, names no
// incumbent, and the plan survives its own digest check. The adapter is
// composed as the app composes it for a prescription with a schedule and a
// claims_publisher.
func TestUnattendedExamplesDeriveInstallPlans(t *testing.T) {
	want := map[string][]string{
		"darwin": {"dev.hostctl.storage-auto", "dev.hostctl.storage-claims"},
		"linux":  {"hostctl-storage-auto.service", "hostctl-storage-auto.timer", "hostctl-storage-claims.service", "hostctl-storage-claims.timer"},
	}
	for _, example := range []string{"storage-unattended", "storage-unattended-all"} {
		for _, goos := range []string{"darwin", "linux"} {
			t.Run(example+"/"+goos, func(t *testing.T) {
				data, err := os.ReadFile(filepath.Join("..", "..", "docs", "examples", example, goos, "storage", "ephemeral.json"))
				if err != nil {
					t.Fatal(err)
				}
				if diagnostics := config.ValidateStorageDocument(data); len(diagnostics) != 0 {
					t.Fatalf("example does not validate: %+v", diagnostics)
				}
				var storage config.Storage
				if err := json.Unmarshal(data, &storage); err != nil {
					t.Fatal(err)
				}
				if storage.Supervisor == nil || storage.ClaimsPublisher == nil {
					t.Fatal("example must prescribe a supervisor schedule and the claims publisher")
				}
				home := "/home/example"
				if goos == "darwin" {
					home = "/Users/example"
				}
				paths := Paths{Home: home, Binary: home + "/.local/bin/hostctl", Config: home + "/hostctl-host"}
				raw := New(goos, &fakeRunner{})
				adapter := WithClaimsPublisher(raw, raw, storage.ClaimsPublisher.Refresh())
				plan, err := BuildPlan("install", adapter, *storage.Supervisor, paths)
				if err != nil {
					t.Fatalf("install plan: %v", err)
				}
				if plan.Incumbent != (config.PreviousAuthority{}) {
					t.Fatalf("plan names an incumbent: %+v", plan.Incumbent)
				}
				var names []string
				for _, artifact := range plan.Artifacts {
					names = append(names, artifact.Name)
					if !strings.HasPrefix(artifact.Path, home+"/") {
						t.Errorf("artifact %s outside the account: %s", artifact.Name, artifact.Path)
					}
				}
				sort.Strings(names)
				if strings.Join(names, ",") != strings.Join(want[goos], ",") {
					t.Fatalf("derived units %v, want %v", names, want[goos])
				}
				encoded, err := json.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := DecodePlan(encoded); err != nil {
					t.Fatalf("derived plan fails its own digest check: %v", err)
				}
				for _, op := range []string{"cutover", "reverse"} {
					if _, err := BuildPlan(op, adapter, *storage.Supervisor, paths); err == nil {
						t.Fatalf("%s planned for a host with no previous scheduler", op)
					}
				}
			})
		}
	}
}
