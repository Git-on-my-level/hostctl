package config

import (
	"fmt"
	"testing"
)

func TestDecodeStrictSecretsConfig(t *testing.T) {
	document := []byte(fmt.Sprintf(`{
  "schema_version":"1.0","host_id":"linux:test","reviewed_at":"2026-01-01T00:00:00Z","valid_until":"2027-01-01T00:00:00Z",
  "audit":{"record_accesses":true},
  "references":{"api":{"backing":"file","item":{"path":%q},"expect":{"min_length":20},"receipt":"length_only","verify":"non_interactive","require":{"hardware_backed":false},"description":"test"}},
  "coverage":{"min_present":1}}
`, t.TempDir()+"/api"))
	config, err := Decode(document)
	if err != nil {
		t.Fatal(err)
	}
	if config.References["api"].Name != "api" {
		t.Fatalf("reference name was not bound: %+v", config.References["api"])
	}

	unknown := append([]byte(nil), document...)
	unknown[len(unknown)-3] = ','
	if _, err := Decode(unknown); err == nil {
		t.Fatal("malformed config was accepted")
	}
}
