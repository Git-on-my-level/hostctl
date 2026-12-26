package systemd

import (
	"errors"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/services"
)

func TestParseStates(t *testing.T) {
	got, err := parse("example.service", []byte("LoadState=loaded\nActiveState=active\nSubState=running\nResult=success\n"))
	if err != nil || got.State != "loaded" || got.Activity != "running" {
		t.Fatalf("got %#v err %v", got, err)
	}
	got, err = parse("missing.service", []byte("LoadState=not-found\nActiveState=inactive\nSubState=dead\nResult=success\n"))
	if err != nil || got.State != "absent" {
		t.Fatalf("got %#v err %v", got, err)
	}
}

func TestParseRefusesPartial(t *testing.T) {
	if _, err := parse("example.service", []byte("LoadState=loaded\n")); err == nil {
		t.Fatal("expected error")
	}
}

func TestParseRejectsDuplicatePropertyKeys(t *testing.T) {
	_, err := parse("example.service", []byte("LoadState=loaded\nLoadState=not-found\nActiveState=active\n"))
	if !errors.Is(err, services.ErrObservationIncomplete) {
		t.Fatalf("duplicate property key returned %v, want ErrObservationIncomplete", err)
	}
}
