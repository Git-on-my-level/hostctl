package schema

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBundledSchemasAreJSONObjects(t *testing.T) {
	paths, err := fs.Glob(bundled, "json/*")
	if err != nil {
		t.Fatal(err)
	}
	// The count includes the judgment-v1 document, storage init and judge results, storage
	// publish-claims result, storage preview result, services diagnostics,
	// application-readiness receipt and observation, service orientation, and
	// non-storage capability result schemas, plus shared judgment publisher
	// quota state and the two retained-recovery review exchange documents.
	if len(paths) != 69 {
		t.Fatalf("bundled document count=%d want=69", len(paths))
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			data, err := bundled.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var value map[string]any
			if err := json.Unmarshal(data, &value); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			if strings.HasSuffix(path, ".schema.json") {
				if value["$schema"] != "https://json-schema.org/draft/2020-12/schema" || value["$id"] == nil {
					t.Fatalf("missing schema identity: %v", value)
				}
				return
			}
			// Non-schema bundled documents (command-contract.json, codes.json) are
			// normative data and carry their own schema_version.
			if value["schema_version"] != "1.0" {
				t.Fatalf("bundled data document missing schema_version: %v", path)
			}
		})
	}
}

func TestLifecycleExamplesMatchBundledSchemas(t *testing.T) {
	v, err := NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]string{"workspace.json": "hostctl/workspace-config/1.0", "secrets.json": "https://hostctl.dev/schema/secrets-config.schema.json"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "docs", "examples", "agent-lifecycle", name))
		if err != nil {
			t.Fatal(err)
		}
		if findings := v.ValidateJSON(id, data); len(findings) != 0 {
			t.Fatal(name, findings)
		}
	}
}
