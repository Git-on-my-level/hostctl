package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/schema"
)

// ownerShapes mirrors, with roles instead of real hosts and paths, the
// judgment and recovery-review prescriptions a real fleet has run: a judged
// class that omits publisher (the legacy adapter), one that names the agent
// supervisor with a family selector, and one that adds a retained-recovery
// review through the shipped anx reader. Generalising judgment and review
// authorities must leave each of them accepted by both the Go validator and
// the bundled schema, and decoded to exactly the same structure, because the
// decoded structure feeds class digests and plan bindings.
var ownerShapes = []string{
	"legacy-default-publisher",
	"agentctl-family-publisher",
	"agentctl-with-recovery-review",
}

// Set HOSTCTL_UPDATE_OWNER_SHAPES=1 only when a reviewed change is meant to
// move these encodings; doing so changes behaviour for existing prescriptions.
func TestOwnerPrescriptionShapesArePinned(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range ownerShapes {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "owner-shapes", name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			if diagnostics := goVerdict(data); len(diagnostics) != 0 {
				t.Fatalf("Go validator refused an owner shape: %v", diagnostics)
			}
			if errs := validator.ValidateJSON(storageConfigSchemaID, data); len(errs) != 0 {
				t.Fatalf("bundled schema refused an owner shape: %v", errs)
			}
			storage, diagnostics := decodeStorage(data)
			if len(diagnostics) != 0 {
				t.Fatal(diagnostics)
			}
			encoded, err := json.MarshalIndent(storage, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			encoded = append(encoded, '\n')
			golden := filepath.Join("testdata", "owner-shapes", name+".decoded.golden")
			if os.Getenv("HOSTCTL_UPDATE_OWNER_SHAPES") == "1" {
				if err := os.WriteFile(golden, encoded, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(encoded, want) {
				t.Fatalf("decoded owner shape moved:\n got %s\nwant %s", encoded, want)
			}
		})
	}
}

// The public worked example (host-only judgment, exchange review) is a
// prescription hostctl itself accepts, not only one its schema accepts.
func TestReviewExchangeExamplePrescriptionValidates(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "examples", "review-exchange", "storage-class.json"))
	if err != nil {
		t.Fatal(err)
	}
	if diagnostics := goVerdict(data); len(diagnostics) != 0 {
		t.Fatalf("worked example refused: %v", diagnostics)
	}
}
