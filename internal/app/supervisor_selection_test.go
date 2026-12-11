package app

import (
	"errors"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/supervisor"
	"testing"
)

func TestSystemSupervisorSelectionRequiresDeclaredNativeOwner(t *testing.T) {
	scope, name := "system", "worker"
	spec := config.Supervisor{Scope: &scope, Owner: &name}
	paths := supervisor.Paths{Home: "/Users/worker", Binary: "/usr/local/bin/hostctl", Config: "/Users/worker/config"}
	fallback := supervisor.New("darwin", nil)
	lookup := func(string) (supervisor.SystemOwner, error) {
		return supervisor.SystemOwner{Name: "worker", UID: 501, GID: 20, Home: "/Users/worker"}, nil
	}
	adapter, err := selectSupervisorForScopeWith(spec, paths, fallback, "darwin", 501, lookup)
	if err != nil || adapter.ID() != "supervisor/launchd-system" {
		t.Fatalf("adapter=%v err=%v", adapter, err)
	}
	if _, err := selectSupervisorForScopeWith(spec, paths, fallback, "darwin", 0, lookup); err == nil {
		t.Fatal("administrator identity silently substituted for owner")
	}
	paths.Home = "/administrator"
	if _, err := selectSupervisorForScopeWith(spec, paths, fallback, "darwin", 501, lookup); err == nil {
		t.Fatal("caller HOME replaced native owner home")
	}
	paths.Home = "/Users/worker"
	if _, err := selectSupervisorForScopeWith(spec, paths, fallback, "darwin", 501, func(string) (supervisor.SystemOwner, error) {
		return supervisor.SystemOwner{}, errors.New("account unavailable")
	}); err == nil {
		t.Fatal("unknown owner accepted")
	}
}

func TestUserSupervisorSelectionPreservesExistingAdapter(t *testing.T) {
	fallback := supervisor.New("darwin", nil)
	adapter, err := selectSupervisorForScopeWith(config.Supervisor{}, supervisor.Paths{}, fallback, "darwin", 501, func(string) (supervisor.SystemOwner, error) {
		t.Fatal("default user scope looked up another owner")
		return supervisor.SystemOwner{}, nil
	})
	if err != nil || adapter != fallback {
		t.Fatalf("existing adapter changed: %v", err)
	}
}
