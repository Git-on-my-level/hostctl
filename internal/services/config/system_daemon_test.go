package config

import (
	"errors"
	"testing"
)

func servicesDocument(manager, authority string) []byte {
	return []byte(`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"` + manager + `","references":{"guard":{"authority":` + authority + `,"expect":"running","description":"root watchdog"}},"coverage":{"min_satisfied":1}}`)
}

func TestDecodeAdmitsLaunchdSystemDaemon(t *testing.T) {
	config, err := Decode(servicesDocument("launchd_user", `{"name":"com.example.root-guard","kind":"daemon","domain":"system"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := config.References["guard"].Authority; got.Kind != "daemon" || got.Domain != "system" {
		t.Fatalf("authority=%#v", got)
	}
}

func TestDecodeAdmitsSameLabelAsAgentAndSystemDaemon(t *testing.T) {
	document := []byte(`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"user":{"authority":{"name":"com.example.guard","kind":"agent","domain":"gui"},"expect":"running","description":"user half"},"root":{"authority":{"name":"com.example.guard","kind":"daemon","domain":"system"},"expect":"running","description":"root half"}},"coverage":{"min_satisfied":2}}`)
	if _, err := Decode(document); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeRefusesMismatchedDaemonKindAndDomain(t *testing.T) {
	for name, document := range map[string][]byte{
		"daemon-without-domain": servicesDocument("launchd_user", `{"name":"com.example.root-guard","kind":"daemon"}`),
		"daemon-in-gui":         servicesDocument("launchd_user", `{"name":"com.example.root-guard","kind":"daemon","domain":"gui"}`),
		"agent-in-system":       servicesDocument("launchd_user", `{"name":"com.example.root-guard","kind":"agent","domain":"system"}`),
		"unknown-kind":          servicesDocument("launchd_user", `{"name":"com.example.root-guard","kind":"service","domain":"system"}`),
		"systemd-daemon":        servicesDocument("systemd_user", `{"name":"example.service","kind":"daemon","domain":"system"}`),
		"systemd-system-domain": servicesDocument("systemd_user", `{"name":"example.service","kind":"service","domain":"system"}`),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Decode(document)
			var configErr *Error
			if !errors.As(err, &configErr) || configErr.Code != "services_config_authority_invalid" {
				t.Fatalf("err=%v", err)
			}
		})
	}
}
