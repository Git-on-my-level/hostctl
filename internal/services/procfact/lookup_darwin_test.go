//go:build darwin

package procfact

import (
	"testing"
	"time"
)

func TestParseDarwinPS(t *testing.T) {
	fact, err := parseDarwinPS("S Thu Oct  8 23:48:08 2026\n")
	if err != nil || !fact.Alive || !fact.StartKnown {
		t.Fatalf("fact=%#v err=%v", fact, err)
	}
	want := time.Date(2026, 10, 8, 23, 48, 8, 0, time.UTC)
	if !fact.StartedAt.Equal(want) {
		t.Fatalf("start=%s want=%s", fact.StartedAt, want)
	}
	zombie, err := parseDarwinPS("Z Thu Oct  8 23:48:08 2026\n")
	if err != nil || zombie.Alive {
		t.Fatalf("zombie=%#v err=%v", zombie, err)
	}
	if _, err := parseDarwinPS("S\n"); err == nil {
		t.Fatal("expected a short ps line to fail the look")
	}
}

func TestParseDarwinPSRejectsExtraFields(t *testing.T) {
	if _, err := parseDarwinPS("S Thu Oct  8 23:48:08 2026 extra\n"); err == nil {
		t.Fatal("expected extra ps fields to fail the look")
	}
}
