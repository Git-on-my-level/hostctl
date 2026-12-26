package procclaims_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims"
	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims/proctest"
)

// scriptedTable wraps a fixed table and lets a test change what one PID
// answers after a given number of metadata reads, standing in for a process
// that exits, execs, or changes credentials while it is being inspected.
type scriptedTable struct {
	*proctest.Table
	reads   map[int]int
	after   map[int]int
	lookup  map[int]func() (procclaims.Process, bool, error)
	healed  map[int]proctest.Entry
	lookups int
}

func newScripted(entries ...proctest.Entry) *scriptedTable {
	table := proctest.Quiet()
	table.Entries = append(table.Entries, entries...)
	return &scriptedTable{Table: table, reads: map[int]int{}, after: map[int]int{}, lookup: map[int]func() (procclaims.Process, bool, error){}, healed: map[int]proctest.Entry{}}
}

func (s *scriptedTable) Cwd(pid int) (string, error) {
	s.reads[pid]++
	if healed, ok := s.healed[pid]; ok && s.reads[pid] > s.after[pid] {
		return healed.Cwd, nil
	}
	return s.Table.Cwd(pid)
}

func (s *scriptedTable) Args(pid int) ([]byte, error) {
	if healed, ok := s.healed[pid]; ok && s.reads[pid] > s.after[pid] {
		return proctest.ProcArgs(healed.Argv, healed.Env), nil
	}
	return s.Table.Args(pid)
}

func (s *scriptedTable) Lookup(pid int) (procclaims.Process, bool, error) {
	s.lookups++
	if fn, ok := s.lookup[pid]; ok {
		return fn()
	}
	return s.Table.Lookup(pid)
}

type fakeClock struct {
	now    time.Time
	slept  time.Duration
	sleeps int
}

func (c *fakeClock) Now() time.Time { return c.now }
func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.now = c.now.Add(d)
	c.slept += d
	c.sleeps++
	return nil
}

func scanner(table procclaims.Table, clock *fakeClock) procclaims.Scanner {
	return procclaims.Scanner{Table: table, RetryWindow: time.Second, Now: clock.Now, Sleep: clock.Sleep}
}

const target = "/work/checkout"

func own(pid int, command string) procclaims.Process {
	return procclaims.Process{PID: pid, UID: 501, Start: int64(pid) * 10, Command: command}
}

// aliasedCheckout builds <base>/srv/project and a link <base>/alias to
// <base>/srv, and returns the project in the resolved and the aliased spelling.
func aliasedCheckout(t *testing.T) (resolved, aliased string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolved = filepath.Join(base, "srv", "project")
	if err := os.MkdirAll(resolved, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "srv"), filepath.Join(base, "alias")); err != nil {
		t.Fatal(err)
	}
	return resolved, filepath.Join(base, "alias", "project")
}

// A candidate found below a symlinked directory keeps that spelling, while the
// kernel reports a holder's working directory resolved and a build names its
// destination however it was typed. The scan must see the holder either way.
func TestScanSeesAHolderThroughASymlinkedAncestor(t *testing.T) {
	resolved, aliased := aliasedCheckout(t)
	for name, entry := range map[string]proctest.Entry{
		"working directory": {Process: own(77, "bash"), Cwd: filepath.Join(resolved, "src"), Argv: []string{"bash"}},
		"build destination": {Process: own(78, "make"), Cwd: filepath.Dir(filepath.Dir(resolved)), Argv: []string{"make", "-C", filepath.Join(resolved, "src")}},
	} {
		t.Run(name, func(t *testing.T) {
			s := scanner(newScripted(entry), &fakeClock{})
			for _, candidate := range []string{aliased, resolved} {
				if claimed, err := s.Scan(context.Background(), candidate); !claimed || err != nil {
					t.Fatalf("holder missed for %s: claimed=%t err=%v", candidate, claimed, err)
				}
			}
			if claimed, err := s.Scan(context.Background(), filepath.Join(filepath.Dir(aliased), "other")); claimed || err != nil {
				t.Fatalf("sibling of the candidate: claimed=%t err=%v", claimed, err)
			}
		})
	}
}

// Only the directories above a candidate are resolved. A candidate that is
// itself a link is removed as a link, which leaves its destination and any
// process working there untouched.
func TestSpellingsKeepTheFinalComponent(t *testing.T) {
	resolved, aliased := aliasedCheckout(t)
	if got, err := procclaims.Spellings(aliased); err != nil || len(got) != 2 || got[0] != aliased || got[1] != resolved {
		t.Fatalf("spellings of %s: %v err=%v", aliased, got, err)
	}
	link := filepath.Join(filepath.Dir(filepath.Dir(resolved)), "link")
	if err := os.Symlink(resolved, link); err != nil {
		t.Fatal(err)
	}
	if got, err := procclaims.Spellings(link); err != nil || len(got) != 1 || got[0] != link {
		t.Fatalf("spellings of a link candidate: %v err=%v", got, err)
	}
	if _, err := procclaims.Spellings("relative/path"); err == nil {
		t.Fatal("a relative candidate was accepted")
	}
}

func TestScanSkipsOnlyVerifiablyGoneProcesses(t *testing.T) {
	for _, test := range []struct {
		name   string
		lookup func(listed procclaims.Process) (procclaims.Process, bool, error)
	}{
		{"no longer exists", func(procclaims.Process) (procclaims.Process, bool, error) {
			return procclaims.Process{}, false, nil
		}},
		{"exiting", func(p procclaims.Process) (procclaims.Process, bool, error) { p.Exiting = true; return p, true, nil }},
		{"zombie", func(p procclaims.Process) (procclaims.Process, bool, error) { p.Zombie = true; return p, true, nil }},
		{"pid reused", func(p procclaims.Process) (procclaims.Process, bool, error) { p.Start++; return p, true, nil }},
		{"now another user", func(p procclaims.Process) (procclaims.Process, bool, error) {
			p.UID, p.Command = 0, "sudo"
			return p, true, nil
		}},
	} {
		for _, errno := range []error{syscall.ESRCH, syscall.EINVAL, syscall.EIO, syscall.EPERM} {
			t.Run(test.name+"/"+errno.Error(), func(t *testing.T) {
				listed := own(77, "bash")
				table := newScripted(proctest.Entry{Process: listed, Cwd: target, Argv: []string{"bash"}, CwdErr: errno})
				table.lookup[77] = func() (procclaims.Process, bool, error) { return test.lookup(listed) }
				clock := &fakeClock{now: time.Unix(0, 0)}
				claimed, err := scanner(table, clock).Scan(context.Background(), target)
				if claimed || err != nil {
					t.Fatalf("claimed=%t err=%v, want the vanished process skipped", claimed, err)
				}
				if clock.sleeps != 0 {
					t.Fatalf("a verifiably gone process was retried %d times", clock.sleeps)
				}
			})
		}
	}
}

func TestScanRefusesALiveProcessItCannotInspect(t *testing.T) {
	for _, test := range []struct {
		name  string
		entry proctest.Entry
		// lookup overrides the fixed table's answer for PID 77.
		lookup func() (procclaims.Process, bool, error)
		want   string
	}{
		{name: "argument block keeps failing", entry: proctest.Entry{Process: own(77, "bash"), Cwd: "/elsewhere", ArgsErr: syscall.EINVAL}, want: "invalid argument"},
		{name: "working directory keeps failing", entry: proctest.Entry{Process: own(77, "bash"), CwdErr: syscall.EIO}, want: "input/output error"},
		{name: "permission denied for own user", entry: proctest.Entry{Process: own(77, "bash"), CwdErr: syscall.EPERM}, want: "operation not permitted"},
		{name: "liveness cannot be confirmed", entry: proctest.Entry{Process: own(77, "bash"), CwdErr: syscall.ESRCH},
			lookup: func() (procclaims.Process, bool, error) { return procclaims.Process{}, false, syscall.ENOMEM }, want: "no such process"},
		{name: "became another user's build tool", entry: proctest.Entry{Process: own(77, "bash"), CwdErr: syscall.EPERM},
			lookup: func() (procclaims.Process, bool, error) {
				p := own(77, "cargo")
				p.UID = 502
				return p, true, nil
			}, want: "known build process belongs to another effective user"},
	} {
		t.Run(test.name, func(t *testing.T) {
			table := newScripted(test.entry)
			if test.lookup != nil {
				table.lookup[77] = test.lookup
			}
			clock := &fakeClock{now: time.Unix(0, 0)}
			claimed, err := scanner(table, clock).Scan(context.Background(), target)
			if claimed || err == nil || !strings.Contains(err.Error(), "process 77 metadata could not be verified") || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("claimed=%t err=%v, want a refusal naming process 77 and %q", claimed, err, test.want)
			}
			if test.name != "became another user's build tool" && clock.slept < time.Second {
				t.Fatalf("a live process was abandoned after %s, before the retry window", clock.slept)
			}
		})
	}
}

func TestScanRetriesAProcessInTransitionAndThenJudgesIt(t *testing.T) {
	// Measured on a loaded host: across exec, kern.procargs2 answers EIO for a
	// process that exists with an unchanged start time, then the new image's
	// arguments become readable.
	table := newScripted(proctest.Entry{Process: own(77, "zsh"), Cwd: "/work", ArgsErr: syscall.EIO})
	table.healed[77] = proctest.Entry{Cwd: "/work", Argv: []string{"make", "-C", "checkout"}}
	table.after[77] = 3
	clock := &fakeClock{now: time.Unix(0, 0)}
	claimed, err := scanner(table, clock).Scan(context.Background(), target)
	if !claimed || err != nil {
		t.Fatalf("claimed=%t err=%v, want the post-exec build claim", claimed, err)
	}
	if clock.sleeps != 3 {
		t.Fatalf("retries=%d, want 3", clock.sleeps)
	}
}

func TestScanReportsAVerifiedClaimOverAnotherProcessFailure(t *testing.T) {
	table := newScripted(
		proctest.Entry{Process: own(70, "bash"), CwdErr: syscall.EINVAL},
		proctest.Entry{Process: own(80, "bash"), Cwd: target + "/src", Argv: []string{"bash"}},
	)
	clock := &fakeClock{now: time.Unix(0, 0)}
	if claimed, err := scanner(table, clock).Scan(context.Background(), target); !claimed || err != nil {
		t.Fatalf("claimed=%t err=%v, want the holder reported", claimed, err)
	}
}

func TestScanReportsAHolderWithoutWaitingOnUnreadableProcesses(t *testing.T) {
	// The holder is listed after two processes that stay unreadable. It must be
	// reported from the first pass, before any retry sleep.
	table := newScripted(
		proctest.Entry{Process: own(70, "bash"), CwdErr: syscall.EINVAL},
		proctest.Entry{Process: own(71, "bash"), CwdErr: syscall.EIO},
		proctest.Entry{Process: own(80, "bash"), Cwd: target + "/src", Argv: []string{"bash"}},
	)
	clock := &fakeClock{now: time.Unix(0, 0)}
	if claimed, err := scanner(table, clock).Scan(context.Background(), target); !claimed || err != nil {
		t.Fatalf("claimed=%t err=%v, want the holder reported", claimed, err)
	}
	if clock.sleeps != 0 {
		t.Fatalf("slept %d times (%s) before reporting a holder that was readable at once", clock.sleeps, clock.slept)
	}
}

func TestScanSharesOneRetryWindowAcrossUnreadableProcesses(t *testing.T) {
	// Many processes in transition must not each get their own window: the
	// whole scan waits one RetryWindow, then refuses.
	var entries []proctest.Entry
	for pid := 70; pid < 90; pid++ {
		entries = append(entries, proctest.Entry{Process: own(pid, "bash"), CwdErr: syscall.EIO})
	}
	table := newScripted(entries...)
	clock := &fakeClock{now: time.Unix(0, 0)}
	claimed, err := scanner(table, clock).Scan(context.Background(), target)
	if claimed || err == nil || !strings.Contains(err.Error(), "metadata could not be verified") {
		t.Fatalf("claimed=%t err=%v, want a refusal", claimed, err)
	}
	if clock.slept < time.Second || clock.slept > time.Second+100*time.Millisecond {
		t.Fatalf("scan waited %s for 20 unreadable processes, want one 1s window", clock.slept)
	}
}

func TestScanHonoursTheCallerDeadlineWhileRetrying(t *testing.T) {
	table := newScripted(proctest.Entry{Process: own(77, "bash"), CwdErr: syscall.EIO})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	scan := procclaims.Scanner{Table: table, RetryWindow: time.Hour}
	if claimed, err := scan.Scan(ctx, target); claimed || !errors.Is(err, context.Canceled) {
		t.Fatalf("claimed=%t err=%v, want the cancellation", claimed, err)
	}
}

type cancelOnCwdTable struct {
	*proctest.Table
	cancelPID int
	cancel    context.CancelFunc
}

func (t cancelOnCwdTable) Cwd(pid int) (string, error) {
	cwd, err := t.Table.Cwd(pid)
	if pid == t.cancelPID {
		t.cancel()
	}
	return cwd, err
}

func TestScanReportsVerifiedHolderWhenDeadlineExpiresDuringRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	base := proctest.Quiet()
	base.Entries = append(base.Entries, proctest.Entry{
		Process: own(77, "bash"),
		Cwd:     target + "/src",
		Argv:    []string{"bash"},
	})
	scan := procclaims.Scanner{Table: cancelOnCwdTable{Table: base, cancelPID: 77, cancel: cancel}}
	if claimed, err := scan.Scan(ctx, target); !claimed || err != nil {
		t.Fatalf("claimed=%t err=%v, want verified holder reported even when ctx expires during the completed read", claimed, err)
	}
}

func TestMechanismProbeInspectsOnlyThisProcess(t *testing.T) {
	table := newScripted(proctest.Entry{Process: own(77, "bash"), CwdErr: syscall.EINVAL})
	clock := &fakeClock{now: time.Unix(0, 0)}
	if _, err := scanner(table, clock).Scan(context.Background(), ""); err != nil {
		t.Fatalf("another process's transient state failed the mechanism probe: %v", err)
	}
	if table.reads[77] != 0 {
		t.Fatal("the mechanism probe inspected another process")
	}

	unlisted := proctest.Quiet()
	unlisted.SelfPID = 1
	if _, err := scanner(unlisted, clock).Scan(context.Background(), ""); err == nil {
		t.Fatal("a table that does not list this process verified the mechanism")
	}
	unreadable := proctest.Quiet()
	unreadable.Entries[0].ArgsErr = syscall.EPERM
	if _, err := scanner(unreadable, clock).Scan(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "operation not permitted") {
		t.Fatalf("unreadable own metadata verified the mechanism: %v", err)
	}
}

func TestQuietTableClaimsNothing(t *testing.T) {
	clock := &fakeClock{now: time.Unix(0, 0)}
	if claimed, err := scanner(proctest.Quiet(), clock).Scan(context.Background(), target); claimed || err != nil {
		t.Fatalf("claimed=%t err=%v", claimed, err)
	}
}
