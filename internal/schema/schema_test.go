package schema

import (
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
)

func TestBundledSchemasAreJSONObjects(t *testing.T) {
	paths, err := fs.Glob(bundled, "json/*")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 25 {
		t.Fatalf("bundled document count=%d want=25", len(paths))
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
