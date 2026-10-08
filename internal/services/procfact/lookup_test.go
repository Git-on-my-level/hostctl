package procfact

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestLookupCurrentProcess(t *testing.T) {
	if !Available() {
		t.Fatal("process table is unavailable; readiness checks must be explicit, not skipped")
	}
	fact, err := Lookup(os.Getpid())
	if err != nil || !fact.Alive || !fact.StartKnown {
		t.Fatalf("fact=%#v err=%v", fact, err)
	}
	now := time.Now()
	if fact.StartedAt.After(now.Add(2*time.Second)) || fact.StartedAt.Before(now.Add(-6*time.Hour)) {
		t.Fatalf("start %s is not a plausible kernel start for this test process", fact.StartedAt)
	}
}

func TestLookupMissingPIDIsNotAnError(t *testing.T) {
	const missing = 1<<30 - 1
	alive, err := signalAlive(missing)
	if err != nil {
		t.Fatal(err)
	}
	if alive {
		t.Skip("chosen missing pid exists on this host")
	}
	fact, err := Lookup(missing)
	if err != nil || fact.Alive || fact.StartKnown {
		t.Fatalf("fact=%#v err=%v", fact, err)
	}
}

// TestLookupStartSurvivesForeignCallerZone re-executes this test with a TZ
// that is not the host zone. readiness.StartTolerance is two seconds; a
// kernel start outside that window is a reused pid, so this assertion uses
// the same bound. The Darwin reader must not interpret ps local time as the
// caller's zone.
func TestLookupStartSurvivesForeignCallerZone(t *testing.T) {
	if os.Getenv("HOSTCTL_PROCFACT_TZ_CHILD") == "1" {
		assertFreshKernelStart(t)
		return
	}
	if !Available() {
		t.Fatal("process table is unavailable; readiness checks must be explicit, not skipped")
	}
	zone := foreignCallerZone(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestLookupStartSurvivesForeignCallerZone$", "-test.count=1")
	cmd.Env = envWithTZ(zone)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("caller TZ=%s system zone=%s: %v\n%s", zone, systemZoneName(), err, out)
	}
}

func assertFreshKernelStart(t *testing.T) {
	t.Helper()
	before := time.Now()
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	after := time.Now()
	fact, err := Lookup(cmd.Process.Pid)
	if err != nil || !fact.Alive || !fact.StartKnown {
		t.Fatalf("fact=%#v err=%v", fact, err)
	}
	// Same bound as readiness.StartTolerance. The sleep process was created
	// inside this window, so a timezone shift fails here.
	const startTolerance = 2 * time.Second
	if fact.StartedAt.Before(before.Add(-startTolerance)) || fact.StartedAt.After(after.Add(startTolerance)) {
		t.Fatalf("start %s is outside %s of [%s, %s] with caller TZ=%s", fact.StartedAt, startTolerance, before, after, time.Local)
	}
}

func foreignCallerZone(t *testing.T) string {
	t.Helper()
	system := systemZoneName()
	zone := "UTC"
	if system == "" || system == "UTC" || system == "Etc/UTC" {
		zone = "Pacific/Kiritimati"
	}
	if _, err := time.LoadLocation(zone); err != nil {
		t.Fatalf("zone %s is not loadable: %v", zone, err)
	}
	return zone
}

func systemZoneName() string {
	target, err := os.Readlink("/etc/localtime")
	if err != nil {
		return ""
	}
	const marker = "zoneinfo/"
	if i := strings.LastIndex(target, marker); i >= 0 {
		return target[i+len(marker):]
	}
	return ""
}

func envWithTZ(zone string) []string {
	out := make([]string, 0, len(os.Environ())+2)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "TZ=") || strings.HasPrefix(entry, "HOSTCTL_PROCFACT_TZ_CHILD=") {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "TZ="+zone, "HOSTCTL_PROCFACT_TZ_CHILD=1")
}
