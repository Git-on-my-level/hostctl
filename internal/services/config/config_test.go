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

func TestDecodeReadinessRejectsRelativeAndUnknownCommand(t *testing.T) {
	base := `{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"gateway":{"authority":{"name":"ai.example.gateway","kind":"agent"},"expect":"running","description":"gateway",`
	if _, err := Decode([]byte(base + `"readiness":{"receipt_path":"relative.json","max_age_seconds":60}}},"coverage":{"min_satisfied":1}}`)); err == nil {
		t.Fatal("relative receipt path was accepted")
	}
	if _, err := Decode([]byte(base + `"readiness":{"receipt_path":"/var/lib/example/application-readiness.json","max_age_seconds":60,"command":"launchctl"}}},"coverage":{"min_satisfied":1}}`)); err == nil {
		t.Fatal("readiness command field was accepted")
	}
	config, err := Decode([]byte(base + `"readiness":{"receipt_path":"/var/lib/example/application-readiness.json","max_age_seconds":60,"expected_application_id":"example-gateway"},"orientation":{"files":[{"role":"log","path":"/var/log/example-gateway.log"}]}}},"coverage":{"min_satisfied":1}}`))
	if err != nil || config.References["gateway"].Readiness.ReceiptPath == "" || len(config.References["gateway"].Orientation.Files) != 1 {
		t.Fatal(err)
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

func TestDecodeDiagnosticsUsesConfiguredHealthFieldSelectors(t *testing.T) {
	document := []byte(`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"gateway":{"authority":{"name":"com.example.gateway","kind":"agent"},"expect":"running","description":"gateway","diagnostics":{"expected_identity":"gateway","expected_version":"1.2.3","expected_process_type":"Background","health":{"url":"http://127.0.0.1:8000/health","identity_field":"daemon_id","version_field":"cli_version"}}}},"coverage":{"min_satisfied":1}}`)
	config, err := Decode(document)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics := config.References["gateway"].Diagnostics
	if diagnostics == nil || diagnostics.Health == nil || diagnostics.Health.ExpectedStatus != 200 || diagnostics.Health.IdentityField != "daemon_id" || diagnostics.Health.VersionField != "cli_version" {
		t.Fatalf("diagnostics=%#v", diagnostics)
	}
}

func TestDecodeRejectsUnsafeDiagnosticSources(t *testing.T) {
	for _, document := range []string{
		`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"gateway":{"authority":{"name":"com.example.gateway","kind":"agent"},"expect":"running","description":"gateway","diagnostics":{"expected_identity":"gateway"}}},"coverage":{"min_satisfied":1}}`,
		`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"gateway":{"authority":{"name":"com.example.gateway","kind":"agent"},"expect":"running","description":"gateway","diagnostics":{"health":{"url":"https://127.0.0.1:8000/health"}}}},"coverage":{"min_satisfied":1}}`,
		`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"systemd_user","references":{"gateway":{"authority":{"name":"com.example.gateway.service","kind":"service"},"expect":"running","description":"gateway","diagnostics":{"expected_process_type":"Background"}}},"coverage":{"min_satisfied":1}}`,
	} {
		if _, err := Decode([]byte(document)); err == nil {
			t.Fatalf("accepted unsafe diagnostics: %s", document)
		}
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

func TestDecodeRejectsOutOfRangeHealthPortAndErrorsDeterministically(t *testing.T) {
	for _, badPort := range []string{"0", "65536", "99999"} {
		doc := `{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"gw":{"authority":{"name":"com.example.gw","kind":"agent"},"expect":"running","description":"gw","diagnostics":{"health":{"url":"http://127.0.0.1:` + badPort + `/health"}}}},"coverage":{"min_satisfied":1}}`
		if _, err := Decode([]byte(doc)); err == nil {
			t.Fatalf("Decode accepted out-of-range port %s", badPort)
		}
	}
	// Multiple invalid references must always report the lexicographically first error deterministically.
	multiBad := []byte(`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"z_ref":{"authority":{"name":"com.example.z","kind":"agent"},"expect":"bad","description":"z"},"a_ref":{"authority":{"name":"com.example.a","kind":"agent"},"expect":"bad","description":"a"}},"coverage":{"min_satisfied":1}}`)
	var first string
	for i := 0; i < 20; i++ {
		_, err := Decode(multiBad)
		if err == nil {
			t.Fatal("expected error")
		}
		if i == 0 {
			first = err.Error()
		} else if err.Error() != first {
			t.Fatalf("non-deterministic decode error: %q vs %q", first, err.Error())
		}
	}
}
