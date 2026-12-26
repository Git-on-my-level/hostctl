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

func TestStartUnixHighUptimeTicksNoOverflowAndNegativeRejected(t *testing.T) {
	boot := time.Unix(1_700_000_000, 0).UTC()
	// 20_000_000_000 ticks at HZ=1000 is 20_000_000s (~231.5 days);
	// ticks * time.Second overflows int64 without quotient/remainder splitting.
	got := startUnix(boot, 20_000_000_000, 1000)
	want := boot.Add(20_000_000 * time.Second)
	if !got.Equal(want) {
		t.Fatalf("high-uptime start=%s want=%s", got, want)
	}
	if _, _, err := parseProcStat("42 (proc) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 -5\n"); err == nil {
		t.Fatal("parseProcStat accepted negative starttime ticks")
	}
}
