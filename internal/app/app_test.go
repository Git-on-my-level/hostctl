package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/darwinapfs"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/storage/review"
)

type fakeStorage struct {
	calls     int
	adapterID string
	// backingPool, when set, is reported behind the measured capacity. A pool
	// with a nil FreeBytes is the thin-provisioned case: the adapter knows the
	// pool is there and could not measure what is left in it.
	backingPool *model.Pool
}

func (f *fakeStorage) AdapterID() string {
	if f.adapterID != "" {
		return f.adapterID
	}
	return darwinapfs.AdapterID
}

func (f *fakeStorage) Observe() (model.Observation, error) {
	t := time.Date(2026, 8, 18, 12, 0, f.calls, 0, time.UTC)
	f.calls++
	uuid := "container-uuid"
	mount := "/"
	volumeUUID := "volume-uuid"
	volumeUsed := int64(100 << 30)
	fsType := "apfs"
	kind, reference := "apfs_container", "disk3"
	if f.AdapterID() == "storage/linux-fs" {
		kind, reference, fsType = "filesystem", "253:0", "ext4"
	}
	return model.Observation{AdapterID: f.AdapterID(), AdapterVersion: darwinapfs.AdapterVersion, ObservedAt: t.Format(time.RFC3339Nano), CapacityKind: kind, CapacityReference: reference, CapacityUUID: &uuid, TotalBytes: 1000 << 30, FreeBytes: 500 << 30, UsedBytes: 500 << 30, AllocationUnit: 4096, Devices: []model.Device{{DeviceIdentifier: "disk3s1", UUID: &volumeUUID, Name: "Root", MountPoint: &mount, FilesystemType: &fsType, UsedBytes: &volumeUsed}}, BackingPool: f.backingPool, Evidence: []string{"fixture"}}, nil
}

func TestPlatformAdaptersShareCommandAndResultShape(t *testing.T) {
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	wantKeys := map[string][]string{
		"context":              {"config_pointer", "config_source", "host_summary", "human_gates", "prescriptions", "runtime_lock", "service_orientation"},
		"capabilities.storage": {"adapter", "capabilities", "class", "requirements"},
		"storage.status":       {"adapter", "capacity", "growth", "growth_history", "headroom"},
		"storage.inventory":    {"adapter", "capacity", "devices", "observed_at"},
	}
	for _, adapterID := range []string{"storage/darwin-apfs", "storage/linux-fs"} {
		t.Run(adapterID, func(t *testing.T) {
			hostID := strings.TrimPrefix(adapterID, "storage/") + ":fixture"
			for command, keys := range wantKeys {
				storage := &fakeStorage{adapterID: adapterID}
				a := &App{Now: func() time.Time { return now }, Sleep: func(time.Duration) {}, Storage: storage, Host: func() contract.Host { return contract.Host{ID: &hostID, Basis: "probe"} }}
				envelope, exit := a.Run(Request{Command: command, ConfigPath: filepath.Join(t.TempDir(), "absent")})
				if exit != contract.ExitOK || !envelope.OK || envelope.Command != command || envelope.SideEffectClass != "read_only" {
					t.Fatalf("command=%s exit=%d envelope=%+v", command, exit, envelope)
				}
				result := envelope.Result.(map[string]any)
				got := make([]string, 0, len(result))
				for key := range result {
					got = append(got, key)
				}
				sort.Strings(got)
				if !reflect.DeepEqual(got, keys) {
					t.Fatalf("command=%s keys=%v want=%v", command, got, keys)
				}
			}
		})
	}
}

func TestSchemaReportsAcceptedPrescriptionVersions(t *testing.T) {
	now := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	a := &App{Now: func() time.Time { return now }, Host: func() contract.Host { return contract.Host{} }}
	envelope, exit := a.Run(Request{Command: "schema", ConfigPath: filepath.Join(t.TempDir(), "absent")})
	if exit != contract.ExitOK || envelope.SideEffectClass != "read_only" {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	result := envelope.Result.(map[string]any)
	versions, ok := result["accepted_schema_versions"].(map[string]any)
	if !ok || !reflect.DeepEqual(versions["storage"], config.AcceptedStorageSchemaVersions()) {
		t.Fatalf("accepted_schema_versions=%#v", result["accepted_schema_versions"])
	}
}

// fixtureNow is the evaluation clock for tests that build a real tree on disk and
// then age-gate it. It must be later than the ctime of files the test just created:
// age.source "self" takes max(mtime, ctime), and os.Chtimes cannot move ctime
// backwards, so a clock pinned to a fixed past date makes every fixture entry
// "newer than now" and nothing is ever eligible. Pinning a fixed *future* date
// rots the suite the moment wall-clock passes it.
func fixtureNow() time.Time {
	return time.Now().UTC().Truncate(time.Second).Add(24 * time.Hour)
}

func TestV2HostFixturesParseAndEvaluate(t *testing.T) {
	now := fixtureNow()
	for _, fixture := range []string{"storage-m5-v2.json", "storage-m4-air-v2.json", "storage-linux-v2.json"} {
		t.Run(fixture, func(t *testing.T) {
			target := t.TempDir()
			prepareHostFixture(t, target, fixture)
			ageFixtureTree(t, target, now)
			data, err := os.ReadFile(filepath.Join("testdata", fixture))
			if err != nil {
				t.Fatal(err)
			}
			contents := strings.ReplaceAll(string(data), "__ROOT__", target)
			configRoot := t.TempDir()
			appWriteConfig(t, configRoot, contents)
			appInitGit(t, configRoot)
			host := "darwin:LIVE"
			if fixture == "storage-linux-v2.json" {
				host = "linux:LIVE"
			}
			source := config.Resolve(configRoot, &host, now)
			if source.Identity.State != "ready" || source.Storage == nil {
				t.Fatalf("fixture did not parse: %+v", source.Identity)
			}
			reports := evaluateClassesContext(context.Background(), source.Storage, now, nil)
			if len(reports) != len(source.Storage.Classes) {
				t.Fatalf("evaluated %d classes want %d", len(reports), len(source.Storage.Classes))
			}
			for name, report := range reports {
				if report.State != "healthy" {
					t.Fatalf("class %s state=%s report=%+v", name, report.State, report)
				}
			}
			if fixture == "storage-m4-air-v2.json" {
				if reports["tier1_artifacts"].EligibleCandidates != 1 {
					t.Fatalf("Git sentinel class eligible_candidates=%d", reports["tier1_artifacts"].EligibleCandidates)
				}
				for _, retained := range reports["tier4_identities"].Retained {
					if retained.Identifier == "com.omi.omi-beta156-deadzone" && retained.Reason == "exact_pin" {
						t.Fatal("exact pin used substring matching")
					}
				}
			}
			if fixture == "storage-linux-v2.json" {
				report := reports["linux_ephemeral"]
				if report.DiscoveredCandidates != 4 || report.MatchedCandidates != 3 || report.EligibleCandidates != 3 {
					t.Fatalf("Linux bounded discovery counts=%d/%d/%d", report.DiscoveredCandidates, report.MatchedCandidates, report.EligibleCandidates)
				}
				outside := filepath.Join(target, "outside")
				for _, candidate := range report.Candidates {
					if candidate.Path == outside || strings.HasPrefix(candidate.Path, outside+string(filepath.Separator)) {
						t.Fatalf("bounded discovery followed symlink outside root: %+v", candidate)
					}
				}
			}
		})
	}
}

// ageFixtureTree gives every fixture entry a deterministic mtime relative to the
// evaluation clock. Without it the fixtures inherit wall-clock mtimes, which are in
// the future whenever the suite runs after the pinned instant, and a future mtime
// fails even a zero-hour age gate. tier4 keeps one entry newest so keep_most_recent
// ranking stays deterministic.
func ageFixtureTree(t *testing.T, root string, now time.Time) {
	t.Helper()
	aged := now.Add(-72 * time.Hour)
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		return os.Chtimes(path, aged, aged)
	}); err != nil {
		t.Fatal(err)
	}
	newest := filepath.Join(root, "tier4", "recent")
	if _, err := os.Stat(newest); err == nil {
		stamp := now.Add(-time.Hour)
		if err := os.Chtimes(newest, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
}

func prepareHostFixture(t *testing.T, root, fixture string) {
	t.Helper()
	if fixture == "storage-linux-v2.json" {
		linuxRoot := filepath.Join(root, "linux")
		for _, path := range []string{filepath.Join(linuxRoot, "cache-apt"), filepath.Join(linuxRoot, "marked"), filepath.Join(linuxRoot, "protected", "cache-hidden")} {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(linuxRoot, "marked", "HOSTCTL_DISPOSABLE"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(root, "outside")
		if err := os.Mkdir(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(linuxRoot, "cache-link")); err != nil {
			t.Fatal(err)
		}
		return
	}
	if fixture == "storage-m5-v2.json" {
		for _, path := range []string{filepath.Join(root, "m5", "cache-one"), filepath.Join(root, "m5", "marked")} {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(root, "m5", "marked", ".macctl-disposable"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, name := range []string{"tier1", "tier2", "tier3", "tier4", "tier5"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	worktree := filepath.Join(root, "tier1", "worktree")
	for _, path := range []string{filepath.Join(worktree, ".build"), filepath.Join(worktree, "node_modules")} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		".gitignore":                   ".build/\nnode_modules/\n",
		"Package.swift":                "// fixture\n",
		"package.json":                 "{}\n",
		"package-lock.json":            "{}\n",
		"node_modules/DISK_SPACE_KEEP": "",
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(worktree, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	appInitGit(t, worktree)
	if err := os.Mkdir(filepath.Join(root, "tier2", "protected"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tier2", "protected", "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "tier3", "container"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"com.omi.omi-beta", "com.omi.omi-beta156-deadzone", "recent"} {
		if err := os.Mkdir(filepath.Join(root, "tier4", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// fixtureDarwinGates is a test-only Darwin gate fixture whose open-handle probe
// answers closed-world and whose process-claim scan is unset, so live process
// table churn on a busy host never decides tests whose subject is something
// else. Production Darwin adapters come from darwinapfs.New and run both lsof
// and the live kernel process scan.
func fixtureDarwinGates() *darwinapfs.Adapter {
	return &darwinapfs.Adapter{
		ApplyRunner:           darwinapfs.ExecApplyProbeRunner{},
		ApplyToolProbe:        func(context.Context, string) error { return nil },
		Now:                   time.Now,
		Timeout:               30 * time.Second,
		DirectoryProbeTimeout: 60 * time.Second,
		OpenHandleProbe: func(context.Context, string, bool) model.ApplySafety {
			return model.ApplySafety{Safe: true, Code: "open_handle_probe_clear", Detail: "fixture has no open handles"}
		},
	}
}

func (f *fakeStorage) Growth(start, end model.Observation) (model.Growth, error) {
	return darwinapfs.New().Growth(start, end)
}
func (f *fakeStorage) Capabilities(o *model.Observation, err error, now time.Time) contract.CapabilitySet {
	return fixtureDarwinGates().Capabilities(o, err, now)
}

// TestDoctorStatesWhenAPoolBehindTheCapacityWasNotMeasured covers the case that
// dogfooding pve1 raised: the Linux adapter reports an LVM thin pool as the
// authority behind the root filesystem and deliberately does not claim to know
// its free space. Doctor judges the filesystem reading, which on a thin volume
// is not what gates a write, so a verdict that says nothing about the pool is a
// partial verdict presented as a whole one. Reported as information, not as
// unhealthy: an input that could not be judged is not a finding that the host is
// sick.
func TestDoctorStatesWhenAPoolBehindTheCapacityWasNotMeasured(t *testing.T) {
	storage := &config.Storage{}
	storage.Headroom.WarnFreeGiB = 20
	storage.Headroom.CriticalFreeGiB = 8
	storage.Headroom.GrowthWarnGiBHour = 5
	growth := model.Growth{BytesPerHour: 0, WindowSeconds: 600, Quality: "measured"}
	unmeasured := model.Observation{
		FreeBytes:         500 << 30,
		CapacityKind:      "filesystem",
		CapacityReference: "252:1",
		BackingPool:       &model.Pool{Kind: "lvm_thin_pool", Reference: "pve/data"},
	}
	result, healthy := doctorResult(unmeasured, growth, storage, map[string]storageeval.Report{}, nil)
	if !healthy {
		t.Fatal("an unmeasured pool made doctor call the host unhealthy")
	}
	findings := result["findings"].([]finding)
	if len(findings) != 1 || findings[0].Code != "storage_backing_pool_unmeasured" || findings[0].Severity != "information" {
		t.Fatalf("findings=%+v", findings)
	}
	if got := findings[0].Evidence["pool_reference"]; got != "pve/data" {
		t.Fatalf("finding did not name the pool it could not measure: %+v", findings[0])
	}
	// A pool whose free space IS known needs no such statement: the number is in
	// status and the verdict is not hiding anything.
	free := int64(64 << 30)
	measured := unmeasured
	measured.BackingPool = &model.Pool{Kind: "lvm_volume_group", Reference: "pve", FreeBytes: &free}
	if result, _ = doctorResult(measured, growth, storage, map[string]storageeval.Report{}, nil); len(result["findings"].([]finding)) != 0 {
		t.Fatalf("a measured pool still produced a finding: %+v", result["findings"])
	}
	// Neither does a capacity that is its own pool, which is how APFS reports.
	sameDomain := unmeasured
	sameDomain.CapacityReference = "disk3"
	sameDomain.BackingPool = &model.Pool{Kind: "apfs_container", Reference: "disk3"}
	if result, _ = doctorResult(sameDomain, growth, storage, map[string]storageeval.Report{}, nil); len(result["findings"].([]finding)) != 0 {
		t.Fatalf("a capacity that is its own backing pool produced a finding: %+v", result["findings"])
	}
}

func TestDoctorShortNoisyGrowthCannotRaiseWarning(t *testing.T) {
	storage := &config.Storage{}
	storage.Headroom.WarnFreeGiB = 300
	storage.Headroom.CriticalFreeGiB = 150
	storage.Headroom.GrowthWarnGiBHour = 8
	observation := model.Observation{FreeBytes: 500 << 30}
	growth := model.Growth{BytesPerHour: 58 << 30, WindowSeconds: 1.151, Quality: "short_noisy"}
	result, healthy := doctorResult(observation, growth, storage, map[string]storageeval.Report{}, nil)
	if !healthy {
		t.Fatal("short noisy growth made doctor unhealthy")
	}
	findings := result["findings"].([]finding)
	if len(findings) != 1 || findings[0].Code != "storage_growth_rate_noisy_high" || findings[0].Severity != "information" {
		t.Fatalf("findings=%+v", findings)
	}
	if !strings.Contains(findings[0].Message, "too short") {
		t.Fatalf("finding did not explain threshold was unevaluable: %+v", findings[0])
	}
}

// TestDoctorVerdictIsDerivedFromSeverityAlone pins the rule itself, separately
// from any finding that produces it: severity decides the verdict, so a finding
// added later cannot quietly invent a third answer.
func TestDoctorVerdictIsDerivedFromSeverityAlone(t *testing.T) {
	for _, test := range []struct {
		name         string
		findings     []finding
		wantCritical bool
		wantWarned   []string
	}{
		{name: "no findings", wantWarned: nil},
		{name: "information alone", findings: []finding{{Code: "a", Severity: "information"}}, wantWarned: nil},
		{name: "warning alone", findings: []finding{{Code: "a", Severity: "warning"}}, wantWarned: []string{"a"}},
		{name: "critical alone", findings: []finding{{Code: "a", Severity: "critical"}}, wantCritical: true, wantWarned: nil},
		{
			name:         "one critical among warnings still refuses, and the warnings are still reported",
			findings:     []finding{{Code: "a", Severity: "warning"}, {Code: "b", Severity: "critical"}, {Code: "c", Severity: "warning"}, {Code: "d", Severity: "information"}},
			wantCritical: true,
			wantWarned:   []string{"a", "c"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			critical, warned := doctorVerdict(test.findings)
			if critical != test.wantCritical {
				t.Fatalf("critical=%v want %v", critical, test.wantCritical)
			}
			codes := []string{}
			for _, item := range warned {
				codes = append(codes, item.Code)
			}
			want := test.wantWarned
			if want == nil {
				want = []string{}
			}
			if !reflect.DeepEqual(codes, want) {
				t.Fatalf("warned=%v want %v", codes, want)
			}
		})
	}
}

// TestDoctorWarningIsNotARefusal is the regression this commit exists for.
//
// Observed on a real host: free space between the prescription's warning floor
// and its critical floor, every policy class healthy, nothing else wrong, and
// `storage doctor` exiting 2 with ok:false and an empty next_actions array. A
// refusal that a caller has to learn to ignore is worse than no refusal, and it
// had already forced a "do not page on exit 2" note into a downstream tool's
// contract.
func TestDoctorWarningIsNotARefusal(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	// The fake adapter reports 500 GiB free, so the floors are placed around it.
	run := func(t *testing.T, warnGiB, criticalGiB int) (contract.Envelope, int) {
		t.Helper()
		configRoot := t.TempDir()
		contents := appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), "")
		contents = strings.Replace(contents, `"warn_free_gib":300`, fmt.Sprintf(`"warn_free_gib":%d`, warnGiB), 1)
		contents = strings.Replace(contents, `"critical_free_gib":150`, fmt.Sprintf(`"critical_free_gib":%d`, criticalGiB), 1)
		appWriteConfig(t, configRoot, contents)
		appInitGit(t, configRoot)
		a := &App{Now: func() time.Time { return now }, Sleep: func(time.Duration) {}, Storage: &fakeStorage{}, Host: func() contract.Host {
			evidence := "fixture"
			return contract.Host{ID: &hostID, Basis: "probe", Evidence: &evidence}
		}}
		return a.Run(Request{Command: "storage.doctor", ConfigPath: configRoot})
	}

	t.Run("warning only succeeds and reports the finding", func(t *testing.T) {
		envelope, exit := run(t, 600, 150)
		if exit != contract.ExitOK || !envelope.OK {
			t.Fatalf("warning-only doctor exit=%d ok=%v errors=%+v", exit, envelope.OK, envelope.Errors)
		}
		if len(envelope.Errors) != 0 {
			t.Fatalf("a warning produced errors: %+v", envelope.Errors)
		}
		result := envelope.Result.(map[string]any)
		if result["healthy"] != true {
			t.Fatalf("healthy=%v want true (findings %+v)", result["healthy"], result["findings"])
		}
		item, ok := lookupFinding(result["findings"].([]finding), "storage_warn_free_space")
		if !ok || item.Severity != "warning" {
			t.Fatalf("findings=%+v want one warning storage_warn_free_space", result["findings"])
		}
		// The finding has to reach a consumer that reads only the envelope.
		echoed := false
		for _, warning := range envelope.Warnings {
			if warning.Code == "storage_warn_free_space" {
				echoed = true
				if warning.Details["threshold_bytes"] != item.Evidence["threshold_bytes"] {
					t.Fatalf("echoed warning dropped its evidence: %+v", warning)
				}
			}
		}
		if !echoed {
			t.Fatalf("warning finding was not echoed in envelope.warnings: %+v", envelope.Warnings)
		}
	})

	t.Run("critical still refuses and still says what to do next", func(t *testing.T) {
		envelope, exit := run(t, 950, 900)
		if exit != contract.ExitRefusal || envelope.OK {
			t.Fatalf("critical doctor exit=%d ok=%v", exit, envelope.OK)
		}
		if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "storage_prescription_drift" {
			t.Fatalf("errors=%+v", envelope.Errors)
		}
		result := envelope.Result.(map[string]any)
		if result["healthy"] != false {
			t.Fatalf("healthy=%v want false", result["healthy"])
		}
		if _, ok := lookupFinding(result["findings"].([]finding), "storage_critical_free_space"); !ok {
			t.Fatalf("findings=%+v", result["findings"])
		}
		assertRefusalNamesANextAction(t, envelope)
	})
}

// assertRefusalNamesANextAction pins the second half of the contract: an
// envelope a caller cannot act on is not a refusal, it is a dead end.
func assertRefusalNamesANextAction(t *testing.T, envelope contract.Envelope) {
	t.Helper()
	if len(envelope.NextActions) == 0 {
		t.Fatalf("refusal envelope carries no next_actions: %+v", envelope)
	}
	for _, action := range envelope.NextActions {
		argv, ok := action.Details["argv"].([]string)
		if !ok || len(argv) == 0 || argv[0] != "hostctl" {
			t.Fatalf("next action %q has no executable argv: %+v", action.Code, action)
		}
	}
}

// nextActionArgv returns the argv of the first next action with this code, or
// nil when the envelope suggests no such action.
func nextActionArgv(envelope contract.Envelope, code string) []string {
	for _, action := range envelope.NextActions {
		if action.Code == code {
			argv, _ := action.Details["argv"].([]string)
			return argv
		}
	}
	return nil
}

func TestDoctorReportsObservedCrossClassPathOverlap(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	observation := model.Observation{FreeBytes: 500 << 30}
	growth := model.Growth{BytesPerHour: 0, WindowSeconds: 600, Quality: "measured"}

	t.Run("shared path is reported once per class pair", func(t *testing.T) {
		target, configRoot := overlapFixture(t, now, hostID, "shared-*", "shared-*", 1)
		source := overlapReadySource(t, configRoot, hostID, now)
		reports := evaluateClassesContext(context.Background(), source.Storage, now, nil)
		result, healthy := doctorResult(observation, growth, source.Storage, reports, nil)
		if healthy {
			t.Fatal("observed overlap left doctor healthy")
		}
		item := mustOverlapFinding(t, result["findings"].([]finding))
		// Critical, not warning. The verdict is now derived from severity
		// alone, so the label has to mean what the finding does: SPEC §6 calls
		// a cross-class overlap a prescription defect that validation MUST
		// reject where it can state it, and this branch reports the remainder
		// that only discovery can see. Reporting the observed form more quietly
		// than validation rejects the stated form would be backwards. The
		// verdict for this finding is unchanged by that relabelling: it refused
		// before and it refuses now.
		if item.Severity != "critical" {
			t.Fatalf("severity=%s want critical", item.Severity)
		}
		classes, _ := item.Evidence["classes"].([]string)
		if !reflect.DeepEqual(classes, []string{"broad", "nested"}) {
			t.Fatalf("classes=%v", classes)
		}
		shared := filepath.Join(target, "outer", "inner", "shared-00")
		if item.Evidence["path_count"] != 1 || !reflect.DeepEqual(item.Evidence["sample_paths"], []string{shared}) {
			t.Fatalf("evidence=%+v", item.Evidence)
		}
		if item.Evidence["sample_truncated"] != false {
			t.Fatalf("single path was marked truncated: %+v", item.Evidence)
		}
		if !strings.Contains(item.Message, "broad") || !strings.Contains(item.Message, "nested") || !strings.Contains(item.Message, shared) {
			t.Fatalf("message did not name both classes and the path: %s", item.Message)
		}
	})

	t.Run("disjoint matched sets produce no finding", func(t *testing.T) {
		_, configRoot := overlapFixture(t, now, hostID, "other-*", "shared-*", 1)
		source := overlapReadySource(t, configRoot, hostID, now)
		reports := evaluateClassesContext(context.Background(), source.Storage, now, nil)
		if reports["broad"].MatchedCandidates == 0 || reports["nested"].MatchedCandidates == 0 {
			t.Fatalf("fixture classes did not match: broad=%+v nested=%+v", reports["broad"], reports["nested"])
		}
		result, healthy := doctorResult(observation, growth, source.Storage, reports, nil)
		if !healthy {
			t.Fatalf("disjoint classes made doctor unhealthy: %+v", result["findings"])
		}
		if _, ok := lookupFinding(result["findings"].([]finding), "storage_cross_class_path_overlap"); ok {
			t.Fatalf("disjoint classes still overlapped: %+v", result["findings"])
		}
	})

	t.Run("many shared paths are sampled and say so", func(t *testing.T) {
		count := overlapPathSampleLimit + 4
		_, configRoot := overlapFixture(t, now, hostID, "shared-*", "shared-*", count)
		source := overlapReadySource(t, configRoot, hostID, now)
		reports := evaluateClassesContext(context.Background(), source.Storage, now, nil)
		result, healthy := doctorResult(observation, growth, source.Storage, reports, nil)
		if healthy {
			t.Fatal("truncated overlap left doctor healthy")
		}
		item := mustOverlapFinding(t, result["findings"].([]finding))
		if item.Evidence["path_count"] != count || item.Evidence["sample_limit"] != overlapPathSampleLimit || item.Evidence["sample_truncated"] != true {
			t.Fatalf("evidence=%+v", item.Evidence)
		}
		sample, _ := item.Evidence["sample_paths"].([]string)
		if len(sample) != overlapPathSampleLimit {
			t.Fatalf("sample len=%d want %d", len(sample), overlapPathSampleLimit)
		}
		if !strings.Contains(item.Message, "sample truncated after") {
			t.Fatalf("truncated sample was silent: %s", item.Message)
		}
	})
}

func TestDoctorObservedCrossClassOverlapMutatesNothing(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	target, configRoot := overlapFixture(t, now, hostID, "shared-*", "shared-*", 1)
	beforeTarget, beforeConfig := appSnapshot(t, target), appSnapshot(t, configRoot)
	a := &App{Now: func() time.Time { return now }, Sleep: func(time.Duration) {}, Storage: &fakeStorage{}, Host: func() contract.Host {
		evidence := "fixture"
		return contract.Host{ID: &hostID, Basis: "probe", Evidence: &evidence}
	}}
	envelope, exit := a.Run(Request{Command: "storage.doctor", ConfigPath: configRoot})
	if exit != contract.ExitRefusal {
		t.Fatalf("exit=%d want %d envelope=%+v", exit, contract.ExitRefusal, envelope)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "storage_prescription_drift" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
	result := envelope.Result.(map[string]any)
	_ = mustOverlapFinding(t, result["findings"].([]finding))
	assertRefusalNamesANextAction(t, envelope)
	if after := appSnapshot(t, target); after != beforeTarget {
		t.Fatalf("doctor mutated targets\nbefore=%s\nafter=%s", beforeTarget, after)
	}
	if after := appSnapshot(t, configRoot); after != beforeConfig {
		t.Fatalf("doctor mutated config\nbefore=%s\nafter=%s", beforeConfig, after)
	}
}

func overlapFixture(t *testing.T, now time.Time, hostID, broadGlob, nestedGlob string, sharedCount int) (target, configRoot string) {
	t.Helper()
	target = t.TempDir()
	broadRoot := filepath.Join(target, "outer")
	nestedRoot := filepath.Join(broadRoot, "inner")
	if err := os.MkdirAll(nestedRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(nestedRoot, "other-00"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < sharedCount; i++ {
		if err := os.Mkdir(filepath.Join(nestedRoot, fmt.Sprintf("shared-%02d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	classJSON := func(root, glob string, maxDepth, minMatched int) string {
		return fmt.Sprintf(`{"eligibility":"auto","handler":"bounded_tree","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},"roots":[{"path":%q,"max_depth":%d,"all_children":false,"exclude_names":[]}],"name_globs":[%q],"protect_markers":[],"disposable_markers":[],"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":0,"exclude_globs":[]},"exact_pins":[],"coverage":{"min_discovered_items":1,"min_matched_items":%d},"description":"observed overlap fixture"}`, root, maxDepth, glob, minMatched)
	}
	contents := fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},"plans":{"max_age_minutes":30},"automatic":{"max_items":500,"max_bytes_gib":200},"classes":{"broad":%s,"nested":%s}}`, hostID, now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339), classJSON(broadRoot, broadGlob, 2, 1), classJSON(nestedRoot, nestedGlob, 1, 1))
	configRoot = t.TempDir()
	appWriteConfig(t, configRoot, contents)
	appInitGit(t, configRoot)
	return target, configRoot
}

func overlapReadySource(t *testing.T, configRoot, hostID string, now time.Time) config.Source {
	t.Helper()
	source := config.Resolve(configRoot, &hostID, now)
	if source.Identity.State != "ready" || source.Storage == nil {
		t.Fatalf("overlap fixture was not ready: %+v", source.Identity)
	}
	return source
}

func mustOverlapFinding(t *testing.T, findings []finding) finding {
	t.Helper()
	item, ok := lookupFinding(findings, "storage_cross_class_path_overlap")
	if !ok {
		t.Fatalf("missing overlap finding: %+v", findings)
	}
	return item
}

func lookupFinding(findings []finding, code string) (finding, bool) {
	for _, item := range findings {
		if item.Code == code {
			return item, true
		}
	}
	return finding{}, false
}

func TestDoctorAndPlanShareMultiClassTruncatedProjection(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	targetRoot := t.TempDir()
	classRoots := map[string]string{
		"alpha": filepath.Join(targetRoot, "alpha"),
		"beta":  filepath.Join(targetRoot, "beta"),
		"gamma": filepath.Join(targetRoot, "gamma"),
	}
	for className, count := range map[string]int{"alpha": 8, "beta": 2, "gamma": 4} {
		for i := 0; i < count; i++ {
			candidate := filepath.Join(classRoots[className], fmt.Sprintf("candidate-%02d", i))
			if err := os.MkdirAll(candidate, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(candidate, "leaf"), []byte("payload"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	classJSON := func(root string, minMatched int) string {
		return fmt.Sprintf(`{"eligibility":"auto","handler":"bounded_tree","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},"roots":[{"path":%q,"max_depth":1,"all_children":true,"exclude_names":[]}],"name_globs":[],"protect_markers":[],"disposable_markers":[],"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":0,"exclude_globs":[]},"exact_pins":[],"coverage":{"min_discovered_items":%d,"min_matched_items":%d},"description":"projection fixture"}`, root, minMatched, minMatched)
	}
	contents := fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},"plans":{"max_age_minutes":30},"automatic":{"max_items":7,"max_bytes_gib":1},"classes":{"alpha":%s,"beta":%s,"gamma":%s}}`, hostID, now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339), classJSON(classRoots["alpha"], 8), classJSON(classRoots["beta"], 2), classJSON(classRoots["gamma"], 4))
	configRoot := t.TempDir()
	appWriteConfig(t, configRoot, contents)
	appInitGit(t, configRoot)
	before := appSnapshot(t, targetRoot)
	newApp := func() *App {
		return &App{Now: func() time.Time { return now }, Sleep: func(time.Duration) {}, Storage: &fakeStorage{}, Host: func() contract.Host {
			evidence := "fixture"
			return contract.Host{ID: &hostID, Basis: "probe", Evidence: &evidence}
		}}
	}
	planEnvelope, planExit := newApp().Run(Request{Command: "storage.plan", ConfigPath: configRoot})
	if planExit != contract.ExitOK {
		t.Fatalf("plan exit=%d envelope=%+v", planExit, planEnvelope)
	}
	doctorEnvelope, doctorExit := newApp().Run(Request{Command: "storage.doctor", ConfigPath: configRoot})
	if doctorExit != contract.ExitOK {
		t.Fatalf("doctor exit=%d envelope=%+v", doctorExit, doctorEnvelope)
	}
	artifact := planEnvelope.Result.(storageplan.Artifact)
	if !reflect.DeepEqual(artifact.StorageClasses, []string{"alpha", "beta", "gamma"}) {
		t.Fatalf("storage_classes=%q", artifact.StorageClasses)
	}
	if !artifact.Limits.Truncated || artifact.Limits.MaxActionItems != 7 || !reflect.DeepEqual(artifact.Limits.Reasons, []string{"max_action_items"}) {
		t.Fatalf("plan limits=%+v", artifact.Limits)
	}
	// Each candidate is one directory unit. A seven-item class budget holds
	// seven of eight alpha candidates; later classes still plan in full.
	alpha, beta, gamma := artifact.ClassCounts["alpha"], artifact.ClassCounts["beta"], artifact.ClassCounts["gamma"]
	if !alpha.Truncated || alpha.PlannedCandidates != 7 || alpha.PlannedActions != 7 || !reflect.DeepEqual(alpha.TruncationReasons, []string{"max_action_items"}) {
		t.Fatalf("alpha truncation=%+v", alpha)
	}
	if beta.Truncated || beta.PlannedCandidates != 2 || beta.PlannedActions != 2 {
		t.Fatalf("later class was starved or truncated: beta=%+v", beta)
	}
	if gamma.Truncated || gamma.PlannedCandidates != 4 || gamma.PlannedActions != 4 {
		t.Fatalf("gamma should plan every directory unit: %+v", gamma)
	}
	if artifact.Limits.PlannedActionItems != alpha.PlannedActions+beta.PlannedActions+gamma.PlannedActions {
		t.Fatalf("planned_action_items=%d class sum=%d", artifact.Limits.PlannedActionItems, alpha.PlannedActions+beta.PlannedActions+gamma.PlannedActions)
	}
	if artifact.Limits.PlannedActionItems <= artifact.Limits.MaxActionItems {
		t.Fatalf("per-class budgets should allow the plan to exceed one class ceiling: limits=%+v", artifact.Limits)
	}
	doctorResult := doctorEnvelope.Result.(map[string]any)
	doctorReports := map[string]storageeval.Report{}
	for _, report := range doctorResult["classes"].([]storageeval.Report) {
		doctorReports[report.Name] = report
	}
	for name, counts := range artifact.ClassCounts {
		report := doctorReports[name]
		if report.MatchedCandidates != counts.MatchedCandidates || report.EligibleCandidates != counts.EligibleCandidates || report.PlannedCandidates != counts.PlannedCandidates || report.PlannedActions != counts.PlannedActions || report.Truncated != counts.Truncated {
			t.Fatalf("class %s doctor=%+v plan=%+v", name, report, counts)
		}
	}
	totalCandidates := artifact.ClassCounts["alpha"].PlannedCandidates + artifact.ClassCounts["beta"].PlannedCandidates + artifact.ClassCounts["gamma"].PlannedCandidates
	if artifact.Limits.PlannedActionItems != totalCandidates {
		t.Fatalf("directory units should be one action each: planned_candidates=%d planned_action_items=%d", totalCandidates, artifact.Limits.PlannedActionItems)
	}
	if got := doctorResult["plan_limits"].(storageplan.Limits); !reflect.DeepEqual(got, artifact.Limits) {
		t.Fatalf("doctor limits=%+v plan limits=%+v", got, artifact.Limits)
	}
	if !doctorEnvelope.Limits.Limited || doctorEnvelope.Limits.Reason == nil || *doctorEnvelope.Limits.Reason != "max_action_items" || !reflect.DeepEqual(doctorEnvelope.Limits, planEnvelope.Limits) {
		t.Fatalf("doctor envelope limits=%+v plan=%+v", doctorEnvelope.Limits, planEnvelope.Limits)
	}
	if after := appSnapshot(t, targetRoot); after != before {
		t.Fatalf("read-only projection mutated targets\nbefore=%s\nafter=%s", before, after)
	}
	filtered, filterExit := newApp().Run(Request{Command: "storage.plan", ConfigPath: configRoot, Class: "beta"})
	if filterExit != contract.ExitOK {
		t.Fatalf("filtered plan exit=%d envelope=%+v", filterExit, filtered)
	}
	filteredArtifact := filtered.Result.(storageplan.Artifact)
	if !reflect.DeepEqual(filteredArtifact.StorageClasses, []string{"beta"}) || len(filteredArtifact.ClassCounts) != 1 {
		t.Fatalf("filtered plan leaked other classes: %+v", filteredArtifact)
	}
	if _, ok := filteredArtifact.ClassCounts["alpha"]; ok {
		t.Fatal("filtered plan still counted alpha")
	}
	unknown, unknownExit := newApp().Run(Request{Command: "storage.plan", ConfigPath: configRoot, Class: "missing"})
	if unknownExit != contract.ExitConfig {
		t.Fatalf("unknown class exit=%d envelope=%+v", unknownExit, unknown)
	}
}

func TestSuccessfulAgentFacingCommandsOfferOneObviousNextAction(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	configRoot := t.TempDir()
	appWriteConfig(t, configRoot, appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
	appInitGit(t, configRoot)
	a := &App{Now: func() time.Time { return now }, Sleep: func(time.Duration) {}, Storage: &fakeStorage{}, Host: func() contract.Host {
		evidence := "fixture"
		return contract.Host{ID: &hostID, Basis: "probe", Evidence: &evidence}
	}}

	for _, test := range []struct {
		command string
		code    string
	}{
		{"storage.doctor", "next_storage_plan"},
		{"storage.plan", "next_storage_apply_dry_run"},
	} {
		envelope, exit := a.Run(Request{Command: test.command, ConfigPath: configRoot})
		if exit != contract.ExitOK {
			t.Fatalf("%s exit=%d envelope=%+v", test.command, exit, envelope)
		}
		if len(envelope.NextActions) != 1 || envelope.NextActions[0].Code != test.code {
			t.Fatalf("%s next_actions=%+v want one %s", test.command, envelope.NextActions, test.code)
		}
		argv, ok := envelope.NextActions[0].Details["argv"].([]string)
		if !ok || len(argv) == 0 || argv[0] != "hostctl" {
			t.Fatalf("%s next action has no executable argv: %+v", test.command, envelope.NextActions[0])
		}
	}
}

func TestConfigStatesCommandExitAndNoMutation(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	setups := []struct {
		name  string
		setup func(*testing.T, string) string
	}{
		{"ready", func(t *testing.T, root string) string {
			appWriteConfig(t, root, appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
			appInitGit(t, root)
			return root
		}},
		{"absent", func(t *testing.T, root string) string { return filepath.Join(root, "missing") }},
		{"malformed", func(t *testing.T, root string) string {
			appWriteConfig(t, root, appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), `,"unknown":true`))
			return root
		}},
		{"host_mismatch", func(t *testing.T, root string) string {
			appWriteConfig(t, root, appConfig("darwin:OTHER", now.Add(-time.Hour), now.Add(time.Hour), ""))
			appInitGit(t, root)
			return root
		}},
		{"dirty", func(t *testing.T, root string) string {
			appWriteConfig(t, root, appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
			appInitGit(t, root)
			if err := os.WriteFile(filepath.Join(root, "dirty"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return root
		}},
		{"stale", func(t *testing.T, root string) string {
			appWriteConfig(t, root, appConfig(hostID, now.Add(-2*time.Hour), now.Add(-time.Hour), ""))
			appInitGit(t, root)
			return root
		}},
	}
	for _, setup := range setups {
		t.Run(setup.name, func(t *testing.T) {
			root := t.TempDir()
			configPath := setup.setup(t, root)
			commands := []struct {
				command  string
				wantExit int
			}{{"context", 0}, {"capabilities.storage", 0}, {"storage.status", 0}, {"storage.inventory", 0}, {"storage.doctor", 4}, {"storage.plan", 4}}
			if setup.name == "ready" {
				commands[4].wantExit = 0
				commands[5].wantExit = 0
			}
			for _, command := range commands {
				t.Run(command.command, func(t *testing.T) {
					before := appSnapshot(t, root)
					storage := &fakeStorage{}
					a := &App{Now: func() time.Time { return now }, Sleep: func(time.Duration) {}, Storage: storage, Host: func() contract.Host {
						evidence := "fixture"
						return contract.Host{ID: &hostID, Basis: "probe", Evidence: &evidence}
					}}
					envelope, exit := a.Run(Request{Command: command.command, ConfigPath: configPath})
					if exit != command.wantExit {
						t.Fatalf("exit=%d want=%d envelope=%+v", exit, command.wantExit, envelope)
					}
					if envelope.Config.State != setup.name {
						t.Fatalf("state=%s want=%s", envelope.Config.State, setup.name)
					}
					if setup.name != "ready" && setup.name != "absent" && len(envelope.Config.Diagnostics) == 0 {
						t.Fatalf("%s omitted config diagnostics", setup.name)
					}
					if setup.name != "ready" {
						if command.command == "storage.doctor" || command.command == "storage.plan" {
							if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "config_not_ready" {
								t.Fatalf("errors=%+v", envelope.Errors)
							}
							assertMessageDiagnostics(t, envelope.Errors[0], envelope.Config)
						} else {
							if len(envelope.Warnings) != 1 || envelope.Warnings[0].Code != "config_"+setup.name {
								t.Fatalf("warnings=%+v", envelope.Warnings)
							}
							assertMessageDiagnostics(t, envelope.Warnings[0], envelope.Config)
						}
					}
					if after := appSnapshot(t, root); before != after {
						t.Fatalf("command mutated config source\nbefore=%s\nafter=%s", before, after)
					}
					if command.command == "storage.status" {
						result := envelope.Result.(map[string]any)
						headroom := result["headroom"].(map[string]any)
						if setup.name == "ready" && headroom["warn_free_bytes"] == nil {
							t.Fatal("ready status omitted prescription threshold")
						}
						if setup.name != "ready" && headroom["warn_free_bytes"] != nil {
							t.Fatalf("%s status invented prescription threshold", setup.name)
						}
					}
				})
			}
		})
	}
}

func assertMessageDiagnostics(t *testing.T, message contract.Message, config contract.Config) {
	t.Helper()
	if message.Details["state"] != config.State {
		t.Fatalf("message state=%v want=%s", message.Details["state"], config.State)
	}
	got, ok := message.Details["diagnostics"].([]contract.ConfigDiagnostic)
	if !ok || len(got) != len(config.Diagnostics) {
		t.Fatalf("message diagnostics=%T %+v config=%+v", message.Details["diagnostics"], message.Details["diagnostics"], config.Diagnostics)
	}
	for i := range got {
		if got[i].Code != config.Diagnostics[i].Code || got[i].Path != config.Diagnostics[i].Path {
			t.Fatalf("message diagnostic[%d]=%+v config=%+v", i, got[i], config.Diagnostics[i])
		}
	}
}

func TestParseRejectsOutOfScopeCommands(t *testing.T) {
	a := New()
	for _, args := range [][]string{{"storage", "apply"}, {"secrets", "get"}} {
		if _, err := a.Parse(args); err == nil {
			t.Fatalf("Parse(%v) succeeded", args)
		}
	}
	if request, err := a.Parse([]string{"storage", "plan"}); err != nil || request.Command != "storage.plan" {
		t.Fatalf("storage plan parse=%+v err=%v", request, err)
	}
	if request, err := a.Parse([]string{"storage", "auto"}); err != nil || request.Command != "storage.auto" {
		t.Fatalf("storage auto parse=%+v err=%v", request, err)
	}
	if request, err := a.Parse([]string{"--class", "scratch-tmp", "storage", "plan"}); err != nil || request.Command != "storage.plan" || request.Class != "scratch-tmp" {
		t.Fatalf("storage plan --class parse=%+v err=%v", request, err)
	}
	if _, err := a.Parse([]string{"--class", "scratch-tmp", "storage", "status"}); err == nil || !strings.Contains(err.Error(), "storage census") || !strings.Contains(err.Error(), "storage activity") || !strings.Contains(err.Error(), "storage judge") {
		t.Fatalf("--class diagnostic = %v", err)
	}
	for _, tc := range []struct {
		args []string
		cmd  string
	}{
		{[]string{"--class", "labelled-trash", "storage", "census"}, "storage.census"},
		{[]string{"--class", "labelled-trash", "storage", "activity"}, "storage.activity"},
		{[]string{"--class", "labelled-trash", "storage", "judge"}, "storage.judge"},
	} {
		req, err := a.Parse(tc.args)
		if err != nil || req.Command != tc.cmd || req.Class != "labelled-trash" {
			t.Fatalf("Parse(%v) = %+v err=%v", tc.args, req, err)
		}
	}
	request, err := a.Parse([]string{"--output", "text", "version"})
	if err != nil || request.Output != "text" {
		t.Fatalf("text output parse=%+v err=%v", request, err)
	}
	if _, err := a.Parse([]string{"--output", "xml", "version"}); err == nil {
		t.Fatal("unsupported output format succeeded")
	}
	// --json is the shared-contract spelling of --output json.
	if request, err := a.Parse([]string{"--json", "version"}); err != nil || request.Command != "version" || request.Output != "json" {
		t.Fatalf("--json parse=%+v err=%v", request, err)
	}
	if request, err := a.Parse([]string{"version", "--json"}); err != nil || request.Command != "version" || request.Output != "json" {
		t.Fatalf("trailing --json parse=%+v err=%v", request, err)
	}
	if request, err := a.Parse([]string{"--output", "json", "--json", "version"}); err != nil || request.Output != "json" {
		t.Fatalf("--output json with --json parse=%+v err=%v", request, err)
	}
	if _, err := a.Parse([]string{"--json", "--output", "text", "version"}); err == nil {
		t.Fatal("--json combined with --output text succeeded")
	}
	if _, err := a.Parse([]string{"--output", "text", "--json", "version"}); err == nil {
		t.Fatal("--output text combined with --json succeeded")
	}
	initRequest, err := a.Parse([]string{"config", "source", "init", "--remote", "/tmp/repo", "--ref", "main", "--plan"})
	if err != nil || initRequest.Command != "config.source.init" || initRequest.Remote != "/tmp/repo" || initRequest.Ref != "main" || !initRequest.Plan {
		t.Fatalf("config source init parse=%+v err=%v", initRequest, err)
	}
	if _, err := a.Parse([]string{"config", "source", "init", "--remote", "/tmp/repo"}); err == nil {
		t.Fatal("config source init accepted a missing ref")
	}
	if _, err := a.Parse([]string{"config", "source", "status", "--plan"}); err == nil {
		t.Fatal("config source status accepted --plan")
	}
}

func TestParseInventoryMatchedSet(t *testing.T) {
	a := New()
	request, err := a.Parse([]string{"storage", "inventory", "--matched-set"})
	if err != nil || request.Command != "storage.inventory" || !request.MatchedSet {
		t.Fatalf("inventory --matched-set parse=%+v err=%v", request, err)
	}
	if _, err := a.Parse([]string{"storage", "status", "--matched-set"}); err == nil {
		t.Fatal("--matched-set was accepted for storage status")
	}
	if _, err := a.Parse([]string{"storage", "inventory", "--matched-set", "--matched-set"}); err == nil {
		t.Fatal("duplicate --matched-set succeeded")
	}
}

func TestInventoryMatchedSetIsOptInAndPreBudget(t *testing.T) {
	root := t.TempDir()
	fixture := filepath.Join(root, "drop-apc-trashed")
	if err := os.Mkdir(fixture, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, ".macctl-disposable"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(fixture, time.Unix(0, 0), time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	hostID := "darwin:inventory-matched-set"
	cfg := t.TempDir()
	now := time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)
	appWriteConfig(t, cfg, fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,"headroom":{"warn_free_gib":1,"critical_free_gib":1,"protected_reserve_gib":1,"growth_warn_gib_per_hour":1},"plans":{"max_age_minutes":30},"automatic":{"max_items":1,"max_bytes_gib":1},"classes":{"labelled-trash":{"eligibility":"auto","handler":"bounded_tree","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},"roots":[{"path":%q,"max_depth":1,"all_children":true,"exclude_names":[]}],"name_globs":["*-apc-trashed"],"protect_markers":[],"disposable_markers":[".macctl-disposable"],"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":1,"exclude_globs":[]},"exact_pins":[],"coverage":{"min_discovered_items":0,"allow_no_matches":{"reason":"test","expires_at":"2027-01-01T00:00:00Z"}},"description":"fixture"}}}`, hostID, now.Format(time.RFC3339), now.Add(24*time.Hour).Format(time.RFC3339), root))
	a := &App{Now: func() time.Time { return now }, Sleep: func(time.Duration) {}, Storage: &fakeStorage{}, Host: func() contract.Host { return contract.Host{ID: &hostID, Basis: "probe"} }}

	plain, exit := a.Run(Request{Command: "storage.inventory", ConfigPath: cfg})
	if exit != contract.ExitOK {
		t.Fatalf("default inventory exit=%d errors=%v", exit, plain.Errors)
	}
	plainResult := plain.Result.(map[string]any)
	if _, ok := plainResult["matched_set"]; ok {
		t.Fatalf("default inventory included matched_set: %#v", plainResult)
	}

	absent, exit := a.Run(Request{Command: "storage.inventory", MatchedSet: true, ConfigPath: filepath.Join(t.TempDir(), "absent")})
	if exit != contract.ExitConfig {
		t.Fatalf("matched-set without ready config exit=%d envelope=%+v", exit, absent)
	}

	got, exit := a.Run(Request{Command: "storage.inventory", MatchedSet: true, ConfigPath: cfg})
	if exit != contract.ExitOK {
		t.Fatalf("matched-set inventory exit=%d errors=%v", exit, got.Errors)
	}
	validateInventoryResultSchema(t, got.Result)
	result := got.Result.(map[string]any)
	raw, ok := result["matched_set"]
	if !ok {
		t.Fatalf("matched-set inventory missing matched_set: %#v", result)
	}
	set := raw.(map[string]any)
	var classes []map[string]any
	switch typed := set["classes"].(type) {
	case []map[string]any:
		classes = typed
	case []any:
		for _, item := range typed {
			classes = append(classes, item.(map[string]any))
		}
	default:
		t.Fatalf("classes type %T %#v", set["classes"], set["classes"])
	}
	if len(classes) != 1 {
		t.Fatalf("classes=%#v", classes)
	}
	entry := classes[0]
	if entry["name"] != "labelled-trash" {
		t.Fatalf("class name=%v", entry["name"])
	}
	pathsFor := func(field string) []string {
		paths, _ := entry[field].([]string)
		if paths == nil {
			if anyPaths, ok := entry[field].([]any); ok {
				paths = make([]string, len(anyPaths))
				for i, p := range anyPaths {
					paths[i] = p.(string)
				}
			}
		}
		return paths
	}
	matchedPaths := pathsFor("matched_paths")
	eligiblePaths := pathsFor("eligible_paths")
	legacyPaths := pathsFor("paths")
	if len(matchedPaths) != 1 || matchedPaths[0] != fixture {
		t.Fatalf("pre-eligibility matched_paths=%v want [%s]", matchedPaths, fixture)
	}
	if len(eligiblePaths) != 0 {
		t.Fatalf("post-gate eligible_paths=%v want none; this fixture is matched but retained", eligiblePaths)
	}
	if !reflect.DeepEqual(legacyPaths, matchedPaths) {
		t.Fatalf("storage-inventory/1.0 paths alias=%v differs from matched_paths=%v", legacyPaths, matchedPaths)
	}
}

func appWriteConfig(t *testing.T, root, contents string) {
	t.Helper()
	contents = strings.ReplaceAll(contents, `"handler":"cache"`, `"handler":"bounded_tree"`)
	cache := filepath.Join(root, "fixture-cache")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	quoted, err := json.Marshal(cache)
	if err != nil {
		t.Fatal(err)
	}
	contents = strings.ReplaceAll(contents, `"path":"/tmp"`, `"path":`+string(quoted))
	if err := os.MkdirAll(filepath.Join(root, "storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "storage", "ephemeral.yaml"), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}
func appConfig(host string, reviewed, valid time.Time, extra string) string {
	return fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},"plans":{"max_age_minutes":30},"automatic":{"max_items":500,"max_bytes_gib":200},"classes":{"cache":{"eligibility":"auto","handler":"cache","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},"roots":[{"path":"/tmp","max_depth":1,"all_children":false,"exclude_names":[]}],"name_globs":[],"protect_markers":[],"disposable_markers":[],"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":24,"exclude_globs":[]},"exact_pins":[],"coverage":{"min_discovered_items":0,"allow_no_matches":{"reason":"test fixture intentionally matches nothing","expires_at":"2027-01-01T00:00:00Z"}},"description":"cache"}}%s}`, host, reviewed.Format(time.RFC3339), valid.Format(time.RFC3339), extra)
}
func appInitGit(t *testing.T, root string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-qm", "fixture"}} {
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
}
func appSnapshot(t *testing.T, root string) string {
	t.Helper()
	var records []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		digest := ""
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			digest = hex.EncodeToString(sum[:])
		}
		records = append(records, fmt.Sprintf("%s|%d|%o|%d|%s", rel, info.Size(), info.Mode(), info.ModTime().UnixNano(), digest))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(records)
	return strings.Join(records, "\n")
}

// A liveness gate nobody can answer must fail doctor rather than producing a
// green class that quietly reclaims nothing forever.
func TestDoctorFailsOnAnUnanswerableActiveClaimGate(t *testing.T) {
	storage := &config.Storage{}
	storage.Headroom.WarnFreeGiB = 20
	storage.Headroom.CriticalFreeGiB = 8
	storage.Headroom.GrowthWarnGiBHour = 5
	growth := model.Growth{BytesPerHour: 0, WindowSeconds: 600, Quality: "measured"}
	observation := model.Observation{FreeBytes: 500 << 30, CapacityKind: "filesystem", CapacityReference: "disk3"}

	tests := []struct {
		name        string
		probe       *storageeval.ClaimProbeReport
		wantCode    string
		wantHealthy bool
	}{
		{
			name: "no authority publishes anything",
			probe: &storageeval.ClaimProbeReport{
				AuthorityID: "supervisor", Document: "/var/run/claims.json", Answering: false,
				Code: "active_claim_document_absent", Reason: "no claims document exists at the prescribed path, so no authority is answering",
				Details:  map[string]any{"document": "/var/run/claims.json", "authority_id": "supervisor", "error": "no such file"},
				Outcomes: map[string]int{"passed": 0, "claimed": 0, "indeterminate": 4},
			},
			wantCode: "active_claim_document_absent",
		},
		{
			name: "the authority answers about somewhere else",
			probe: &storageeval.ClaimProbeReport{
				AuthorityID: "supervisor", Document: "/var/run/claims.json", Answering: true,
				CoverageRoots: []string{"/elsewhere"},
				Outcomes:      map[string]int{"passed": 0, "claimed": 0, "indeterminate": 4},
			},
			wantCode: "gate_indeterminate_saturation",
		},
		{
			name: "one definite answer is the class working",
			probe: &storageeval.ClaimProbeReport{
				AuthorityID: "supervisor", Document: "/var/run/claims.json", Answering: true,
				CoverageRoots: []string{"/work"},
				Outcomes:      map[string]int{"passed": 0, "claimed": 1, "indeterminate": 3},
			},
			wantHealthy: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reports := map[string]storageeval.Report{"worktrees": {
				Name: "worktrees", State: "healthy", MatchedCandidates: 4, ActiveClaim: test.probe,
			}}
			result, healthy := doctorResult(observation, growth, storage, reports, nil)
			if healthy != test.wantHealthy {
				t.Fatalf("healthy = %v, want %v (findings %+v)", healthy, test.wantHealthy, result["findings"])
			}
			findings := result["findings"].([]finding)
			if test.wantHealthy {
				if len(findings) != 0 {
					t.Fatalf("a working gate produced findings: %+v", findings)
				}
				return
			}
			if len(findings) != 1 || findings[0].Code != test.wantCode || findings[0].Severity != "critical" {
				t.Fatalf("findings = %+v, want one critical %s", findings, test.wantCode)
			}
			// The evidence has to say which class and which gate, or the
			// caller re-derives it exactly as it had to for doctor's drift
			// error before it carried details.findings.
			for _, key := range []string{"class", "gate"} {
				if _, ok := findings[0].Evidence[key]; !ok {
					t.Fatalf("finding evidence omits %q: %+v", key, findings[0].Evidence)
				}
			}
			if len(findings[0].Evidence) < 4 {
				t.Fatalf("finding evidence carries nothing specific: %+v", findings[0].Evidence)
			}
		})
	}
}

// The whole operator path, end to end: a review class holds candidates, a
// person is handed a sheet, signs part of it, and plan acts on exactly that
// part and records who said so.
func TestReviewSheetIsIssuedSignedAndPlanned(t *testing.T) {
	now := fixtureNow()
	target := t.TempDir()
	for _, name := range []string{"approved", "declined"} {
		if err := os.MkdirAll(filepath.Join(target, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, name, "leaf"), []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reviewClass := fmt.Sprintf(`,"worktrees":{"eligibility":"review","handler":"bounded_tree","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},"roots":[{"path":%q,"max_depth":1,"all_children":true,"exclude_names":[]}],"name_globs":[],"protect_markers":["DISK_SPACE_KEEP"],"disposable_markers":[],"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":0,"exclude_globs":[]},"exact_pins":[],"coverage":{"min_discovered_items":1,"min_matched_items":1},"description":"review fixture"}`, target)
	contents := appConfig("darwin:LIVE", now.Add(-time.Hour), now.Add(time.Hour), "")
	contents = strings.Replace(contents, `"description":"cache"}}`, `"description":"cache"}`+reviewClass+`}`, 1)
	configRoot := t.TempDir()
	appWriteConfig(t, configRoot, contents)
	appInitGit(t, configRoot)

	newApp := func() *App {
		return &App{Now: func() time.Time { return now }, Sleep: func(time.Duration) {}, Storage: &fakeStorage{}, Host: func() contract.Host {
			id, evidence := "darwin:LIVE", "fixture"
			return contract.Host{ID: &id, Basis: "probe", Evidence: &evidence}
		}}
	}

	// 1. Issue the sheet.
	a := newApp()
	request, err := a.Parse([]string{"storage", "review", "--class", "worktrees", "--config", configRoot})
	if err != nil {
		t.Fatal(err)
	}
	envelope, exit := a.Run(request)
	if exit != contract.ExitOK {
		t.Fatalf("review exit=%d errors=%+v", exit, envelope.Errors)
	}
	result := envelope.Result.(map[string]any)
	if got := result["awaiting_review"].(int); got != 2 {
		t.Fatalf("awaiting_review=%d want 2", got)
	}
	document := result["acknowledgement"].(review.Document)
	if document.AcknowledgedBy != "" {
		t.Fatal("issuing the sheet signed it")
	}

	// 2. A person approves one of the two and signs it.
	approved := filepath.Join(target, "approved")
	document.AcknowledgedBy = "david"
	for i := range document.Candidates {
		document.Candidates[i].Acknowledged = document.Candidates[i].Path == approved
	}
	sheetPath := filepath.Join(t.TempDir(), "worktrees.ack.json")
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sheetPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Plan without the sheet acts on nothing.
	a = newApp()
	request, err = a.Parse([]string{"storage", "plan", "--class", "worktrees", "--config", configRoot})
	if err != nil {
		t.Fatal(err)
	}
	envelope, exit = a.Run(request)
	if exit != contract.ExitOK {
		t.Fatalf("plan exit=%d errors=%+v", exit, envelope.Errors)
	}
	if bare := envelope.Result.(storageplan.Artifact); len(bare.Actions) != 0 {
		t.Fatalf("a review class planned %d actions with no acknowledgement", len(bare.Actions))
	}
	if argv := nextActionArgv(envelope, "next_storage_review"); !reflect.DeepEqual(argv, []string{"hostctl", "storage", "review", "--class", "worktrees", "--config", configRoot}) {
		t.Fatalf("a plan holding review candidates did not say how to review them: argv=%v next=%+v", argv, envelope.NextActions)
	}

	// 4. Plan with the sheet acts on exactly what was approved.
	a = newApp()
	request, err = a.Parse([]string{"storage", "plan", "--class", "worktrees", "--config", configRoot, "--acknowledgement", sheetPath})
	if err != nil {
		t.Fatal(err)
	}
	envelope, exit = a.Run(request)
	if exit != contract.ExitOK {
		t.Fatalf("acknowledged plan exit=%d errors=%+v", exit, envelope.Errors)
	}
	artifact := envelope.Result.(storageplan.Artifact)
	if len(artifact.Actions) == 0 {
		t.Fatal("an acknowledged review candidate planned nothing")
	}
	for _, action := range artifact.Actions {
		if !strings.HasPrefix(action.Path, approved) {
			t.Fatalf("plan touched %s, which nobody approved", action.Path)
		}
	}
	if argv := nextActionArgv(envelope, "next_storage_review"); argv != nil {
		t.Fatalf("a plan shown the class's sheet asked for it to be reviewed again: argv=%v", argv)
	}
	if len(artifact.ReviewAcknowledgements) != 1 || artifact.ReviewAcknowledgements[0].AcknowledgedBy != "david" {
		t.Fatalf("the plan did not record who approved: %+v", artifact.ReviewAcknowledgements)
	}

	// 5. A sheet issued against a prescription that has since moved is void,
	//    because the operator approved a different question.
	moved := strings.Replace(contents, `"min_age_hours":0`, `"min_age_hours":1`, 1)
	movedRoot := t.TempDir()
	appWriteConfig(t, movedRoot, moved)
	appInitGit(t, movedRoot)
	a = newApp()
	request, err = a.Parse([]string{"storage", "plan", "--class", "worktrees", "--config", movedRoot, "--acknowledgement", sheetPath})
	if err != nil {
		t.Fatal(err)
	}
	envelope, exit = a.Run(request)
	if exit != contract.ExitRefusal {
		t.Fatalf("a sheet issued against another prescription was honoured: exit=%d", exit)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "review_acknowledgement_unbound" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
	if _, ok := envelope.Errors[0].Details["binding"]; !ok {
		t.Fatalf("the refusal did not name which binding failed: %+v", envelope.Errors[0].Details)
	}

	// 6. auto never accepts an acknowledgement at all: absence of a human is
	//    not approval, and neither is a signature from an earlier sitting.
	if _, err := a.Parse([]string{"storage", "auto", "--class", "worktrees", "--acknowledgement", sheetPath}); err == nil {
		t.Fatal("storage auto accepted an acknowledgement")
	}
}

func TestEvaluateClassesContextHonorsParentCancellation(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0}, Coverage: config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, ExactPins: []string{}}
	storage := &config.Storage{Classes: map[string]config.Class{"keep": class}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reports := evaluateClassesContext(ctx, storage, time.Now().Add(time.Second), nil)
	report := reports["keep"]
	if report.State != "indeterminate" {
		t.Fatalf("cancelled parent left class plannable: %+v", report)
	}
	if assertionStatus(report.Assertions, "evaluation_complete") != "failed" {
		t.Fatalf("assertions=%+v", report.Assertions)
	}
}

func assertionStatus(assertions []storageeval.Assertion, name string) string {
	for _, assertion := range assertions {
		if assertion.Name == name {
			return assertion.Status
		}
	}
	return "missing"
}
