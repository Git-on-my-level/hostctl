package launchd

import (
	"errors"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/services"
)

const scopedTarget = "system/com.example.root-guard"

// nestedFirst puts state, type, domain and pid lines in nested blocks before
// the top-level ones, the shape launchctl uses for coalitions and endpoints.
const nestedFirst = scopedTarget + ` = {
	resource coalition = {
		ID = 1
		type = resource
		state = active
		domain = coalition
		pid = 7
	}
	event triggers = {
		watch => {
			state = 1
			descriptor = {
				"configuration-identifier" => 					}
		}
	}
	type = LaunchDaemon
	state = not running
	domain = system
	last exit code = 0
}
`

func TestTopLevelFieldsIgnoreEarlierNestedBlocks(t *testing.T) {
	got, fields, err := parse(scopedTarget, "com.example.root-guard", []byte(nestedFirst))
	if err != nil {
		t.Fatal(err)
	}
	if got.Activity != "waiting" || got.SupervisorPID != nil || got.LastExitCode == nil || *got.LastExitCode != 0 {
		t.Fatalf("observation=%#v", got)
	}
	if err := requireSystemDaemon(scopedTarget, fields); err != nil {
		t.Fatal(err)
	}
}

func TestTopLevelFieldsRefuseNestedOnlyIdentity(t *testing.T) {
	// The only LaunchDaemon/system lines are nested; the job itself says
	// otherwise, so a first-match parser would accept what this must refuse.
	output := scopedTarget + " = {\n\tjetsam coalition = {\n\t\ttype = LaunchDaemon\n\t\tdomain = system\n\t\tstate = running\n\t}\n\ttype = XPCService\n\tstate = not running\n\tdomain = system\n}\n"
	got, fields, err := parse(scopedTarget, "com.example.root-guard", []byte(output))
	if err != nil {
		t.Fatal(err)
	}
	if got.Activity != "waiting" {
		t.Fatalf("nested state leaked into the job: %#v", got)
	}
	if err := requireSystemDaemon(scopedTarget, fields); !errors.Is(err, services.ErrObservationIncomplete) {
		t.Fatalf("nested identity was accepted: %v", err)
	}
	missing := scopedTarget + " = {\n\tresource coalition = {\n\t\tstate = running\n\t}\n}\n"
	if _, _, err := parse(scopedTarget, "com.example.root-guard", []byte(missing)); !errors.Is(err, services.ErrObservationIncomplete) {
		t.Fatalf("nested-only state was accepted: %v", err)
	}
}

func TestTopLevelFieldsTreatProgramArgumentsAsContent(t *testing.T) {
	output := "gui/501/com.example.model = {\n\targuments = {\n\t\t/usr/local/bin/serve\n\t\t--template-kwargs\n\t\t{\"enable_thinking\":true}\n\t\tstate = running\n\t}\n\tstate = not running\n\tlast exit code = 0\n}\n"
	got, _, err := parse("gui/501/com.example.model", "com.example.model", []byte(output))
	if err != nil || got.Activity != "waiting" {
		t.Fatalf("observation=%#v err=%v", got, err)
	}
}

func TestTopLevelFieldsRefuseAmbiguousOrForeignBlocks(t *testing.T) {
	for name, output := range map[string]string{
		"duplicate-state":   scopedTarget + " = {\n\tstate = running\n\tstate = not running\n\ttype = LaunchDaemon\n\tdomain = system\n}\n",
		"duplicate-pid":     scopedTarget + " = {\n\tstate = running\n\tpid = 10\n\tpid = 11\n}\n",
		"duplicate-type":    scopedTarget + " = {\n\tstate = running\n\ttype = LaunchDaemon\n\ttype = LaunchDaemon\n\tdomain = system\n}\n",
		"other-label":       "system/com.example.other = {\n\tstate = running\n}\n",
		"other-domain":      "gui/501/com.example.root-guard = {\n\tstate = running\n}\n",
		"truncated":         scopedTarget + " = {\n\tstate = running\n\targuments = {\n\t\t/bin/true\n",
		"trailing-content":  scopedTarget + " = {\n\tstate = running\n}\nsystem/com.example.other = {\n\tstate = running\n}\n",
		"misindented-field": scopedTarget + " = {\n state = running\n}\n",
		"unknown-exit-code": scopedTarget + " = {\n\tstate = not running\n\tlast exit code = unknown: EX_CONFIG\n}\n",
		"zero-pid":          scopedTarget + " = {\n\tstate = running\n\tpid = 0\n}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := parse(scopedTarget, "com.example.root-guard", []byte(output)); !errors.Is(err, services.ErrObservationIncomplete) {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestTopLevelFieldsRefuseDuplicateSystemIdentity(t *testing.T) {
	output := scopedTarget + " = {\n\tstate = running\n\ttype = LaunchDaemon\n\tdomain = system\n\tdomain = gui/501\n}\n"
	if _, _, err := parse(scopedTarget, "com.example.root-guard", []byte(output)); !errors.Is(err, services.ErrObservationIncomplete) {
		t.Fatalf("duplicate domain was accepted by parse: %v", err)
	}
	fields := jobFields{"type": {"LaunchDaemon"}, "domain": {"system", "gui/501"}}
	if err := requireSystemDaemon(scopedTarget, fields); !errors.Is(err, services.ErrObservationIncomplete) {
		t.Fatalf("duplicate domain was accepted by the identity check: %v", err)
	}
}
