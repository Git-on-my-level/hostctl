//go:build linux

package procfact

import (
	"testing"
	"time"
)

func TestParseProcStatStart(t *testing.T) {
	state, ticks, err := parseProcStat("42 (proc with spaces) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 150\n")
	if err != nil || state != "S" || ticks != 150 {
		t.Fatalf("state=%s ticks=%d err=%v", state, ticks, err)
	}
	boot := time.Unix(1_000, 0).UTC()
	got := startUnix(boot, 150, 100)
	want := boot.Add(1500 * time.Millisecond)
	if !got.Equal(want) {
		t.Fatalf("start=%s want=%s", got, want)
	}
}
