package schema

import (
	"encoding/json"
	"io/fs"
	"testing"
)

func TestBundledSchemasAreJSONObjects(t *testing.T) {
	paths, err := fs.Glob(bundled, "json/*")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 14 {
		t.Fatalf("bundled schema count=%d want=14", len(paths))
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
			if value["$schema"] != "https://json-schema.org/draft/2020-12/schema" || value["$id"] == nil {
				t.Fatalf("missing schema identity: %v", value)
			}
		})
	}
}
