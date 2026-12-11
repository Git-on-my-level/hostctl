package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/claims"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims"
	"github.com/Git-on-my-level/hostctl/internal/supervisor"
)

// claimsPublisherFixture adds storage.claims_publisher to the apply fixture's
// prescription and returns the app, the document path, and the run argv.
func claimsPublisherFixture(t *testing.T, publisher map[string]any) (*applyFixture, *App, string, []string) {
	t.Helper()
	f := newApplyFixture(t)
	state := filepath.Join(f.root, "state")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	document := filepath.Join(state, "claims.json")
	file := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if publisher != nil {
		publisher["document"] = document
		if publisher["coverage_roots"] == nil {
			publisher["coverage_roots"] = []string{f.targets}
		}
		cfg["claims_publisher"] = publisher
	}
	raw, _ = json.Marshal(cfg)
	if err := os.WriteFile(file, raw, 0644); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, f.configDir)
	return f, f.app(), document, []string{"--config", f.configDir, "storage", "publish-claims"}
}

func runArgv(t *testing.T, a *App, argv []string) (contract.Envelope, int) {
	t.Helper()
	request, err := a.Parse(argv)
	if err != nil {
		t.Fatal(err)
	}
	return a.Run(request)
}

func envelopeCode(e contract.Envelope) string {
	if len(e.Errors) == 0 {
		return ""
	}
	return e.Errors[0].Code
}

func TestPublishClaimsRefusesWithoutAPrescribedPublisher(t *testing.T) {
	_, a, document, argv := claimsPublisherFixture(t, nil)
	a.ObserveProcesses = func(context.Context) (procclaims.Observation, error) {
		t.Fatal("observed processes without a publisher prescription")
		return procclaims.Observation{}, nil
	}
	envelope, exit := runArgv(t, a, argv)
	if exit != contract.ExitRefusal || envelopeCode(envelope) != "claims_publisher_not_prescribed" {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	if _, err := os.Stat(document); !os.IsNotExist(err) {
		t.Fatalf("document written: %v", err)
	}
}

func TestPublishClaimsWritesAGateReadableDocument(t *testing.T) {
	f, a, document, argv := claimsPublisherFixture(t, map[string]any{})
	busy := filepath.Join(f.targets, "keep")
	a.ObserveProcesses = func(context.Context) (procclaims.Observation, error) {
		return procclaims.Observation{Listed: 3, Inspected: 2, NotVisible: 1, Processes: []procclaims.Observed{{PID: 42, Paths: []string{filepath.Join(busy, "src")}}, {PID: 1, Paths: []string{"/"}}}}, nil
	}
	envelope, exit := runArgv(t, a, argv)
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	result := envelope.Result.(publishClaimsResult)
	if !result.Published || result.Running != 1 || result.Coordination != "not_attested" || result.Observation.NotVisible != 1 {
		t.Fatalf("result: %+v", result)
	}
	if len(envelope.Warnings) != 1 || envelope.Warnings[0].Code != "claims_processes_not_visible" {
		t.Fatalf("warnings: %+v", envelope.Warnings)
	}
	probe := claims.Ask(document, claims.ProcessAuthorityID, f.now)
	if !probe.Answering || probe.Document.Coordination != nil {
		t.Fatalf("probe: %+v", probe)
	}
	if probe.Evaluate(busy).Verdict != claims.Claimed || probe.Evaluate(filepath.Join(f.targets, "gone")).Verdict != claims.Passed {
		t.Fatalf("verdicts wrong: %+v", probe.Document)
	}
	if probe.GeneratedAt.After(f.now) {
		t.Fatal("freshness postdates the observation start")
	}
	// Idempotent: a second run with the same observation publishes the same claims.
	before, _ := os.ReadFile(document)
	if _, exit := runArgv(t, a, argv); exit != contract.ExitOK {
		t.Fatalf("rerun exit=%d", exit)
	}
	after, _ := os.ReadFile(document)
	if string(before) != string(after) {
		t.Fatalf("rerun changed the document\n%s\n%s", before, after)
	}
}

func TestPublishClaimsFailuresLeaveThePreviousDocumentUntouched(t *testing.T) {
	f, a, document, argv := claimsPublisherFixture(t, map[string]any{})
	a.ObserveProcesses = func(context.Context) (procclaims.Observation, error) {
		return procclaims.Observation{Processes: []procclaims.Observed{{PID: 7, Paths: []string{filepath.Join(f.targets, "keep")}}}}, nil
	}
	if _, exit := runArgv(t, a, argv); exit != contract.ExitOK {
		t.Fatalf("seed exit=%d", exit)
	}
	previous, err := os.ReadFile(document)
	if err != nil {
		t.Fatal(err)
	}
	check := func(name, code string, exitWant int) {
		t.Helper()
		envelope, exit := runArgv(t, a, argv)
		if exit != exitWant || envelopeCode(envelope) != code || envelope.Result != nil || envelope.Errors[0].Details["previous_document"] != "untouched" {
			t.Fatalf("%s: exit=%d errors=%+v", name, exit, envelope.Errors)
		}
		now, err := os.ReadFile(document)
		if err != nil || string(now) != string(previous) {
			t.Fatalf("%s replaced the previous document: %v", name, err)
		}
	}
	// A partial observation must never become a fresh, emptier document.
	a.ObserveProcesses = func(context.Context) (procclaims.Observation, error) {
		return procclaims.Observation{Listed: 10, Inspected: 4}, errors.New("process 99 metadata could not be verified")
	}
	check("observation failure", "claims_observation_failed", contract.ExitOperational)

	// Corrupt linger memory is an error, not an empty memory.
	if err := os.WriteFile(claims.ObservedStatePath(document), []byte(`{"schema":"other","entries":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.ObserveProcesses = func(context.Context) (procclaims.Observation, error) { return procclaims.Observation{}, nil }
	check("corrupt linger state", "claims_publish_failed", contract.ExitOperational)
	if err := os.Remove(claims.ObservedStatePath(document)); err != nil {
		t.Fatal(err)
	}

	// Another publication holding the lock refuses without observing.
	held, err := lock.AcquireClaimsPublisher()
	if err != nil {
		t.Fatal(err)
	}
	a.ObserveProcesses = func(context.Context) (procclaims.Observation, error) {
		t.Fatal("observed while another publisher held the lock")
		return procclaims.Observation{}, nil
	}
	check("busy", "claims_publish_busy", contract.ExitRefusal)
	held.Close()

	// An insecure document directory refuses publication.
	if err := os.Chmod(filepath.Dir(document), 0755); err != nil {
		t.Fatal(err)
	}
	a.ObserveProcesses = func(context.Context) (procclaims.Observation, error) { return procclaims.Observation{}, nil }
	check("insecure directory", "claims_publish_failed", contract.ExitOperational)
}

func TestClaimsPublisherDoctorHealth(t *testing.T) {
	f, a, document, argv := claimsPublisherFixture(t, map[string]any{})
	a.SupervisorPaths = func(config.Source) (supervisor.Paths, error) {
		return supervisor.Paths{}, errors.New("fixture has no supervisor paths")
	}
	source := config.Source{Storage: &config.Storage{ClaimsPublisher: &config.ClaimsPublisher{Document: document, CoverageRoots: []string{f.targets}}}}
	health := func() map[string]bool {
		result := map[string]any{"findings": []finding{}}
		env := contract.Envelope{}
		a.addClaimsPublisherHealth(result, source, &env)
		codes := map[string]bool{}
		for _, item := range result["findings"].([]finding) {
			codes[item.Code] = true
		}
		for _, action := range env.NextActions {
			codes[action.Code] = true
		}
		return codes
	}
	if codes := health(); !codes["claims_publisher_not_fresh"] || !codes["claims_publisher_unit_not_loaded"] || !codes["next_storage_publish_claims"] {
		t.Fatalf("absent publisher was quiet: %v", codes)
	}
	a.ObserveProcesses = func(context.Context) (procclaims.Observation, error) { return procclaims.Observation{}, nil }
	if _, exit := runArgv(t, a, argv); exit != contract.ExitOK {
		t.Fatalf("publish exit=%d", exit)
	}
	if codes := health(); codes["claims_publisher_not_fresh"] || !codes["claims_publisher_unit_not_loaded"] {
		t.Fatalf("fresh document: %v", codes)
	}
	// Three refresh intervals later with no run, the document is stale again.
	a.Now = func() time.Time { return f.now.Add(181 * time.Second) }
	if codes := health(); !codes["claims_publisher_not_fresh"] {
		t.Fatalf("stale document was quiet: %v", codes)
	}
	// No publisher prescribed: no findings at all.
	source.Storage.ClaimsPublisher = nil
	if codes := health(); len(codes) != 0 {
		t.Fatalf("findings without a publisher: %v", codes)
	}
}

// loadedDriftSupervisor reports one fixed observation of the claims unit.
type loadedDriftSupervisor struct{ state supervisor.State }

func (f *loadedDriftSupervisor) ID() string { return "supervisor/launchd-user" }
func (f *loadedDriftSupervisor) Derive(_ config.Supervisor, p supervisor.Paths) ([]supervisor.Artifact, error) {
	return []supervisor.Artifact{{Name: "hostctl.test", Path: filepath.Join(p.Home, "unit"), Content: "hostctl-derived-v1\n"}}, nil
}
func (f *loadedDriftSupervisor) Observe(config.Supervisor, supervisor.Paths, []supervisor.Artifact) supervisor.State {
	return f.state
}
func (f *loadedDriftSupervisor) Apply(string, config.Supervisor, supervisor.Paths, []supervisor.Artifact) error {
	return nil
}

func TestClaimsPublisherDoctorDriftNamesSupervisorAction(t *testing.T) {
	f, a, document, argv := claimsPublisherFixture(t, map[string]any{})
	a.ObserveProcesses = func(context.Context) (procclaims.Observation, error) { return procclaims.Observation{}, nil }
	if _, exit := runArgv(t, a, argv); exit != contract.ExitOK {
		t.Fatalf("publish exit=%d", exit)
	}
	a.SupervisorPaths = func(config.Source) (supervisor.Paths, error) {
		return supervisor.Paths{Home: t.TempDir(), Binary: "/bin/hostctl", Config: f.configDir}, nil
	}
	source := config.Source{Storage: &config.Storage{ClaimsPublisher: &config.ClaimsPublisher{Document: document, CoverageRoots: []string{f.targets}}}}
	drift := []supervisor.Drift{{Artifact: "dev.hostctl.storage-claims", Property: "content", Expected: "digest", Actual: "different"}}
	check := func(state supervisor.State, wantFinding, wantAction bool) {
		t.Helper()
		a.Supervisor = &loadedDriftSupervisor{state: state}
		result := map[string]any{"findings": []finding{}}
		env := contract.Envelope{}
		a.addClaimsPublisherHealth(result, source, &env)
		codes := map[string]bool{}
		for _, item := range result["findings"].([]finding) {
			codes[item.Code] = true
		}
		for _, action := range env.NextActions {
			codes[action.Code] = true
		}
		if codes["claims_publisher_not_fresh"] || codes["claims_publisher_unit_not_loaded"] != wantFinding || codes["next_claims_publisher_supervisor"] != wantAction {
			t.Fatalf("state loaded=%v installed=%v drift=%d codes=%v", state.Loaded, state.Installed, len(state.Drift), codes)
		}
	}
	// A loaded unit whose plist drifted is still a critical finding, and the
	// follow-up has to name the supervisor install. A healthy unit stays quiet.
	check(supervisor.State{Available: true, Installed: true, Loaded: true, Drift: drift}, true, true)
	check(supervisor.State{Available: true, Installed: false, Loaded: true, Drift: drift}, true, true)
	check(supervisor.State{Available: true, Installed: true, Loaded: true}, false, false)
}

func TestSupervisorInputsComposeThePublisherOnlyWhenPrescribed(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		a := &App{
			Supervisor: supervisor.New(goos, nil),
			SupervisorPaths: func(config.Source) (supervisor.Paths, error) {
				return supervisor.Paths{Home: "/home/op", Binary: "/opt/hostctl", Config: "/etc/cfg"}, nil
			},
		}
		names := func(storage *config.Storage) []string {
			_, _, _, artifacts, err := a.supervisorInputs(config.Source{Storage: storage})
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, artifact := range artifacts {
				out = append(out, artifact.Name)
			}
			return out
		}
		publisher := &config.ClaimsPublisher{Document: "/state/claims.json", CoverageRoots: []string{"/w"}}
		maintenance := &config.Supervisor{Schedule: config.Schedule{Hour: 4}, PreviousAuthority: config.PreviousAuthority{Unit: "old", Path: "/old"}}
		only := names(&config.Storage{ClaimsPublisher: publisher})
		both := names(&config.Storage{Supervisor: maintenance, ClaimsPublisher: publisher})
		without := names(&config.Storage{Supervisor: maintenance})
		joined := func(v []string) string { return filepath.Join(v...) }
		for _, n := range only {
			if !strings.Contains(n, "storage-claims") {
				t.Fatalf("%s publisher-only derived %v", goos, only)
			}
		}
		if len(both) != len(only)+len(without) || strings.Contains(joined(without), "storage-claims") {
			t.Fatalf("%s composition: only=%v both=%v without=%v", goos, only, both, without)
		}
		if _, _, _, _, err := a.supervisorInputs(config.Source{Storage: &config.Storage{}}); err == nil {
			t.Fatal("no schedule and no publisher derived a unit")
		}
	}
}

// The publisher is given the roots of every class reading its document, and
// only those, so a symlinked class root's spelling can be mapped.
func TestPublisherClassRootsAreTheReadingClassesRoots(t *testing.T) {
	doc := "/state/claims.json"
	storage := &config.Storage{Classes: map[string]config.Class{
		"b":     {ActiveClaim: &config.ActiveClaim{AuthorityID: "hostctl-processes", Document: doc}, Roots: []config.Root{{Path: "/w/alias"}, {Path: "/w/b"}}},
		"a":     {ActiveClaim: &config.ActiveClaim{AuthorityID: "hostctl-processes", Document: doc}, Roots: []config.Root{{Path: "/w/b"}}},
		"other": {ActiveClaim: &config.ActiveClaim{AuthorityID: "orchestrator", Document: "/elsewhere.json"}, Roots: []config.Root{{Path: "/x"}}},
		"none":  {Roots: []config.Root{{Path: "/y"}}},
	}}
	if got := strings.Join(publisherClassRoots(storage, doc), ","); got != "/w/alias,/w/b" {
		t.Fatalf("roots=%s", got)
	}
}
