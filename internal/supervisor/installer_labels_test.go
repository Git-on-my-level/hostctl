package supervisor

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

// The installer re-bootstraps each loaded LaunchAgent after it replaces the
// binary, because launchd caches launch constraints against the old inode. A
// derived label missing from its list keeps running the stale cache: for the
// claims publisher that means a claims document that stops refreshing and a
// cleanup that then refuses every run.
func TestInstallerReloadsEveryDerivedLaunchdLabel(t *testing.T) {
	raw, err := os.ReadFile("../../scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`(?m)^LABELS = \((.*)\)$`).FindSubmatch(raw)
	if line == nil {
		t.Fatal("scripts/install.sh no longer declares LABELS on one line")
	}
	var reloaded []string
	for _, quoted := range strings.Split(string(line[1]), ",") {
		reloaded = append(reloaded, strings.Trim(strings.TrimSpace(quoted), `"`))
	}

	base := &launchd{}
	interval := 60
	spec := config.Supervisor{Schedule: config.Schedule{Hour: 4, Minute: 15, IntervalMinutes: &interval}}
	paths := Paths{Home: "/Users/operator", Binary: "/opt/bin/hostctl", Config: "/etc/host-config"}
	artifacts, err := WithClaimsPublisher(WithJudgment(base, false), base, 1).Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	derived := []string{ConfigSourceLabel}
	for _, a := range artifacts {
		derived = append(derived, a.Name)
	}
	if len(derived) != 4 {
		t.Fatalf("expected maintenance, judgment, claims and config-source labels, got %v", derived)
	}
	for _, label := range derived {
		if !slices.Contains(reloaded, label) {
			t.Errorf("scripts/install.sh LABELS omits %s, so an upgrade leaves that agent on the old binary's launch constraints", label)
		}
	}
}
