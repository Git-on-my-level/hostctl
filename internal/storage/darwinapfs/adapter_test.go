package darwinapfs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/contract"
)

const apfsFixture = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>Containers</key><array><dict>
<key>ContainerReference</key><string>disk3</string>
<key>APFSContainerUUID</key><string>CONTAINER-UUID</string>
<key>CapacityCeiling</key><integer>1000000</integer><key>CapacityFree</key><integer>250000</integer>
<key>Volumes</key><array>
<dict><key>DeviceIdentifier</key><string>disk3s1</string><key>APFSVolumeUUID</key><string>SYSTEM-UUID</string><key>Name</key><string>Macintosh HD</string><key>Roles</key><array><string>System</string></array><key>CapacityInUse</key><integer>600000</integer></dict>
<dict><key>DeviceIdentifier</key><string>disk3s2</string><key>Name</key><string>Preboot</string><key>Roles</key><array><string>Preboot</string></array></dict>
<dict><key>DeviceIdentifier</key><string>disk3s3</string><key>Name</key><string>Recovery</string><key>Roles</key><array><string>Recovery</string></array></dict>
<dict><key>DeviceIdentifier</key><string>disk3s4</string><key>Name</key><string>Update</string><key>Roles</key><array><string>Update</string></array></dict>
<dict><key>DeviceIdentifier</key><string>disk3s5</string><key>APFSVolumeUUID</key><string>DATA-UUID</string><key>Name</key><string>Data</string><key>Roles</key><array><string>Data</string></array><key>CapacityInUse</key><integer>150000</integer></dict>
<dict><key>DeviceIdentifier</key><string>disk3s6</string><key>Name</key><string>VM</string><key>Roles</key><array><string>VM</string></array></dict>
<dict><key>DeviceIdentifier</key><string>disk3s7</string><key>Name</key><string>scratch</string><key>Roles</key><array></array></dict>
</array></dict></array></dict></plist>`

type fixtureRunner struct {
	data []byte
	err  error
}

func (r fixtureRunner) Run(context.Context, string, ...string) ([]byte, error) { return r.data, r.err }

// retryRunner answers each distinct diskutil invocation from a table and
// records the order of calls, so a test can prove which probe form produced
// an observation and that the cheaper retry was actually attempted.
type retryRunner struct {
	responses map[string][]byte
	failures  map[string]error
	delays    map[string]time.Duration
	calls     []string
}

func (r *retryRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	call := strings.Join(append([]string{name}, args...), " ")
	r.calls = append(r.calls, call)
	if delay, ok := r.delays[call]; ok {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
		}
	}
	if err, ok := r.failures[call]; ok {
		return nil, err
	}
	data, ok := r.responses[call]
	if !ok {
		return nil, fmt.Errorf("unexpected probe invocation: %s", call)
	}
	return data, nil
}

func TestObserveAPFSContainerFactsAndAssurance(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	a := &Adapter{Runner: fixtureRunner{data: []byte(apfsFixture)}, ApplyRunner: ExecApplyProbeRunner{}, ApplyToolProbe: func(context.Context, string) error { return nil }, Now: func() time.Time { return now }, Timeout: time.Second, AllocUnit: func(string) (int64, error) { return 4096, nil }, RootDevice: func(string) (string, error) { return "/dev/disk3s1s1", nil }}
	o, err := a.Observe()
	if err != nil {
		t.Fatal(err)
	}
	if o.CapacityReference != "disk3" || o.CapacityKind != "apfs_container" || o.FreeBytes != 250000 || o.UsedBytes != 750000 || len(o.Devices) != 7 {
		t.Fatalf("unexpected observation: %+v", o)
	}
	wantDevices := []string{"disk3s1", "disk3s2", "disk3s3", "disk3s4", "disk3s5", "disk3s6", "disk3s7"}
	if got := deviceIdentifiers(o.Devices); !reflect.DeepEqual(got, wantDevices) {
		t.Fatalf("volume identifiers = %v, want %v", got, wantDevices)
	}
	for _, volume := range o.Devices {
		if volume.MountPoint != nil {
			t.Fatalf("volume %s unexpectedly has mount point %q", volume.DeviceIdentifier, *volume.MountPoint)
		}
	}
	set := a.Capabilities(&o, nil, now)
	if err := contract.ValidateCapabilities(set, contract.StorageBaselines, now); err != nil {
		t.Fatal(err)
	}
	shared := set["free_space"].Constraints["shared_free_pool"]
	if shared.Value != true || shared.Basis != "probe" || shared.EvidenceKind != "direct" {
		t.Fatalf("shared_free_pool = %+v", shared)
	}
	clone := set["clone_backed_copy"].Constraints
	if clone["same_filesystem_required"].Value != true || clone["same_filesystem_required"].Basis != "implementation" {
		t.Fatalf("clone constraints = %+v", clone)
	}
	if apply := set["class_apply"]; apply.Status != "supported" || !apply.Executable || apply.ProbeState != "complete" {
		t.Fatalf("class_apply = %+v", apply)
	}
	if worktree := set["worktree_reclaim"]; worktree.Status != "supported" || !worktree.Executable || worktree.ProbeState != "complete" {
		t.Fatalf("worktree_reclaim = %+v", worktree)
	}
	for name, capability := range set {
		constraints := capability.Constraints
		if constraints["authority_timeout_ms"].Value != a.timeout().Milliseconds() || constraints["authority_timeout_ms"].Basis != "implementation" {
			t.Fatalf("%s authority_timeout_ms=%+v", name, constraints["authority_timeout_ms"])
		}
		if constraints["output_limit_bytes"].Value != boundedexec.MaxOutput {
			t.Fatalf("%s output_limit_bytes=%+v", name, constraints["output_limit_bytes"])
		}
		if constraints["process_cancellation"].Value != "process_group_on_supported_unix" {
			t.Fatalf("%s process_cancellation=%+v", name, constraints["process_cancellation"])
		}
		if constraints["kernel_io_deadline"].Value != "uninterruptible_io_may_continue" {
			t.Fatalf("%s kernel_io_deadline=%+v", name, constraints["kernel_io_deadline"])
		}
	}
}

func TestSnapshotDeviceDoesNotRequireMatchingVolumeIdentifier(t *testing.T) {
	root, err := parsePlist([]byte(apfsFixture))
	if err != nil {
		t.Fatal(err)
	}
	container, err := rootContainerReference("/dev/disk3s1s1")
	if err != nil {
		t.Fatal(err)
	}
	o, err := observationForRoot(root, container)
	if err != nil {
		t.Fatal(err)
	}
	for _, volume := range o.Devices {
		if volume.DeviceIdentifier == "disk3s1s1" {
			t.Fatal("fixture unexpectedly contains the full snapshot device")
		}
	}
	if o.CapacityReference != "disk3" {
		t.Fatalf("capacity reference = %q, want disk3", o.CapacityReference)
	}
}

func TestObserveFailsClosedWhenRootDeviceCannotBeResolved(t *testing.T) {
	tests := []struct {
		name       string
		rootDevice func(string) (string, error)
		want       string
	}{
		{name: "unreadable", rootDevice: func(string) (string, error) { return "", errors.New("statfs denied") }, want: "read root device: statfs denied"},
		{name: "not APFS", rootDevice: func(string) (string, error) { return "/dev/not-apfs", nil }, want: `resolve root APFS container: root device "/dev/not-apfs" is not an APFS volume device`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &Adapter{Runner: fixtureRunner{err: errors.New("diskutil must not run")}, RootDevice: tt.rootDevice, Timeout: time.Second}
			_, err := a.Observe()
			if err == nil || err.Error() != tt.want {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestProbeTimeoutCannotProduceSupportedCapability(t *testing.T) {
	now := time.Now().UTC()
	a := newQuiet()
	set := a.Capabilities(nil, errors.New("diskutil probe timeout"), now)
	for name, capability := range set {
		if capability.Status == "supported" {
			t.Fatalf("%s was supported after timeout", name)
		}
	}
}

func TestGrowthLabelsShortWindow(t *testing.T) {
	a := newQuiet()
	start := Observation{CapacityKind: "apfs_container", CapacityReference: "disk3", FreeBytes: 1000, ObservedAt: "2026-08-18T12:00:00Z"}
	end := Observation{CapacityKind: "apfs_container", CapacityReference: "disk3", FreeBytes: 900, ObservedAt: "2026-08-18T12:00:01Z"}
	growth, err := a.Growth(start, end)
	if err != nil {
		t.Fatal(err)
	}
	if growth.Quality != "short_noisy" || growth.WindowSeconds != 1 || growth.BytesPerHour != 360000 {
		t.Fatalf("growth = %+v", growth)
	}
}

const (
	wholeSetProbe    = "/usr/sbin/diskutil apfs list -plist"
	scopedProbeDisk3 = "/usr/sbin/diskutil apfs list -plist disk3"
)

// scopedAPFSFixture is the plist `diskutil apfs list -plist disk3` returns:
// one Containers array holding only the root container, with the same
// container-level keys the whole-set listing carries for it.
const scopedAPFSFixture = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>Containers</key><array><dict>
<key>ContainerReference</key><string>disk3</string>
<key>APFSContainerUUID</key><string>CONTAINER-UUID</string>
<key>CapacityCeiling</key><integer>1000000</integer><key>CapacityFree</key><integer>250000</integer>
<key>Volumes</key><array>
<dict><key>DeviceIdentifier</key><string>disk3s1</string><key>APFSVolumeUUID</key><string>SYSTEM-UUID</string><key>Name</key><string>Macintosh HD</string><key>CapacityInUse</key><integer>600000</integer></dict>
<dict><key>DeviceIdentifier</key><string>disk3s5</string><key>APFSVolumeUUID</key><string>DATA-UUID</string><key>Name</key><string>Data</string><key>CapacityInUse</key><integer>150000</integer></dict>
</array></dict></array></dict></plist>`

func retryAdapter(runner *retryRunner) *Adapter {
	return &Adapter{Runner: runner, ApplyRunner: ExecApplyProbeRunner{}, ApplyToolProbe: func(context.Context, string) error { return nil }, Now: func() time.Time { return time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC) }, Timeout: 200 * time.Millisecond, AllocUnit: func(string) (int64, error) { return 4096, nil }, RootDevice: func(string) (string, error) { return "/dev/disk3s1s1", nil }}
}

// The whole-set listing can time out on a host with many APFS containers
// while the single-container form completes comfortably inside the same
// deadline. The retry names the root container this adapter reports on, so
// the tick proceeds on verified capacity facts instead of failing every
// class with storage_probe_failed.
func TestObserveRetriesScopedAPFSListingWhenWholeSetTimesOut(t *testing.T) {
	runner := &retryRunner{
		responses: map[string][]byte{scopedProbeDisk3: []byte(scopedAPFSFixture)},
		delays:    map[string]time.Duration{wholeSetProbe: time.Second},
	}
	a := retryAdapter(runner)
	observation, err := a.Observe()
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 2 || runner.calls[0] != wholeSetProbe || runner.calls[1] != scopedProbeDisk3 {
		t.Fatalf("probe calls = %v, want whole-set then scoped root container", runner.calls)
	}
	if observation.CapacityReference != "disk3" || observation.FreeBytes != 250000 || observation.UsedBytes != 750000 || len(observation.Devices) != 2 {
		t.Fatalf("observation = %+v", observation)
	}
}

// A non-timeout whole-set failure is retried the same way: diskutil failing
// on one unrelated container must not cost the tick its capacity facts.
func TestObserveRetriesScopedAPFSListingWhenWholeSetFails(t *testing.T) {
	runner := &retryRunner{
		responses: map[string][]byte{scopedProbeDisk3: []byte(scopedAPFSFixture)},
		failures:  map[string]error{wholeSetProbe: errors.New("diskutil exited 1")},
	}
	a := retryAdapter(runner)
	observation, err := a.Observe()
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 2 || runner.calls[1] != scopedProbeDisk3 {
		t.Fatalf("probe calls = %v, want whole-set then scoped root container", runner.calls)
	}
	if observation.CapacityReference != "disk3" || observation.FreeBytes != 250000 {
		t.Fatalf("observation = %+v", observation)
	}
}

// The cheaper retry is still a bounded probe that fails closed. When both
// attempts miss their deadline the observation is refused — never a guessed
// capacity, and never a skipped probe.
func TestObserveFailsClosedWhenBothAPFSListingsMissDeadline(t *testing.T) {
	runner := &retryRunner{
		delays: map[string]time.Duration{wholeSetProbe: time.Second, scopedProbeDisk3: time.Second},
	}
	a := retryAdapter(runner)
	_, err := a.Observe()
	if err == nil || !strings.Contains(err.Error(), "diskutil probe timeout") {
		t.Fatalf("error = %v, want a timeout refusal", err)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("probe calls = %v, want both attempts to have run", runner.calls)
	}
}

// A scoped listing that does not name the root container is a probe
// failure, not an observation of some other container.
func TestObserveRefusesScopedListingWithoutRootContainer(t *testing.T) {
	otherContainer := strings.Replace(scopedAPFSFixture, ">disk3<", ">disk4<", 1)
	runner := &retryRunner{
		responses: map[string][]byte{scopedProbeDisk3: []byte(otherContainer)},
		failures:  map[string]error{wholeSetProbe: errors.New("diskutil exited 1")},
	}
	a := retryAdapter(runner)
	_, err := a.Observe()
	if err == nil || !strings.Contains(err.Error(), "absent from diskutil plist") {
		t.Fatalf("error = %v, want root-container absence to refuse", err)
	}
}
