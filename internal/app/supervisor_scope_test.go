package app

import (
	"github.com/Git-on-my-level/hostctl/internal/config"
	"testing"
)

func TestSupervisorScopeNeverFallsBackToAnotherAuthority(t *testing.T) {
	user, system := "user", "system"
	for _, tc := range []struct {
		scope   *string
		adapter string
		want    bool
	}{
		{nil, "supervisor/launchd-user", true}, {&user, "supervisor/systemd-user", true},
		{&system, "supervisor/launchd-system", true}, {&system, "supervisor/systemd-system", true},
		{&system, "supervisor/launchd-user", false}, {&system, "supervisor/systemd-user", false},
		{nil, "supervisor/launchd-system", false}, {&system, "unavailable", false},
	} {
		if got := requireSupervisorScope(config.Supervisor{Scope: tc.scope}, tc.adapter) == nil; got != tc.want {
			t.Errorf("adapter=%s scope=%v got=%v", tc.adapter, tc.scope, got)
		}
	}
}
