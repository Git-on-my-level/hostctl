package config

import "testing"

func TestDecodeServicesPrescription(t *testing.T) {
	document := []byte(`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"unlock":{"authority":{"name":"com.example.unlock","kind":"agent"},"expect":"loaded","description":"unlock helper"}},"coverage":{"min_satisfied":1}}`)
	config, err := Decode(document)
	if err != nil {
		t.Fatal(err)
	}
	if config.References["unlock"].Name != "unlock" {
		t.Fatalf("name not projected: %#v", config.References["unlock"])
	}
	if config.References["unlock"].Authority.Domain != "gui" {
		t.Fatalf("legacy launchd reference did not default to gui: %#v", config.References["unlock"])
	}
}

func TestDecodeLaunchdReferenceSelectsExactDomain(t *testing.T) {
	document := []byte(`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"gateway":{"authority":{"name":"ai.example.gateway","kind":"agent","domain":"user"},"expect":"running","description":"gateway"}},"coverage":{"min_satisfied":1}}`)
	config, err := Decode(document)
	if err != nil {
		t.Fatal(err)
	}
	if got := config.References["gateway"].Authority.Domain; got != "user" {
		t.Fatalf("domain=%q", got)
	}
}

func TestDecodeLaunchdAllowsSameLabelInDistinctDomains(t *testing.T) {
	document := []byte(`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"gui":{"authority":{"name":"com.example.unit","kind":"agent","domain":"gui"},"expect":"loaded","description":"gui unit"},"user":{"authority":{"name":"com.example.unit","kind":"agent","domain":"user"},"expect":"loaded","description":"user unit"}},"coverage":{"min_satisfied":2}}`)
	if _, err := Decode(document); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeRejectsManagerKindMismatchAndUnknownFields(t *testing.T) {
	for _, document := range []string{
		`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"unlock":{"authority":{"name":"com.example.unlock","kind":"service"},"expect":"loaded","description":"unlock helper"}},"coverage":{"min_satisfied":1}}`,
		`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"unlock":{"authority":{"name":"com.example.unlock","kind":"agent"},"expect":"loaded","description":"unlock helper","extra":true}},"coverage":{"min_satisfied":1}}`,
		`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"unlock":{"authority":{"name":"com.example.unlock","kind":"agent","domain":"system"},"expect":"loaded","description":"unlock helper"}},"coverage":{"min_satisfied":1}}`,
		`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"systemd_user","references":{"unit":{"authority":{"name":"example.service","kind":"service","domain":"user"},"expect":"loaded","description":"unit"}},"coverage":{"min_satisfied":1}}`,
		`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"first":{"authority":{"name":"com.example.unit","kind":"agent","domain":"gui"},"expect":"loaded","description":"first"},"second":{"authority":{"name":"com.example.unit","kind":"agent"},"expect":"loaded","description":"second"}},"coverage":{"min_satisfied":2}}`,
	} {
		if _, err := Decode([]byte(document)); err == nil {
			t.Fatalf("accepted invalid document: %s", document)
		}
	}
}
