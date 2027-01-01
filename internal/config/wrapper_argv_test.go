package config

import (
	"fmt"
	"strings"
	"testing"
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

	cases := []struct {
		name  string
		patch string
		valid bool
	}{
		{
			name:  "valid-fleet-run",
			patch: `["/usr/bin/python3","/Users/david/fleet-run/fleet-run","m1.hostctl.storage-auto","--"]`,
			valid: true,
		},
		{
			name:  "empty-array",
			patch: `[]`,
			valid: false,
		},
		{
			name:  "relative-executable",
			patch: `["python3","/Users/david/fleet-run/fleet-run","--"]`,
			valid: false,
		},
		{
			name:  "non-canonical-executable",
			patch: `["/usr/bin/../bin/python3"]`,
			valid: false,
		},
		{
			name:  "empty-arg",
			patch: `["/usr/bin/python3",""]`,
			valid: false,
		},
		{
			name:  "control-char-arg",
			patch: `["/usr/bin/python3","bad\narg"]`,
			valid: false,
		},
		{
			name:  "non-string-arg",
			patch: `["/usr/bin/python3",123]`,
			valid: false,
		},
		{
			name:  "wrong-type",
			patch: `"/usr/bin/python3"`,
			valid: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			storage, diags := decodeStorage(withWrapper(tc.patch))
			if tc.valid && len(diags) != 0 {
				t.Fatalf("expected valid config, got diagnostics: %+v", diags)
			}
			if !tc.valid && len(diags) == 0 {
				t.Fatalf("expected invalid config, got zero diagnostics (storage=%+v)", storage)
			}
			if tc.valid {
				if storage.Supervisor == nil || len(storage.Supervisor.WrapperArgv) != 4 {
					t.Fatalf("wrapper_argv not decoded: %+v", storage.Supervisor)
				}
			}
		})
	}
}
