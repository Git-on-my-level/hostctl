package app

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"github.com/Git-on-my-level/hostctl/internal/contract"
)

// doctorTestApp builds an App whose managed config source lives inside a private
// temp dir, so `config source status` can never reach the real host's.
func doctorTestApp(t *testing.T, now time.Time, hostID string) *App {
	t.Helper()
	sandbox := t.TempDir()
	paths := configsource.Paths{
		Base:     filepath.Join(sandbox, "config-source"),
		Checkout: filepath.Join(sandbox, "config-source", "checkout"),
		State:    filepath.Join(sandbox, "config-source", "state.json"),
	}
	return &App{
		Now:     func() time.Time { return now },
		Sleep:   func(time.Duration) {},
		Storage: &fakeStorage{},
		Host: func() contract.Host {
			evidence := "fixture"
			return contract.Host{ID: &hostID, Basis: "probe", Evidence: &evidence}
		},
		SourcePaths: func() (configsource.Paths, error) { return paths, nil },
	}
}

func doctorRows(t *testing.T, envelope contract.Envelope) map[string]doctorSubsystemResult {
	t.Helper()
	result, ok := envelope.Result.(map[string]any)
	if !ok {
		t.Fatalf("doctor produced no result object: %+v", envelope.Result)
	}
	rows, ok := result["subsystems"].([]doctorSubsystemResult)
	if !ok {
		t.Fatalf("doctor result carries no subsystem rows: %+v", result)
	}
	byName := map[string]doctorSubsystemResult{}
	for _, row := range rows {
		byName[row.Name] = row
	}
	return byName
}

// TestDoctorIsAnAcceptedTopLevelVerb pins the parse half. `hostctl doctor` was
// an argv parse failure whose flat usage line read as though `doctor` were a
// top-level verb that had been mistyped; it is the obvious thing to type, and it
// now parses.
func TestDoctorIsAnAcceptedTopLevelVerb(t *testing.T) {
	a := New()
	request, err := a.Parse([]string{"doctor"})
	if err != nil {
		t.Fatalf("`hostctl doctor` does not parse: %v", err)
	}
	if request.Command != "doctor" {
		t.Fatalf("parsed to %q", request.Command)
	}
	if request, err := a.Parse([]string{"doctor", "--config", "/tmp/x"}); err != nil || request.ConfigPath != "/tmp/x" {
		t.Fatalf("doctor --config did not parse: request=%+v err=%v", request, err)
	}
	// The subsystem grammar is unchanged, and no new argv shape was invented.
	for _, argv := range [][]string{{"doctor", "storage"}, {"storage", "doctor", "doctor"}, {"doctor", "--class", "cache"}} {
		if parsed, err := a.Parse(argv); err == nil {
			t.Errorf("parser accepted %v as %q", argv, parsed.Command)
		}
	}
	// The usage text a parse failure prints must group the per-subsystem verbs
	// under the subsystem they belong to; the flat form is what made `doctor`
	// look like a top-level verb of every subsystem at once.
	_, err = a.Parse([]string{"not-a-command"})
	if err == nil {
		t.Fatal("an unknown command parsed")
	}
	for _, want := range []string{"storage {status", "services {status", "config source {status"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("usage line does not group subsystem verbs (%q missing):\n%s", want, err)
		}
	}
}

// TestDoctorFanOutSeparatesDidNotLookFromFoundNothing is the whole point of the
// command. A host prescribed for storage and nothing else must not report a
// clean bill of health for the classes nobody described, and must not silently
// omit the subsystem this read-only command deliberately refuses to run.
func TestDoctorFanOutSeparatesDidNotLookFromFoundNothing(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	configRoot := t.TempDir()
	appWriteConfig(t, configRoot, appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
	appInitGit(t, configRoot)

	a := doctorTestApp(t, now, hostID)
	envelope, exit := a.Run(Request{Command: "doctor", ConfigPath: configRoot})
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("doctor exit=%d ok=%v errors=%+v", exit, envelope.OK, envelope.Errors)
	}
	if envelope.SideEffectClass != "read_only" {
		t.Fatalf("side_effect_class=%q", envelope.SideEffectClass)
	}
	rows := doctorRows(t, envelope)

	if got := rows["storage"].State; got != "healthy" {
		t.Errorf("storage=%q want healthy (reason %v codes %v)", got, rows["storage"].Reason, rows["storage"].ErrorCodes)
	}
	// The fixture prescribes storage only. Every other class was looked up and
	// found unprescribed: an answer, and never `healthy`.
	for _, name := range []string{"services", "packages", "managed-files"} {
		row := rows[name]
		if row.State != "not_configured" {
			t.Errorf("%s=%q want not_configured (exit %v codes %v)", name, row.State, row.Exit, row.ErrorCodes)
		}
		if row.Reason == nil || *row.Reason == "" {
			t.Errorf("%s gave no reason for not_configured", name)
		}
	}
	// secrets doctor is local_operational_write; it is declared, skipped, and
	// says so. Omitting it would be the same collapse in a different costume.
	secrets := rows["secrets"]
	if secrets.State != "not_evaluated" || secrets.Exit != nil {
		t.Errorf("secrets=%+v want not_evaluated with a null exit", secrets)
	}
	if secrets.Reason == nil || !strings.Contains(*secrets.Reason, "local_operational_write") {
		t.Errorf("secrets did not say why it was skipped: %+v", secrets.Reason)
	}
	// No prescription source is enrolled in the sandbox, so config-source is
	// not_configured rather than unhealthy.
	if got := rows["config-source"].State; got != "not_configured" {
		t.Errorf("config-source=%q want not_configured", got)
	}

	result := envelope.Result.(map[string]any)
	if got := result["state"]; got != "healthy" {
		t.Errorf("state=%v want healthy: an excluded subsystem must not colour the verdict", got)
	}
	// ...but the verdict must say exactly what it is a verdict about.
	covers, _ := result["verdict_covers"].([]string)
	if !reflect.DeepEqual(covers, []string{"storage"}) {
		t.Errorf("verdict_covers=%v want [storage]", covers)
	}
	excludes, _ := result["verdict_excludes"].([]map[string]any)
	excluded := map[string]string{}
	for _, item := range excludes {
		name, _ := item["name"].(string)
		state, _ := item["state"].(string)
		excluded[name] = state
	}
	want := map[string]string{"config-source": "not_configured", "services": "not_configured", "packages": "not_configured", "managed-files": "not_configured", "secrets": "not_evaluated"}
	if !reflect.DeepEqual(excluded, want) {
		t.Errorf("verdict_excludes=%v want %v", excluded, want)
	}
	if result["read_only"] != true {
		t.Errorf("read_only=%v", result["read_only"])
	}
	if len(envelope.Warnings) != 0 {
		t.Errorf("a healthy fan-out produced warnings: %+v", envelope.Warnings)
	}
}

// TestDoctorRelaysASubsystemWarning proves a warning raised inside a subsystem
// still reaches a consumer that reads only the top-level envelope, and does not
// turn the fan-out into a refusal.
func TestDoctorRelaysASubsystemWarning(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	configRoot := t.TempDir()
	// warn_free_gib above the fake adapter's 500 GiB free, critical below it.
	contents := strings.Replace(appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), ""),
		`"warn_free_gib":300`, `"warn_free_gib":600`, 1)
	appWriteConfig(t, configRoot, contents)
	appInitGit(t, configRoot)

	a := doctorTestApp(t, now, hostID)
	envelope, exit := a.Run(Request{Command: "doctor", ConfigPath: configRoot})
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("a warning made the fan-out refuse: exit=%d errors=%+v", exit, envelope.Errors)
	}
	relayed := false
	for _, warning := range envelope.Warnings {
		if warning.Code == "storage_warn_free_space" {
			relayed = true
		}
	}
	if !relayed {
		t.Fatalf("the subsystem warning did not reach the fan-out envelope: %+v", envelope.Warnings)
	}
	rows := doctorRows(t, envelope)
	if rows["storage"].State != "healthy" || !hasCode(rows["storage"].WarningCodes, "storage_warn_free_space") {
		t.Fatalf("storage row=%+v", rows["storage"])
	}
}

// TestDoctorReportsAnUnhealthySubsystemAndPointsAtIt covers the refusal path:
// one unhealthy subsystem, the worst state as the verdict, and a next action
// naming the subsystem doctor that produced it.
func TestDoctorReportsAnUnhealthySubsystemAndPointsAtIt(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	configRoot := t.TempDir()
	// critical_free_gib above the fake adapter's 500 GiB free makes storage
	// doctor refuse.
	contents := appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), "")
	contents = strings.Replace(contents, `"critical_free_gib":150`, `"critical_free_gib":900`, 1)
	appWriteConfig(t, configRoot, contents)
	appInitGit(t, configRoot)

	a := doctorTestApp(t, now, hostID)
	envelope, exit := a.Run(Request{Command: "doctor", ConfigPath: configRoot})
	if exit != contract.ExitRefusal || envelope.OK {
		t.Fatalf("doctor exit=%d ok=%v want refusal", exit, envelope.OK)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "doctor_subsystem_not_healthy" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
	unhealthy, _ := envelope.Errors[0].Details["unhealthy"].([]string)
	if !reflect.DeepEqual(unhealthy, []string{"storage"}) {
		t.Fatalf("details.unhealthy=%v want [storage]", unhealthy)
	}
	rows := doctorRows(t, envelope)
	if rows["storage"].State != "unhealthy" {
		t.Fatalf("storage=%+v", rows["storage"])
	}
	if !hasCode(rows["storage"].ErrorCodes, "storage_prescription_drift") {
		t.Fatalf("storage row dropped its subsystem error codes: %v", rows["storage"].ErrorCodes)
	}
	result := envelope.Result.(map[string]any)
	if result["state"] != "unhealthy" {
		t.Fatalf("state=%v", result["state"])
	}
	pointed := false
	for _, action := range envelope.NextActions {
		if action.Code != "next_subsystem_doctor" {
			continue
		}
		argv, _ := action.Details["argv"].([]string)
		// The diagnostic must reproduce the explicit prescription under test,
		// not silently resolve the host's default source (SPEC §7).
		if action.Details["subsystem"] == "storage" && reflect.DeepEqual(argv, []string{"hostctl", "storage", "doctor", "--config", configRoot}) {
			pointed = true
		}
	}
	if !pointed {
		t.Fatalf("no next action pointed at the subsystem doctor that refused: %+v", envelope.NextActions)
	}
}

// TestDoctorWithNoPrescriptionRefusesRatherThanReportingHealth pins the
// motivating shape: a green run that judged nothing is not a healthy host.
func TestDoctorWithNoPrescriptionRefusesRatherThanReportingHealth(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	empty := filepath.Join(t.TempDir(), "no-such-config")

	a := doctorTestApp(t, now, hostID)
	envelope, exit := a.Run(Request{Command: "doctor", ConfigPath: empty})
	if exit != contract.ExitConfig || envelope.OK {
		t.Fatalf("doctor exit=%d ok=%v want config refusal", exit, envelope.OK)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "doctor_no_prescription" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
	result := envelope.Result.(map[string]any)
	if result["state"] != "not_configured" {
		t.Fatalf("state=%v want not_configured", result["state"])
	}
	if covers, _ := result["verdict_covers"].([]string); len(covers) != 0 {
		t.Fatalf("verdict_covers=%v want empty", covers)
	}
	if len(envelope.NextActions) == 0 {
		t.Fatal("a refusal named no next action")
	}
}

// TestDoctorMutatesNothing is the read-only proof at the app level; the real
// binary is covered by TestRealBinaryReadOnlyCommandsMutateNothing, which picks
// `doctor` up from the contract table automatically.
func TestDoctorMutatesNothing(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	configRoot := t.TempDir()
	appWriteConfig(t, configRoot, appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
	appInitGit(t, configRoot)
	before := appSnapshot(t, configRoot)

	a := doctorTestApp(t, now, hostID)
	if _, exit := a.Run(Request{Command: "doctor", ConfigPath: configRoot}); exit != contract.ExitOK {
		t.Fatalf("doctor exit=%d", exit)
	}
	if after := appSnapshot(t, configRoot); after != before {
		t.Fatalf("doctor mutated config\nbefore=%s\nafter=%s", before, after)
	}
}

// TestDoctorUnhealthyEnrolledSourceDoesNotExitSuccess is the --config path
// that other class doctors do not fail closed for: an explicit healthy
// prescription still inspects the enrolled managed source, which exits 0 for
// every condition. A dirty, malformed, or unsynchronised enrolled source is an
// unhealthy verdict and must refuse, not fold that 0 into ok.
func TestDoctorUnhealthyEnrolledSourceDoesNotExitSuccess(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	configRoot := t.TempDir()
	appWriteConfig(t, configRoot, appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
	appInitGit(t, configRoot)

	a := doctorTestApp(t, now, hostID)
	paths, err := a.SourcePaths()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Base, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.State, []byte(`{"schema_version":"broken"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	envelope, exit := a.Run(Request{Command: "doctor", ConfigPath: configRoot})
	if exit != contract.ExitRefusal || envelope.OK {
		t.Fatalf("doctor exit=%d ok=%v want refusal for an unhealthy enrolled source", exit, envelope.OK)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "doctor_subsystem_not_healthy" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
	unhealthy, _ := envelope.Errors[0].Details["unhealthy"].([]string)
	if !reflect.DeepEqual(unhealthy, []string{"config-source"}) {
		t.Fatalf("details.unhealthy=%v want [config-source]", unhealthy)
	}
	rows := doctorRows(t, envelope)
	if rows["config-source"].State != "unhealthy" {
		t.Fatalf("config-source=%+v", rows["config-source"])
	}
	if rows["config-source"].Exit == nil || *rows["config-source"].Exit != contract.ExitOK {
		t.Fatalf("config-source must still report the subsystem's own exit 0: %+v", rows["config-source"])
	}
	if rows["storage"].State != "healthy" {
		t.Fatalf("explicit --config storage=%+v want healthy", rows["storage"])
	}
	result := envelope.Result.(map[string]any)
	if result["state"] != "unhealthy" {
		t.Fatalf("state=%v want unhealthy", result["state"])
	}
}

// TestDoctorFoldsSubsystemExitsBySpecSeverity pins the exit rule: SPEC §8's
// "most severe outcome in the order 5, 3, 4, 2, 1", applied to the subsystem
// exits that produced a verdict.
func TestDoctorFoldsSubsystemExitsBySpecSeverity(t *testing.T) {
	for _, test := range []struct {
		name  string
		exits []int
		want  int
	}{
		{"all healthy", []int{0, 0, 0}, contract.ExitOK},
		{"none", nil, contract.ExitOK},
		{"refusal alone", []int{0, 2}, contract.ExitRefusal},
		{"operational beats refusal", []int{2, 5, 0}, contract.ExitOperational},
		{"config beats refusal", []int{2, 4}, contract.ExitConfig},
		{"partial beats config", []int{4, 3, 2}, contract.ExitPartial},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := doctorFoldExits(test.exits); got != test.want {
				t.Fatalf("fold(%v)=%d want %d", test.exits, got, test.want)
			}
		})
	}
}

func hasCode(codes []string, want string) bool {
	for _, code := range codes {
		if code == want {
			return true
		}
	}
	return false
}
