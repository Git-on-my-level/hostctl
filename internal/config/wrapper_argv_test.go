package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/schema"
)

func TestSupervisorWrapperArgvValidation(t *testing.T) {
	base := readAgreementFixture(t, "valid-supervisor-user-default")
	withWrapper := func(patch string) []byte {
		return []byte(strings.Replace(
			string(base),
			`"schedule":`,
			fmt.Sprintf(`"wrapper_argv":%s,"schedule":`, patch),
			1,
		))
	}
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name        string
		patch       string
		valid       bool
		schemaValid bool
	}{
		{
			name:        "valid-fleet-run",
			patch:       `["/usr/bin/python3","/Users/david/Library/Application Support/hostctl/fleet-run","m1.hostctl.storage-auto","--"]`,
			valid:       true,
			schemaValid: true,
		},
		{
			name:        "empty-array",
			patch:       `[]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "relative-executable",
			patch:       `["python3","/Users/david/fleet-run/fleet-run","--"]`,
			valid:       false,
			schemaValid: true,
		},
		{
			name:        "non-canonical-executable",
			patch:       `["/usr/bin/../bin/python3"]`,
			valid:       false,
			schemaValid: true,
		},
		{
			name:        "empty-arg",
			patch:       `["/usr/bin/python3",""]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "control-char-arg",
			patch:       `["/usr/bin/python3","bad\narg"]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "unicode-c1-control",
			patch:       `["/usr/bin/python3","bad\u0085arg"]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "systemd-percent-specifier",
			patch:       `["/usr/bin/python3","%h/fleet-run"]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "systemd-dollar-expansion",
			patch:       `["/usr/bin/python3","$HOME/fleet-run"]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "systemd-backslash",
			patch:       `["/usr/bin/python3","foo\\bar"]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "surrounding-whitespace",
			patch:       `["/usr/bin/python3"," padded "]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "trailing-comma",
			patch:       `["/usr/bin/python3","arg,"]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "standalone-comma",
			patch:       `["/usr/bin/python3",","]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "double-quoted-arg",
			patch:       `["/usr/bin/python3","\"foo\""]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "single-quoted-arg",
			patch:       `["/usr/bin/python3","'x'"]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "backtick-arg",
			patch:       `["/usr/bin/python3","` + "`abc`" + `"]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "semicolon-arg",
			patch:       `["/usr/bin/python3","a;b"]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "unicode-nbsp",
			patch:       `["/usr/bin/python3","\u00a0arg"]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "flag-with-equals",
			patch:       `["/usr/bin/python3","--flag=argv[]=x"]`,
			valid:       true,
			schemaValid: true,
		},
		{
			name:        "non-string-arg",
			patch:       `["/usr/bin/python3",123]`,
			valid:       false,
			schemaValid: false,
		},
		{
			name:        "wrong-type",
			patch:       `"/usr/bin/python3"`,
			valid:       false,
			schemaValid: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := withWrapper(tc.patch)
			storage, diags := decodeStorage(raw)
			if tc.valid && len(diags) != 0 {
				t.Fatalf("expected valid config, got diagnostics: %+v", diags)
			}
			if !tc.valid && len(diags) == 0 {
				t.Fatalf("expected invalid config, got zero diagnostics (storage=%+v)", storage)
			}
			schemaFindings := validator.ValidateJSON("hostctl/storage-config/2.0", raw)
			if tc.schemaValid && len(schemaFindings) != 0 {
				t.Fatalf("expected schema valid, got findings: %v", schemaFindings)
			}
			if !tc.schemaValid && len(schemaFindings) == 0 {
				t.Fatalf("expected schema invalid, got zero findings")
			}
			if tc.valid {
				if storage.Supervisor == nil || len(storage.Supervisor.WrapperArgv) == 0 {
					t.Fatalf("wrapper_argv not decoded: %+v", storage.Supervisor)
				}
			}
		})
	}
}
