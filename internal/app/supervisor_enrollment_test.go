package app

import (
	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"path/filepath"
	"testing"
)

func TestSystemScheduleRequiresExactEnrolledHostRoot(t *testing.T) {
	enrolled := t.TempDir()
	manifest := filepath.Join(enrolled, "host.json")
	status := configsource.Status{Configured: true, State: "ready", InSync: true, PrescriptionPath: &manifest}
	if err := checkSystemEnrollment(status, enrolled); err != nil {
		t.Fatal(err)
	}
	if err := checkSystemEnrollment(status, t.TempDir()); err == nil {
		t.Fatal("different existing checkout accepted")
	}
	for _, alter := range []func(*configsource.Status){
		func(s *configsource.Status) { s.Configured = false },
		func(s *configsource.Status) { s.State = "dirty" },
		func(s *configsource.Status) { s.State = "unapplied_checkout" },
		func(s *configsource.Status) { s.InSync = false },
		func(s *configsource.Status) { s.PrescriptionPath = nil },
	} {
		bad := status
		alter(&bad)
		if err := checkSystemEnrollment(bad, enrolled); err == nil {
			t.Fatalf("untrusted enrollment accepted %+v", bad)
		}
	}
}
