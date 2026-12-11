package linuxfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

type fixtureRunner struct {
	outputs map[string][]byte
	errors  map[string]error
	calls   []string
	args    map[string][]string
}

func (r *fixtureRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, name)
	if r.args == nil {
		r.args = map[string][]string{}
	}
	r.args[name] = append([]string(nil), args...)
	if err := r.errors[name]; err != nil {
		return nil, err
	}
	data, ok := r.outputs[name]
	if !ok {
		return nil, errors.New("unexpected probe: " + name)
	}
	return data, nil
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func fixtureAdapter(t *testing.T, mount string, runner *fixtureRunner) *Adapter {
	t.Helper()
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	return &Adapter{
		Runner: runner, Now: func() time.Time { return now }, Timeout: time.Second,
		ReadFile: func(path string) ([]byte, error) {
			if path != mountInfoPath {
				return nil, errors.New("unexpected read")
			}
			return fixture(t, mount), nil
		},
		StatFS: func(string) (FSStat, error) {
			return FSStat{TotalBytes: 100931731456, FreeBytes: 79456894976, UsedBytes: 17179869184, AllocationUnit: 4096}, nil
		},
	}
}

func TestObservePilotLVMExt4Facts(t *testing.T) {
	runner := &fixtureRunner{outputs: map[string][]byte{
		lsblkPath: fixture(t, "lsblk-lvm.json"), lvsPath: fixture(t, "lvs-pve.json"), vgsPath: fixture(t, "vgs-pve.json"),
	}, errors: map[string]error{}}
	a := fixtureAdapter(t, "mountinfo-lvm-ext4.txt", runner)
	o, err := a.Observe()
	if err != nil {
		t.Fatal(err)
	}
	if o.AdapterID != AdapterID || o.CapacityKind != "filesystem" || o.CapacityReference != "253:0" || o.CapacityUUID == nil || *o.CapacityUUID != "FS-UUID" {
		t.Fatalf("capacity observation=%+v", o)
	}
	if o.BackingPool == nil || o.BackingPool.Kind != "lvm_volume_group" || o.BackingPool.Reference != "pve" || o.BackingPool.FreeBytes == nil || *o.BackingPool.FreeBytes != 9878424780 {
		t.Fatalf("LVM pool=%+v", o.BackingPool)
	}
	if got, want := o.BackingPool.Members, []string{"/dev/mapper/pve-root", "/dev/mapper/pve-swap"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("members=%v want=%v", got, want)
	}
	if fact := o.Facts["shared_free_pool"]; !fact.Known || fact.Value != true || fact.ProbeState != "complete" {
		t.Fatalf("shared pool fact=%+v", fact)
	}
	if fact := o.Facts["copy_on_write_clone"]; !fact.Known || fact.Value != false {
		t.Fatalf("ext4 reflink fact=%+v", fact)
	}
	for _, call := range runner.calls {
		if call == zfsPath || call == zpoolPath {
			t.Fatalf("command presence leaked into allocation evidence: %s", call)
		}
	}
	// log/journal must be an empty array, not 0. LVM validates this setting and
	// 2.03.31 rejects the integer form, reporting it on stderr while still
	// exiting 0 with usable JSON — so a stale value here is invisible to the
	// adapter, which reads stdout only. Pinning the literal is what makes the
	// next drift a test failure rather than a warning nobody sees.
	for _, command := range []string{lvsPath, vgsPath} {
		args := strings.Join(runner.args[command], " ")
		for _, required := range []string{"--readonly", "--nolocking", "--nohints", `devices/hints="none"`, "log/journal=[]"} {
			if !strings.Contains(args, required) {
				t.Fatalf("%s omitted read-only control %q: %s", command, required, args)
			}
		}
		if strings.Contains(args, "log/journal=0") {
			t.Fatalf("%s still passes the integer log/journal form LVM 2.03.31 rejects: %s", command, args)
		}
	}
	set := a.Capabilities(&o, nil, a.Now())
	if err := contract.ValidateCapabilities(set, contract.StorageBaselines, a.Now()); err != nil {
		t.Fatal(err)
	}
	if set["free_space"].Status != "supported" || set["free_space"].Constraints["shared_free_pool"].Value != true {
		t.Fatalf("free_space=%+v", set["free_space"])
	}
	if set["clone_backed_copy"].Status != "unavailable" || set["clone_backed_copy"].Executable {
		t.Fatalf("ext4 clone capability=%+v", set["clone_backed_copy"])
	}
	// Whole-worktree removal rests on exactly the facts tree removal does: a
	// usable system Git and a complete /proc scan. The two never disagree.
	if apply, worktree := set["class_apply"], set["worktree_reclaim"]; apply.Status != worktree.Status || apply.Executable != worktree.Executable || worktree.Constraints["registered_worktree_probe"].Basis != "implementation" {
		t.Fatalf("worktree_reclaim diverged from class_apply: apply=%+v worktree=%+v", apply, worktree)
	}
	assertBoundednessConstraints(t, set, a.timeout().Milliseconds(), "linux-fs-boundedexec@1")
}

func assertBoundednessConstraints(t *testing.T, set contract.CapabilitySet, timeoutMS int64, evidence string) {
	t.Helper()
	for name, capability := range set {
		constraints := capability.Constraints
		if constraints["authority_timeout_ms"].Value != timeoutMS || constraints["authority_timeout_ms"].Basis != "implementation" || constraints["authority_timeout_ms"].EvidenceKind != "guarantee" {
			t.Fatalf("%s authority_timeout_ms=%+v", name, constraints["authority_timeout_ms"])
		}
		if constraints["output_limit_bytes"].Value != boundedexec.MaxOutput || constraints["output_limit_bytes"].Basis != "implementation" {
			t.Fatalf("%s output_limit_bytes=%+v", name, constraints["output_limit_bytes"])
		}
		if constraints["process_cancellation"].Value != "process_group_on_supported_unix" {
			t.Fatalf("%s process_cancellation=%+v", name, constraints["process_cancellation"])
		}
		if constraints["kernel_io_deadline"].Value != "uninterruptible_io_may_continue" || constraints["kernel_io_deadline"].Evidence == nil || *constraints["kernel_io_deadline"].Evidence != evidence {
			t.Fatalf("%s kernel_io_deadline=%+v", name, constraints["kernel_io_deadline"])
		}
	}
}

func TestPlainExt4ProvesIndependentFreeSpace(t *testing.T) {
	runner := &fixtureRunner{outputs: map[string][]byte{lsblkPath: fixture(t, "lsblk-plain-ext4.json")}, errors: map[string]error{}}
	a := fixtureAdapter(t, "mountinfo-plain-ext4.txt", runner)
	o, err := a.Observe()
	if err != nil {
		t.Fatal(err)
	}
	fact := o.Facts["shared_free_pool"]
	if !fact.Known || fact.Value != false || o.BackingPool != nil {
		t.Fatalf("plain ext4 allocation=%+v pool=%+v", fact, o.BackingPool)
	}
	set := a.Capabilities(&o, nil, a.Now())
	if set["free_space"].Status != "supported" || set["free_space"].Constraints["shared_free_pool"].Value != false {
		t.Fatalf("free_space=%+v", set["free_space"])
	}
}

func TestAbsentLVMToolDegradesInsteadOfInferringPool(t *testing.T) {
	runner := &fixtureRunner{outputs: map[string][]byte{lsblkPath: fixture(t, "lsblk-lvm.json")}, errors: map[string]error{lvsPath: errors.New("executable not found")}}
	a := fixtureAdapter(t, "mountinfo-lvm-ext4.txt", runner)
	o, err := a.Observe()
	if err != nil {
		t.Fatal(err)
	}
	if fact := o.Facts["shared_free_pool"]; fact.Known || fact.Reason == "" {
		t.Fatalf("missing lvs was treated as evidence: %+v", fact)
	}
	set := a.Capabilities(&o, nil, a.Now())
	if set["free_space"].Status != "degraded" || set["free_space"].Constraints["shared_free_pool"].Basis != "unknown" {
		t.Fatalf("free_space=%+v", set["free_space"])
	}
}

func TestLVMThinPoolIsNotFlattenedIntoVolumeGroup(t *testing.T) {
	runner := &fixtureRunner{outputs: map[string][]byte{lsblkPath: fixture(t, "lsblk-lvm.json"), lvsPath: fixture(t, "lvs-thin.json")}, errors: map[string]error{}}
	a := fixtureAdapter(t, "mountinfo-lvm-ext4.txt", runner)
	o, err := a.Observe()
	if err != nil {
		t.Fatal(err)
	}
	if o.BackingPool == nil || o.BackingPool.Kind != "lvm_thin_pool" || o.BackingPool.Reference != "pve/data" {
		t.Fatalf("thin pool=%+v", o.BackingPool)
	}
	if fact := o.Facts["shared_free_pool"]; fact.Known || fact.ProbeState != "partial" {
		t.Fatalf("thin allocation was overclaimed: %+v", fact)
	}
	if set := a.Capabilities(&o, nil, a.Now()); set["free_space"].Status != "degraded" {
		t.Fatalf("thin pool capability=%+v", set["free_space"])
	}
}

func TestZFSAndBtrfsPoolsUseTheirOwnAuthorities(t *testing.T) {
	t.Run("zfs", func(t *testing.T) {
		runner := &fixtureRunner{outputs: map[string][]byte{zfsPath: fixture(t, "zfs-root.txt"), zpoolPath: fixture(t, "zpool-tank.txt")}, errors: map[string]error{}}
		a := fixtureAdapter(t, "mountinfo-zfs.txt", runner)
		o, err := a.Observe()
		if err != nil {
			t.Fatal(err)
		}
		if o.BackingPool == nil || o.BackingPool.Kind != "zfs_pool" || o.BackingPool.Reference != "tank" || o.Facts["shared_free_pool"].Value != true {
			t.Fatalf("ZFS observation=%+v", o)
		}
	})
	t.Run("btrfs", func(t *testing.T) {
		runner := &fixtureRunner{outputs: map[string][]byte{btrfsPath: fixture(t, "btrfs-show.txt")}, errors: map[string]error{}}
		a := fixtureAdapter(t, "mountinfo-btrfs.txt", runner)
		o, err := a.Observe()
		if err != nil {
			t.Fatal(err)
		}
		if o.BackingPool == nil || o.BackingPool.Kind != "btrfs_filesystem" || len(o.BackingPool.Members) != 2 || o.Facts["copy_on_write_clone"].Value != true {
			t.Fatalf("Btrfs observation=%+v", o)
		}
		set := a.Capabilities(&o, nil, a.Now())
		if set["clone_backed_copy"].Status != "supported" {
			t.Fatalf("Btrfs clone capability=%+v", set["clone_backed_copy"])
		}
	})
}

func TestMountAuthorityAndProbeFailuresFailClosed(t *testing.T) {
	t.Run("permission", func(t *testing.T) {
		a := fixtureAdapter(t, "mountinfo-plain-ext4.txt", &fixtureRunner{})
		a.ReadFile = func(string) ([]byte, error) { return nil, os.ErrPermission }
		if _, err := a.Observe(); err == nil || !strings.Contains(err.Error(), "permission") {
			t.Fatalf("permission error=%v", err)
		}
	})
	t.Run("ambiguous root", func(t *testing.T) {
		data := append(fixture(t, "mountinfo-plain-ext4.txt"), fixture(t, "mountinfo-lvm-ext4.txt")...)
		if _, err := rootMount(data); err == nil || !strings.Contains(err.Error(), "2 exact root mounts") {
			t.Fatalf("ambiguous root error=%v", err)
		}
	})
	t.Run("disappearing mount", func(t *testing.T) {
		a := fixtureAdapter(t, "mountinfo-plain-ext4.txt", &fixtureRunner{})
		a.StatFS = func(string) (FSStat, error) { return FSStat{}, os.ErrNotExist }
		if _, err := a.Observe(); err == nil || !strings.Contains(err.Error(), "stat root filesystem") {
			t.Fatalf("disappearing mount error=%v", err)
		}
	})
	t.Run("timeout degrades", func(t *testing.T) {
		runner := &fixtureRunner{outputs: map[string][]byte{}, errors: map[string]error{lsblkPath: context.DeadlineExceeded}}
		a := fixtureAdapter(t, "mountinfo-plain-ext4.txt", runner)
		o, err := a.Observe()
		if err != nil {
			t.Fatal(err)
		}
		if fact := o.Facts["shared_free_pool"]; fact.Known || fact.ProbeState != "timeout" {
			t.Fatalf("timeout fact=%+v", fact)
		}
		if set := a.Capabilities(&o, nil, a.Now()); set["free_space"].Status != "degraded" || set["free_space"].ProbeState != "timeout" {
			t.Fatalf("timeout capability=%+v", set["free_space"])
		}
	})
}

func TestGrowthRejectsMountReplacement(t *testing.T) {
	a := New()
	start := modelObservation("259:3", "2026-08-19T12:00:00Z")
	end := modelObservation("253:0", "2026-08-19T12:00:01Z")
	if _, err := a.Growth(start, end); err == nil {
		t.Fatal("growth accepted a replaced root mount")
	}
}

func modelObservation(reference, observed string) model.Observation {
	return model.Observation{CapacityKind: "filesystem", CapacityReference: reference, FreeBytes: 1, ObservedAt: observed}
}

func TestLinuxFactParsersRejectAmbiguity(t *testing.T) {
	if _, err := parseXFSReflink(append(fixture(t, "xfs-info-reflink.txt"), []byte(" reflink=0")...)); err == nil {
		t.Fatal("ambiguous XFS reflink output succeeded")
	}
	if _, _, err := parseLVS(fixture(t, "lvs-pve.json"), "/dev/does-not-exist"); err == nil {
		t.Fatal("unmatched LVM root succeeded")
	}
}
