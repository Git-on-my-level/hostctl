package darwinapfs

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/contract"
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
	a := New()
	set := a.Capabilities(nil, errors.New("diskutil probe timeout"), now)
	for name, capability := range set {
		if capability.Status == "supported" {
			t.Fatalf("%s was supported after timeout", name)
		}
	}
}

func TestGrowthLabelsShortWindow(t *testing.T) {
	a := New()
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
