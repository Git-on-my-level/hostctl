package claims

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims"
)

func publisherFixture(t *testing.T) (string, string, ProcessPublication) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	roots := filepath.Join(base, "worktrees")
	state := filepath.Join(base, "state")
	for _, dir := range []string{filepath.Join(roots, "busy"), filepath.Join(roots, "idle")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	return roots, filepath.Join(state, "claims.json"), ProcessPublication{
		Document: filepath.Join(state, "claims.json"), CoverageRoots: []string{roots}, TTL: 180 * time.Second, Linger: 10 * time.Minute,
	}
}

func TestProcessPublicationIsReadByTheGate(t *testing.T) {
	roots, document, pub := publisherFixture(t)
	now := time.Now()
	observation := procclaims.Observation{Processes: []procclaims.Observed{
		{PID: 7, Paths: []string{filepath.Join(roots, "busy", "src")}},
		{PID: 8, Paths: []string{"/", "/usr/bin"}},
	}}
	doc, state, result, err := BuildProcessDocument(pub, observation, ObservedState{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if result.Running != 1 || result.Lingering != 0 || len(doc.Claims) != 1 || doc.Claims[0].Holder != "pid-7" || doc.AuthorityID != ProcessAuthorityID {
		t.Fatalf("document: %+v result %+v", doc, result)
	}
	if doc.Coordination != nil {
		t.Fatal("a process observer must never attest coordination")
	}
	if err := WriteProcessPublication(document, doc, state); err != nil {
		t.Fatal(err)
	}
	probe := Ask(document, ProcessAuthorityID, now)
	if !probe.Answering {
		t.Fatalf("reader refused publisher output: %s %v", probe.Code, probe.Details)
	}
	if v := probe.Evaluate(filepath.Join(roots, "busy")).Verdict; v != Claimed {
		t.Fatalf("busy worktree: %s", v)
	}
	if v := probe.Evaluate(filepath.Join(roots, "idle")).Verdict; v != Passed {
		t.Fatalf("idle worktree: %s", v)
	}
	if v := probe.Evaluate("/elsewhere/tree").Verdict; v != Indeterminate {
		t.Fatalf("uncovered: %s", v)
	}
	if probe := Ask(document, "process-cwd", now); probe.Code != CodeAuthorityMismatch {
		t.Fatalf("other authority name accepted: %s", probe.Code)
	}
}

func TestProcessPublicationPublishesConfiguredSpellingOfSymlinkedRoot(t *testing.T) {
	roots, _, pub := publisherFixture(t)
	link := filepath.Join(filepath.Dir(roots), "alias")
	if err := os.Symlink(roots, link); err != nil {
		t.Fatal(err)
	}
	pub.CoverageRoots = []string{link}
	doc, _, _, err := BuildProcessDocument(pub, procclaims.Observation{Processes: []procclaims.Observed{{PID: 9, Paths: []string{filepath.Join(roots, "busy")}}}}, ObservedState{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	probe := Probe{Answering: true, Document: doc, ExpectedAuthority: ProcessAuthorityID}
	for _, candidate := range []string{filepath.Join(link, "busy"), filepath.Join(roots, "busy")} {
		if v := probe.Evaluate(candidate).Verdict; v != Claimed {
			t.Fatalf("%s: %s (%+v)", candidate, v, doc)
		}
	}
	if v := probe.Evaluate(filepath.Join(link, "idle")).Verdict; v != Passed {
		t.Fatalf("idle via alias: %s", v)
	}
}

func TestProcessPublicationLingersAfterTheProcessLeaves(t *testing.T) {
	roots, _, pub := publisherFixture(t)
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	busy := filepath.Join(roots, "busy")
	_, state, _, err := BuildProcessDocument(pub, procclaims.Observation{Processes: []procclaims.Observed{{PID: 1, Paths: []string{busy}}}}, ObservedState{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	doc, state2, result, err := BuildProcessDocument(pub, procclaims.Observation{}, state, t0.Add(9*time.Minute))
	if err != nil || result.Lingering != 1 || len(doc.Claims) != 1 || doc.Claims[0].State != StateRecentlyObserved {
		t.Fatalf("within linger: %+v %+v %v", doc, result, err)
	}
	// The linger clock is the last time the process was seen, not refreshed by lingering.
	doc, _, _, err = BuildProcessDocument(pub, procclaims.Observation{}, state2, t0.Add(10*time.Minute))
	if err != nil || len(doc.Claims) != 0 {
		t.Fatalf("after linger: %+v %v", doc, err)
	}
	// A clock that stepped back keeps the claim.
	doc, _, _, err = BuildProcessDocument(pub, procclaims.Observation{}, state, t0.Add(-time.Hour))
	if err != nil || len(doc.Claims) != 1 {
		t.Fatalf("clock stepped back: %+v %v", doc, err)
	}
	pub.Linger = 0
	doc, _, _, err = BuildProcessDocument(pub, procclaims.Observation{}, state, t0.Add(time.Second))
	if err != nil || len(doc.Claims) != 0 {
		t.Fatalf("linger disabled: %+v %v", doc, err)
	}
}

func TestRunningClaimDoesNotMoveLastSeenBackward(t *testing.T) {
	roots, _, pub := publisherFixture(t)
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	busy := filepath.Join(roots, "busy")
	observation := procclaims.Observation{Processes: []procclaims.Observed{{PID: 1, Paths: []string{busy}}}}
	_, state, _, err := BuildProcessDocument(pub, observation, ObservedState{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	// A later observation still advances the stamp. Only a backward step is refused.
	_, forward, _, err := BuildProcessDocument(pub, observation, state, t0.Add(time.Minute))
	if err != nil || len(forward.Entries) != 1 || forward.Entries[0].LastSeen != t0.Add(time.Minute).Format(time.RFC3339) {
		t.Fatalf("later observation: %+v %v", forward.Entries, err)
	}
	// The same path stays running after the clock steps back, including under a new pid.
	// The prior sidecar entry is not kept while the path is claimed, so the running
	// entry has to carry the later stamp or grace is measured from the earlier clock.
	for _, pid := range []int{1, 2} {
		doc, next, _, err := BuildProcessDocument(pub, procclaims.Observation{Processes: []procclaims.Observed{{PID: pid, Paths: []string{busy}}}}, state, t0.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if len(doc.Claims) != 1 || doc.Claims[0].State != StateRunning || doc.Claims[0].Holder != "pid-"+strconv.Itoa(pid) {
			t.Fatalf("pid %d still running: %+v", pid, doc.Claims)
		}
		if len(next.Entries) != 1 || next.Entries[0].LastSeen != t0.Format(time.RFC3339) {
			t.Fatalf("pid %d last_seen moved backward: %+v", pid, next.Entries)
		}
		kept, _, _, err := BuildProcessDocument(pub, procclaims.Observation{}, next, t0.Add(9*time.Minute))
		if err != nil || len(kept.Claims) != 1 || kept.Claims[0].State != StateRecentlyObserved {
			t.Fatalf("pid %d inside grace after the clock is corrected: %+v %v", pid, kept.Claims, err)
		}
		gone, _, _, err := BuildProcessDocument(pub, procclaims.Observation{}, next, t0.Add(10*time.Minute))
		if err != nil || len(gone.Claims) != 0 {
			t.Fatalf("pid %d after grace: %+v %v", pid, gone.Claims, err)
		}
	}
}

func TestProcessPublicationRefusals(t *testing.T) {
	roots, document, pub := publisherFixture(t)
	now := time.Now()
	for name, mutate := range map[string]func(*ProcessPublication){
		"relative root":     func(p *ProcessPublication) { p.CoverageRoots = []string{"worktrees"} },
		"non-canonical":     func(p *ProcessPublication) { p.CoverageRoots = []string{roots + "/"} },
		"ttl zero":          func(p *ProcessPublication) { p.TTL = 0 },
		"ttl over protocol": func(p *ProcessPublication) { p.TTL = 3601 * time.Second },
	} {
		p := pub
		mutate(&p)
		if _, _, _, err := BuildProcessDocument(p, procclaims.Observation{}, ObservedState{}, now); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	for name, prior := range map[string]ObservedState{
		"schema":    {Schema: "other", Entries: []ObservedEntry{}},
		"timestamp": {Schema: ObservedStateSchema, Entries: []ObservedEntry{{Path: roots, Holder: "pid-1", LastSeen: "yesterday"}}},
		"holder":    {Schema: ObservedStateSchema, Entries: []ObservedEntry{{Path: roots, LastSeen: now.Format(time.RFC3339)}}},
	} {
		if _, _, _, err := BuildProcessDocument(pub, procclaims.Observation{}, prior, now); err == nil {
			t.Fatalf("malformed linger state (%s) accepted", name)
		}
	}
	// Absent linger memory is empty; a corrupt or insecure one is an error.
	if state, err := ReadObservedState(document); err != nil || len(state.Entries) != 0 {
		t.Fatalf("absent: %+v %v", state, err)
	}
	if err := os.WriteFile(ObservedStatePath(document), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadObservedState(document); err == nil {
		t.Fatal("linger state without schema accepted")
	}
	if err := os.Chmod(ObservedStatePath(document), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadObservedState(document); err == nil {
		t.Fatal("insecure linger state accepted")
	}
	// An insecure parent directory refuses publication and leaves nothing behind.
	open := filepath.Join(filepath.Dir(roots), "open")
	if err := os.Mkdir(open, 0755); err != nil {
		t.Fatal(err)
	}
	doc, state, _, _ := BuildProcessDocument(pub, procclaims.Observation{}, ObservedState{}, now)
	if err := WriteProcessPublication(filepath.Join(open, "claims.json"), doc, state); err == nil {
		t.Fatal("published into a group-readable directory")
	}
	if _, err := os.Stat(filepath.Join(open, "claims.json")); !os.IsNotExist(err) {
		t.Fatalf("document written despite refusal: %v", err)
	}
}

// A class root may be a symlink below a plain coverage root. The kernel
// reports the resolved cwd, while candidates are asked in the class root's
// spelling; the claim must be published in that spelling too.
func TestProcessPublicationMapsSymlinkedClassRootBelowCoverage(t *testing.T) {
	roots, _, pub := publisherFixture(t)
	target := filepath.Join(filepath.Dir(roots), "srv-worktrees")
	if err := os.MkdirAll(filepath.Join(target, "project"), 0755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(roots, "alias")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	pub.AliasRoots = []string{alias}
	observation := procclaims.Observation{Processes: []procclaims.Observed{{PID: 5, Paths: []string{filepath.Join(target, "project")}}}}
	doc, _, _, err := BuildProcessDocument(pub, observation, ObservedState{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	probe := Probe{Answering: true, Document: doc, ExpectedAuthority: ProcessAuthorityID}
	if v := probe.Evaluate(filepath.Join(alias, "project")); v.Verdict != Claimed {
		t.Fatalf("live worktree under a symlinked class root read as %s: %+v", v.Verdict, doc)
	}
	if v := probe.Evaluate(filepath.Join(alias, "other")).Verdict; v != Passed {
		t.Fatalf("unclaimed sibling: %s", v)
	}
	// An alias root that cannot be resolved fails publication rather than
	// silently dropping the mapping.
	pub.AliasRoots = []string{"relative/alias"}
	if _, _, _, err := BuildProcessDocument(pub, observation, ObservedState{}, time.Now()); err == nil {
		t.Fatal("unusable alias root accepted")
	}
	// A link with no destination names no directory, so it cannot be mapped.
	dangling := filepath.Join(roots, "dangling")
	if err := os.Symlink(filepath.Join(roots, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{dangling, filepath.Join(dangling, "class")} {
		pub.AliasRoots = []string{root}
		if _, _, _, err := BuildProcessDocument(pub, observation, ObservedState{}, time.Now()); err == nil {
			t.Fatalf("alias root %s through a dangling link accepted", root)
		}
	}
	// A class root that does not exist yet resolves through its parent, so a
	// process that starts there after it is created is still mapped.
	later := filepath.Join(alias, "later")
	pub.AliasRoots = []string{later}
	observation = procclaims.Observation{Processes: []procclaims.Observed{{PID: 6, Paths: []string{filepath.Join(target, "later", "job")}}}}
	doc, _, _, err = BuildProcessDocument(pub, observation, ObservedState{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	probe = Probe{Answering: true, Document: doc, ExpectedAuthority: ProcessAuthorityID}
	if v := probe.Evaluate(filepath.Join(later, "job")); v.Verdict != Claimed {
		t.Fatalf("work under a class root created later read as %s: %+v", v.Verdict, doc)
	}
}

func TestBuildProcessDocumentAlignsIndentedSizeCapWithLocalState(t *testing.T) {
	roots, _, pub := publisherFixture(t)
	// Construct claims whose compact JSON fits under 4 MiB while the indented
	// JSON that localstate.Write emits exceeds localstate.MaxBytes.
	var procs []procclaims.Observed
	pad := strings.Repeat("a", 80)
	for i := 0; i < 20000; i++ {
		procs = append(procs, procclaims.Observed{
			PID:   1000 + i,
			Paths: []string{filepath.Join(roots, fmt.Sprintf("%s-%05d", pad, i))},
		})
	}
	doc, state, _, err := BuildProcessDocument(pub, procclaims.Observation{Processes: procs}, ObservedState{}, time.Now())
	if err == nil {
		indented, merr := marshalIndented(doc)
		if merr != nil {
			t.Fatal(merr)
		}
		if len(indented) > localstate.MaxBytes {
			t.Fatalf("BuildProcessDocument returned %d-byte indented doc above localstate.MaxBytes=%d", len(indented), localstate.MaxBytes)
		}
		if err := WriteProcessPublication(pub.Document, doc, state); err != nil {
			t.Fatalf("BuildProcessDocument succeeded but WriteProcessPublication failed: %v", err)
		}
		return
	}
	if !strings.Contains(err.Error(), "4 MiB") {
		t.Fatalf("unexpected cap error: %v", err)
	}
}
