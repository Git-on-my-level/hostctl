package linuxfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/darwinapfs"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims"
)

const (
	AdapterID      = "storage/linux-fs"
	AdapterVersion = "0.1.0"
)

const (
	mountInfoPath = "/proc/self/mountinfo"
	lsblkPath     = "/usr/bin/lsblk"
	lvsPath       = "/usr/sbin/lvs"
	vgsPath       = "/usr/sbin/vgs"
	zfsPath       = "/usr/sbin/zfs"
	zpoolPath     = "/usr/sbin/zpool"
	btrfsPath     = "/usr/bin/btrfs"
	xfsInfoPath   = "/usr/sbin/xfs_info"
)

type Runner interface {
	Run(context.Context, string, ...string) ([]byte, error)
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return boundedexec.Run(ctx, "", nil, 0, name, args...)
}

type FSStat struct {
	TotalBytes     int64
	FreeBytes      int64
	UsedBytes      int64
	AllocationUnit int64
}

type Adapter struct {
	Runner   Runner
	Now      func() time.Time
	Timeout  time.Duration
	ReadFile func(string) ([]byte, error)
	StatFS   func(string) (FSStat, error)
	ReadDir  func(string) ([]os.DirEntry, error)
	ReadLink func(string) (string, error)
	// ReadProcFile reads one bounded /proc text file (a process's maps).
	ReadProcFile func(string) ([]byte, error)
	// ProcVisibility replaces the check that listing /proc names every
	// process (no hidepid restriction applies to this caller).
	ProcVisibility func() error
	// EUID is the caller's effective user; nil means os.Geteuid. It decides
	// whether a process the scan was denied is outside the check
	// (unprivileged) or a fault (privileged).
	EUID          func() int
	processClaims func(string, string, []string) (bool, error)
	// ApplyRunner runs Git for the shared apply gates; nil means the native
	// bounded runner. ApplyToolProbe proves the Git executable is usable.
	ApplyRunner    darwinapfs.ApplyProbeRunner
	ApplyToolProbe func(context.Context, string) error
}

func New() *Adapter {
	return &Adapter{Runner: ExecRunner{}, Now: time.Now, Timeout: 5 * time.Second, ReadFile: os.ReadFile, StatFS: statFilesystem, processClaims: procclaims.ProcFSClaims, ApplyRunner: darwinapfs.ExecApplyProbeRunner{}, ApplyToolProbe: darwinapfs.ExecutableToolProbe}
}

func (*Adapter) AdapterID() string { return AdapterID }

func (a *Adapter) Observe() (model.Observation, error) {
	mountData, err := a.ReadFile(mountInfoPath)
	if err != nil {
		return model.Observation{}, fmt.Errorf("read mount authority: %w", err)
	}
	mount, err := rootMount(mountData)
	if err != nil {
		return model.Observation{}, fmt.Errorf("resolve root mount: %w", err)
	}
	stat, err := a.StatFS("/")
	if err != nil {
		return model.Observation{}, fmt.Errorf("stat root filesystem: %w", err)
	}
	if stat.TotalBytes < 0 || stat.FreeBytes < 0 || stat.UsedBytes < 0 || stat.AllocationUnit <= 0 {
		return model.Observation{}, fmt.Errorf("stat root filesystem returned invalid capacity")
	}

	mountPoint := mount.MountPoint
	fsType := mount.FilesystemType
	used := stat.UsedBytes
	o := model.Observation{
		AdapterID: AdapterID, AdapterVersion: AdapterVersion,
		ObservedAt:   a.Now().UTC().Format(time.RFC3339Nano),
		CapacityKind: "filesystem", CapacityReference: mount.MajorMinor,
		TotalBytes: stat.TotalBytes, FreeBytes: stat.FreeBytes, UsedBytes: stat.UsedBytes,
		AllocationUnit: stat.AllocationUnit,
		Devices:        []model.Device{{DeviceIdentifier: mount.Source, Name: mount.Source, MountPoint: &mountPoint, FilesystemType: &fsType, UsedBytes: &used}},
		Evidence:       []string{"proc-self-mountinfo-v1:" + mount.MajorMinor, "statfs-root-v1"},
		Facts:          map[string]model.Fact{},
	}

	switch mount.FilesystemType {
	case "zfs":
		a.probeZFS(&o, mount)
	case "btrfs":
		a.probeBtrfs(&o, mount)
	default:
		a.probeBlockTopology(&o, mount)
	}
	a.probeClone(&o, mount)
	return o, nil
}

func (a *Adapter) Growth(start, end model.Observation) (model.Growth, error) {
	if start.CapacityReference != end.CapacityReference || start.CapacityKind != end.CapacityKind {
		return model.Growth{}, fmt.Errorf("capacity domain changed during growth window")
	}
	startTime, err := time.Parse(time.RFC3339Nano, start.ObservedAt)
	if err != nil {
		return model.Growth{}, err
	}
	endTime, err := time.Parse(time.RFC3339Nano, end.ObservedAt)
	if err != nil {
		return model.Growth{}, err
	}
	seconds := endTime.Sub(startTime).Seconds()
	if seconds <= 0 {
		return model.Growth{}, fmt.Errorf("non-positive growth window")
	}
	quality := "measured"
	if seconds < 300 {
		quality = "short_noisy"
	}
	return model.Growth{BytesPerHour: float64(start.FreeBytes-end.FreeBytes) * 3600 / seconds, WindowSeconds: seconds, StartFreeBytes: start.FreeBytes, EndFreeBytes: end.FreeBytes, Quality: quality, Evidence: "two-statfs-available-space-samples-v1"}, nil
}

func (a *Adapter) Capabilities(observation *model.Observation, probeErr error, now time.Time) contract.CapabilitySet {
	probed := now.UTC().Format(time.RFC3339)
	valid := now.Add(30 * time.Second).UTC().Format(time.RFC3339)
	unknown := func() contract.Constraint {
		return contract.Constraint{Value: nil, Basis: "unknown", EvidenceKind: "unknown"}
	}
	impl := func(value any, evidence string) contract.Constraint {
		return constraint(value, "implementation", evidence, "guarantee")
	}
	probe := func(value any, evidence string) contract.Constraint {
		return constraint(value, "probe", evidence, "direct")
	}
	state := probeState(probeErr)
	unavailable := func() contract.Capability {
		constraints := map[string]contract.Constraint{}
		if probeErr != nil {
			constraints["unavailability_reason"] = probe(probeErr.Error(), "linux-fs-observe-v1")
		}
		return contract.Capability{Status: "unavailable", Executable: false, Constraints: constraints, ProbedAt: probed, ValidUntil: valid, ProbeState: state}
	}
	set := contract.CapabilitySet{}
	for name := range contract.StorageBaselines {
		set[name] = unavailable()
	}
	set["class_plan"] = contract.Capability{Status: "degraded", Executable: true, ProbedAt: probed, ValidUntil: valid, ProbeState: state, Constraints: map[string]contract.Constraint{
		"target_identity": impl("lstat_device_inode", "linux-fs-target-identity@1"), "filesystem_boundary": impl("lstat_device", "linux-fs-filesystem-boundary@1"), "open_handle_probe": unknown(), "tracked_content_probe": impl("config_named_git_sentinel", "storage-evaluator@2"), "ignored_content_probe": impl("config_named_git_sentinel", "storage-evaluator@2"), "reclaim_recoverability": impl("plan_only_no_reclaim", "storage-plan-read-only@2"), "lock_coverage": impl("readers_only", "hostctl-executable-shared-flock@1"), "degradation_reason": impl("open_handles_are_apply_time_only", "storage-plan-read-only@2"),
	}}
	set["class_apply"], set["worktree_reclaim"] = a.applyCapabilities(probed, valid)
	if probeErr != nil || observation == nil {
		return a.withBoundedness(set)
	}

	shared := observation.Facts["shared_free_pool"]
	freeConstraints := map[string]contract.Constraint{
		"measurement_scope":     probe("filesystem", "proc-self-mountinfo-v1:"+observation.CapacityReference),
		"allocation_unit_bytes": probe(observation.AllocationUnit, "statfs-root-v1"),
		"lock_coverage":         impl("m0_readers", "hostctl-executable-shared-flock@1"),
	}
	freeStatus, freeState := "degraded", shared.ProbeState
	if shared.Known {
		freeConstraints["shared_free_pool"] = probe(shared.Value, shared.Evidence)
		freeStatus, freeState = "supported", "complete"
	} else {
		freeConstraints["shared_free_pool"] = unknown()
		freeConstraints["degradation_reason"] = probe(shared.Reason, factEvidence(shared, "linux-allocation-probe-v1"))
		if freeState == "" {
			freeState = "partial"
		}
	}
	if observation.BackingPool != nil {
		freeConstraints["backing_pool_kind"] = probe(observation.BackingPool.Kind, firstEvidence(observation.BackingPool.Evidence, "linux-allocation-probe-v1"))
		freeConstraints["backing_pool_reference"] = probe(observation.BackingPool.Reference, firstEvidence(observation.BackingPool.Evidence, "linux-allocation-probe-v1"))
		if observation.BackingPool.FreeBytes != nil {
			freeConstraints["backing_pool_free_bytes"] = probe(*observation.BackingPool.FreeBytes, firstEvidence(observation.BackingPool.Evidence, "linux-allocation-probe-v1"))
		} else {
			freeConstraints["backing_pool_free_bytes"] = unknown()
			freeConstraints["degradation_reason"] = probe("backing pool free capacity was not verified", firstEvidence(observation.BackingPool.Evidence, "linux-allocation-probe-v1"))
			freeStatus, freeState = "degraded", "partial"
		}
	}
	set["free_space"] = contract.Capability{Status: freeStatus, Executable: true, ProbedAt: probed, ValidUntil: valid, ProbeState: freeState, Constraints: freeConstraints}
	set["growth_rate"] = contract.Capability{Status: "supported", Executable: true, ProbedAt: probed, ValidUntil: valid, ProbeState: "complete", Constraints: map[string]contract.Constraint{
		"observation_window": impl("explicit_two_sample", "linux-fs-growth@1"), "noise_classification": impl("window_under_300s_is_short_noisy", "linux-fs-growth@1"), "history_persistence": impl(false, "m0-no-observation-writes@1"), "lock_coverage": impl("m0_readers", "hostctl-executable-shared-flock@1"),
	}}

	clone := observation.Facts["copy_on_write_clone"]
	filesystemType := "unknown"
	if len(observation.Devices) == 1 && observation.Devices[0].FilesystemType != nil {
		filesystemType = *observation.Devices[0].FilesystemType
	}
	cloneConstraints := map[string]contract.Constraint{
		"mechanism": impl("FICLONE", "linux-ficlone-ioctl@1"), "copy_on_write": unknown(), "same_filesystem_required": impl(true, "linux-ficlone-same-filesystem@1"),
		"filesystem_type": probe(filesystemType, "proc-self-mountinfo-fstype-v1:"+filesystemType),
		"device_identity": probe(observation.CapacityReference, "proc-self-mountinfo-v1:"+observation.CapacityReference), "lock_coverage": impl("m0_readers", "hostctl-executable-shared-flock@1"),
	}
	cloneStatus, cloneExecutable, cloneState := "unavailable", false, clone.ProbeState
	if clone.Known {
		switch filesystemType {
		case "btrfs":
			cloneConstraints["copy_on_write"] = impl(clone.Value, "btrfs-ficlone-guarantee@1")
		case "ext2", "ext3", "ext4":
			cloneConstraints["copy_on_write"] = impl(clone.Value, "linux-ext-filesystem-no-ficlone@1")
		default:
			cloneConstraints["copy_on_write"] = probe(clone.Value, clone.Evidence)
		}
		if supported, _ := clone.Value.(bool); supported {
			cloneStatus, cloneExecutable, cloneState = "supported", true, "complete"
		} else {
			if filesystemType == "ext2" || filesystemType == "ext3" || filesystemType == "ext4" {
				cloneConstraints["availability_reason"] = impl("filesystem_does_not_support_reflink", "linux-ext-filesystem-no-ficlone@1")
			} else {
				cloneConstraints["availability_reason"] = probe("filesystem_reflink_feature_is_disabled", clone.Evidence)
			}
			cloneState = "complete"
		}
	} else {
		if clone.ProbeState == "partial" && strings.HasPrefix(clone.Reason, "reflink assurance is not implemented") {
			cloneConstraints["availability_reason"] = impl(clone.Reason, "linux-fs-reflink-coverage@1")
		} else {
			cloneConstraints["availability_reason"] = probe(clone.Reason, factEvidence(clone, "linux-reflink-probe-v1"))
		}
		if cloneState == "" {
			cloneState = "partial"
		}
	}
	set["clone_backed_copy"] = contract.Capability{Status: cloneStatus, Executable: cloneExecutable, ProbedAt: probed, ValidUntil: valid, ProbeState: cloneState, Constraints: cloneConstraints}
	return a.withBoundedness(set)
}

func (a *Adapter) run(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), a.timeout())
	defer cancel()
	out, err := a.Runner.Run(ctx, name, args...)
	if ctx.Err() != nil {
		return nil, fmt.Errorf("probe timeout: %w", ctx.Err())
	}
	if len(out) > boundedexec.MaxOutput {
		return nil, fmt.Errorf("probe output exceeded bound: %w", boundedexec.ErrOutputLimit)
	}
	return out, err
}

func (a *Adapter) timeout() time.Duration {
	if a.Timeout > 0 {
		return a.Timeout
	}
	return 5 * time.Second
}

func (a *Adapter) withBoundedness(set contract.CapabilitySet) contract.CapabilitySet {
	for name, capability := range set {
		if capability.Constraints == nil {
			capability.Constraints = map[string]contract.Constraint{}
		}
		capability.Constraints["authority_timeout_ms"] = constraint(a.timeout().Milliseconds(), "implementation", "linux-fs-boundedexec@1", "guarantee")
		capability.Constraints["output_limit_bytes"] = constraint(boundedexec.MaxOutput, "implementation", "linux-fs-boundedexec@1", "guarantee")
		capability.Constraints["process_cancellation"] = constraint("process_group_on_supported_unix", "implementation", "linux-fs-boundedexec@1", "guarantee")
		capability.Constraints["kernel_io_deadline"] = constraint("uninterruptible_io_may_continue", "implementation", "linux-fs-boundedexec@1", "guarantee")
		set[name] = capability
	}
	return set
}

func constraint(value any, basis, evidence, kind string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: basis, Evidence: &evidence, EvidenceKind: kind}
}

func probeState(err error) string {
	if err == nil {
		return "complete"
	}
	if strings.Contains(err.Error(), "timeout") || errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "failed"
}

func factEvidence(f model.Fact, fallback string) string {
	if f.Evidence != "" {
		return f.Evidence
	}
	return fallback
}

func firstEvidence(evidence []string, fallback string) string {
	if len(evidence) > 0 && evidence[0] != "" {
		return evidence[0]
	}
	return fallback
}

type mountRecord struct {
	MajorMinor     string
	MountPoint     string
	FilesystemType string
	Source         string
}

func rootMount(data []byte) (mountRecord, error) {
	var roots []mountRecord
	for lineNumber, raw := range bytes.Split(data, []byte{'\n'}) {
		line := strings.TrimSpace(string(raw))
		if line == "" {
			continue
		}
		parts := strings.Split(line, " ")
		separator := -1
		for i, part := range parts {
			if part == "-" {
				separator = i
				break
			}
		}
		if len(parts) < 6 || separator < 6 || len(parts) <= separator+2 {
			return mountRecord{}, fmt.Errorf("mountinfo line %d is malformed", lineNumber+1)
		}
		mountPoint, err := unescapeMountField(parts[4])
		if err != nil {
			return mountRecord{}, fmt.Errorf("mountinfo line %d mount point: %w", lineNumber+1, err)
		}
		if mountPoint != "/" {
			continue
		}
		source, err := unescapeMountField(parts[separator+2])
		if err != nil {
			return mountRecord{}, fmt.Errorf("mountinfo line %d source: %w", lineNumber+1, err)
		}
		if !validMajorMinor(parts[2]) || parts[separator+1] == "" || source == "" {
			return mountRecord{}, fmt.Errorf("mountinfo line %d root identity is invalid", lineNumber+1)
		}
		roots = append(roots, mountRecord{MajorMinor: parts[2], MountPoint: mountPoint, FilesystemType: parts[separator+1], Source: source})
	}
	if len(roots) != 1 {
		return mountRecord{}, fmt.Errorf("mountinfo yielded %d exact root mounts", len(roots))
	}
	return roots[0], nil
}

func validMajorMinor(value string) bool {
	parts := strings.Split(value, ":")
	if len(parts) != 2 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		if _, err := strconv.ParseUint(part, 10, 32); err != nil {
			return false
		}
	}
	return true
}

func unescapeMountField(value string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(value); {
		if value[i] != '\\' {
			out.WriteByte(value[i])
			i++
			continue
		}
		if i+3 >= len(value) {
			return "", fmt.Errorf("truncated escape")
		}
		octal := value[i+1 : i+4]
		n, err := strconv.ParseUint(octal, 8, 8)
		if err != nil {
			return "", fmt.Errorf("invalid escape %q", value[i:i+4])
		}
		out.WriteByte(byte(n))
		i += 4
	}
	return out.String(), nil
}

type blockDevice struct {
	Name       string        `json:"name"`
	Path       string        `json:"path"`
	Type       string        `json:"type"`
	FSType     *string       `json:"fstype"`
	UUID       *string       `json:"uuid"`
	MajorMinor string        `json:"maj:min"`
	Children   []blockDevice `json:"children"`
}

func parseLSBLK(data []byte, majorMinor string) (blockDevice, error) {
	var report struct {
		BlockDevices []blockDevice `json:"blockdevices"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil {
		return blockDevice{}, fmt.Errorf("parse lsblk JSON: %w", err)
	}
	var matches []blockDevice
	var walk func([]blockDevice)
	walk = func(devices []blockDevice) {
		for _, device := range devices {
			if device.MajorMinor == majorMinor {
				matches = append(matches, device)
			}
			walk(device.Children)
		}
	}
	walk(report.BlockDevices)
	if len(matches) != 1 {
		return blockDevice{}, fmt.Errorf("lsblk yielded %d devices for %s", len(matches), majorMinor)
	}
	return matches[0], nil
}

func (a *Adapter) probeBlockTopology(o *model.Observation, mount mountRecord) {
	data, err := a.run(lsblkPath, "--json", "--bytes", "--output", "NAME,PATH,TYPE,FSTYPE,UUID,MAJ:MIN")
	if err != nil {
		o.Facts["shared_free_pool"] = failedFact(err, "lsblk-root-topology-v1")
		return
	}
	device, err := parseLSBLK(data, mount.MajorMinor)
	if err != nil {
		o.Facts["shared_free_pool"] = failedFact(err, "lsblk-root-topology-v1")
		return
	}
	if device.UUID != nil && *device.UUID != "" {
		o.CapacityUUID = device.UUID
		o.Devices[0].UUID = device.UUID
	}
	if device.Path != "" {
		o.Devices[0].Name = device.Name
	}
	if device.Type == "lvm" {
		a.probeLVM(o, mount, device)
		return
	}
	if device.Type == "part" || device.Type == "disk" {
		o.Facts["shared_free_pool"] = model.Fact{Known: true, Value: false, Evidence: "lsblk-root-topology-v1:" + mount.MajorMinor + ":" + device.Type, ProbeState: "complete"}
		return
	}
	o.Facts["shared_free_pool"] = model.Fact{Known: false, Evidence: "lsblk-root-topology-v1:" + mount.MajorMinor, ProbeState: "partial", Reason: "unrecognized_block_allocation_type:" + device.Type}
}

type lvmLV struct {
	Name   string `json:"lv_name"`
	Path   string `json:"lv_path"`
	DMPath string `json:"lv_dm_path"`
	VGName string `json:"vg_name"`
	UUID   string `json:"lv_uuid"`
	Size   string `json:"lv_size"`
	PoolLV string `json:"pool_lv"`
	Layout string `json:"lv_layout"`
}

type lvmVG struct {
	Name  string `json:"vg_name"`
	UUID  string `json:"vg_uuid"`
	Size  string `json:"vg_size"`
	Free  string `json:"vg_free"`
	Count string `json:"lv_count"`
}

func parseLVS(data []byte, source string) (lvmLV, []lvmLV, error) {
	var report struct {
		Report []struct {
			LV []lvmLV `json:"lv"`
		} `json:"report"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return lvmLV{}, nil, fmt.Errorf("parse lvs JSON: %w", err)
	}
	if len(report.Report) != 1 {
		return lvmLV{}, nil, fmt.Errorf("lvs yielded %d reports", len(report.Report))
	}
	var matches []lvmLV
	for _, lv := range report.Report[0].LV {
		if strings.TrimSpace(lv.Path) == source || strings.TrimSpace(lv.DMPath) == source {
			matches = append(matches, lv)
		}
	}
	if len(matches) != 1 || strings.TrimSpace(matches[0].VGName) == "" {
		return lvmLV{}, nil, fmt.Errorf("lvs yielded %d logical volumes for root source", len(matches))
	}
	return matches[0], report.Report[0].LV, nil
}

func parseVGS(data []byte, name string) (lvmVG, error) {
	var report struct {
		Report []struct {
			VG []lvmVG `json:"vg"`
		} `json:"report"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return lvmVG{}, fmt.Errorf("parse vgs JSON: %w", err)
	}
	var matches []lvmVG
	for _, section := range report.Report {
		for _, vg := range section.VG {
			if strings.TrimSpace(vg.Name) == name {
				matches = append(matches, vg)
			}
		}
	}
	if len(matches) != 1 {
		return lvmVG{}, fmt.Errorf("vgs yielded %d volume groups named %s", len(matches), name)
	}
	return matches[0], nil
}

func lvmBytes(value string) (int64, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0, fmt.Errorf("empty LVM byte value")
	}
	if strings.ContainsAny(trimmed, "eE") {
		return 0, fmt.Errorf("invalid LVM byte value %q", value)
	}
	if whole, fraction, found := strings.Cut(trimmed, "."); found {
		if strings.Trim(fraction, "0") != "" {
			return 0, fmt.Errorf("invalid LVM byte value %q", value)
		}
		trimmed = whole
	}
	parsed, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || parsed < 0 {
		return 0, fmt.Errorf("invalid LVM byte value %q", value)
	}
	return parsed, nil
}

// The --config string passed to lvs and vgs suppresses LVM's own device hints
// and journal so that a read-only probe cannot write to either. Its syntax is
// version-sensitive and validated by LVM itself: `log/journal=0` was accepted by
// older releases and is rejected by 2.03.31 (Debian 13), which wants an array of
// strings. LVM reports that rejection on stderr and still exits 0 with usable
// JSON on stdout, so a stale setting here is invisible to a.run, which reads
// stdout only. Dogfooding on pve1 is what surfaced it. When changing this
// string, verify it against a real host by running the command and reading
// stderr, not by observing that parsing still works.
func (a *Adapter) probeLVM(o *model.Observation, mount mountRecord, device blockDevice) {
	lvsData, err := a.run(lvsPath, "--all", "--readonly", "--nolocking", "--nohints", "--config", `devices/hints="none" log/journal=[]`, "--reportformat", "json", "--units", "b", "--nosuffix", "--options", "lv_name,lv_path,lv_dm_path,vg_name,lv_uuid,lv_size,pool_lv,lv_layout")
	if err != nil {
		o.Facts["shared_free_pool"] = failedFact(err, "lvm-lvs-v1")
		return
	}
	lv, members, err := parseLVS(lvsData, mount.Source)
	if err != nil {
		o.Facts["shared_free_pool"] = failedFact(err, "lvm-lvs-v1")
		return
	}
	vgName := strings.TrimSpace(lv.VGName)
	poolLV := strings.TrimSpace(lv.PoolLV)
	memberNames := make([]string, 0, len(members))
	for _, member := range members {
		if strings.TrimSpace(member.VGName) != vgName {
			continue
		}
		if poolLV != "" && strings.TrimSpace(member.PoolLV) != poolLV && strings.TrimSpace(member.Name) != poolLV {
			continue
		}
		name := strings.TrimSpace(member.DMPath)
		if name == "" {
			name = strings.TrimSpace(member.Path)
		}
		if name != "" {
			memberNames = append(memberNames, name)
		}
	}
	sort.Strings(memberNames)
	if poolLV != "" {
		reference := vgName + "/" + poolLV
		o.BackingPool = &model.Pool{Kind: "lvm_thin_pool", Reference: reference, Members: memberNames, Evidence: []string{"lvm-lvs-thin-pool-v1:" + reference}}
		o.Facts["shared_free_pool"] = model.Fact{Known: false, Evidence: "lvm-lvs-thin-pool-v1:" + reference, ProbeState: "partial", Reason: "LVM thin-pool free allocation was not verified"}
		return
	}
	o.BackingPool = &model.Pool{Kind: "lvm_volume_group", Reference: vgName, Members: memberNames, Evidence: []string{"lvm-lvs-v1:" + vgName}}
	vgsData, err := a.run(vgsPath, "--readonly", "--nolocking", "--nohints", "--config", `devices/hints="none" log/journal=[]`, "--reportformat", "json", "--units", "b", "--nosuffix", "--options", "vg_name,vg_uuid,vg_size,vg_free,lv_count", vgName)
	if err != nil {
		o.Facts["shared_free_pool"] = failedFact(err, "lvm-vgs-v1:"+vgName)
		return
	}
	vg, err := parseVGS(vgsData, vgName)
	if err != nil {
		o.Facts["shared_free_pool"] = failedFact(err, "lvm-vgs-v1:"+vgName)
		return
	}
	total, totalErr := lvmBytes(vg.Size)
	free, freeErr := lvmBytes(vg.Free)
	if totalErr != nil || freeErr != nil || free > total {
		o.Facts["shared_free_pool"] = failedFact(fmt.Errorf("invalid VG capacity: size=%q free=%q", vg.Size, vg.Free), "lvm-vgs-v1:"+vgName)
		return
	}
	uuid := strings.TrimSpace(vg.UUID)
	if uuid != "" {
		o.BackingPool.UUID = &uuid
	}
	o.BackingPool.TotalBytes, o.BackingPool.FreeBytes = &total, &free
	o.BackingPool.Evidence = append(o.BackingPool.Evidence, "lvm-vgs-v1:"+vgName)
	o.Facts["shared_free_pool"] = model.Fact{Known: true, Value: true, Evidence: "lvm-lvs-vgs-v1:" + vgName, ProbeState: "complete"}
	_ = device
}

func failedFact(err error, evidence string) model.Fact {
	return model.Fact{Known: false, Evidence: evidence, ProbeState: probeState(err), Reason: err.Error()}
}

func (a *Adapter) probeZFS(o *model.Observation, mount mountRecord) {
	data, err := a.run(zfsPath, "list", "-H", "-p", "-o", "name,mountpoint,used,avail", mount.Source)
	if err != nil {
		o.Facts["shared_free_pool"] = failedFact(err, "zfs-list-root-v1")
		return
	}
	fields := strings.Split(strings.TrimSpace(string(data)), "\t")
	if len(fields) != 4 || fields[0] == "" || fields[1] != "/" {
		o.Facts["shared_free_pool"] = failedFact(fmt.Errorf("zfs list did not uniquely describe the root dataset"), "zfs-list-root-v1")
		return
	}
	poolName := strings.SplitN(fields[0], "/", 2)[0]
	poolData, err := a.run(zpoolPath, "list", "-H", "-p", "-o", "name,guid,size,free", poolName)
	if err != nil {
		o.BackingPool = &model.Pool{Kind: "zfs_pool", Reference: poolName, Members: []string{fields[0]}, Evidence: []string{"zfs-list-root-v1:" + fields[0]}}
		o.Facts["shared_free_pool"] = failedFact(err, "zpool-list-v1:"+poolName)
		return
	}
	poolFields := strings.Split(strings.TrimSpace(string(poolData)), "\t")
	if len(poolFields) != 4 || poolFields[0] != poolName {
		o.Facts["shared_free_pool"] = failedFact(fmt.Errorf("zpool list did not uniquely describe %s", poolName), "zpool-list-v1:"+poolName)
		return
	}
	total, totalErr := strconv.ParseInt(poolFields[2], 10, 64)
	free, freeErr := strconv.ParseInt(poolFields[3], 10, 64)
	if totalErr != nil || freeErr != nil || total < 0 || free < 0 || free > total {
		o.Facts["shared_free_pool"] = failedFact(fmt.Errorf("zpool capacity is invalid"), "zpool-list-v1:"+poolName)
		return
	}
	uuid := poolFields[1]
	o.BackingPool = &model.Pool{Kind: "zfs_pool", Reference: poolName, UUID: &uuid, TotalBytes: &total, FreeBytes: &free, Members: []string{fields[0]}, Evidence: []string{"zfs-list-root-v1:" + fields[0], "zpool-list-v1:" + poolName}}
	o.Facts["shared_free_pool"] = model.Fact{Known: true, Value: true, Evidence: "zfs-zpool-root-membership-v1:" + fields[0], ProbeState: "complete"}
}

func (a *Adapter) probeBtrfs(o *model.Observation, mount mountRecord) {
	data, err := a.run(btrfsPath, "filesystem", "show", "--raw", "/")
	if err != nil {
		o.Facts["shared_free_pool"] = failedFact(err, "btrfs-filesystem-show-v1")
		return
	}
	uuid, members, err := parseBtrfsShow(data)
	if err != nil {
		o.Facts["shared_free_pool"] = failedFact(err, "btrfs-filesystem-show-v1")
		return
	}
	total, free := o.TotalBytes, o.FreeBytes
	o.BackingPool = &model.Pool{Kind: "btrfs_filesystem", Reference: uuid, UUID: &uuid, TotalBytes: &total, FreeBytes: &free, Members: members, Evidence: []string{"btrfs-filesystem-show-v1:" + uuid, "statfs-root-v1"}}
	o.Facts["shared_free_pool"] = model.Fact{Known: true, Value: true, Evidence: "btrfs-filesystem-show-v1:" + uuid, ProbeState: "complete"}
	_ = mount
}

func parseBtrfsShow(data []byte) (string, []string, error) {
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	uuid := ""
	var members []string
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if index := strings.Index(line, "uuid: "); index >= 0 {
			candidate := strings.TrimSpace(line[index+len("uuid: "):])
			if fields := strings.Fields(candidate); len(fields) > 0 {
				uuid = fields[0]
			}
		}
		if index := strings.Index(line, " path "); index >= 0 {
			path := strings.TrimSpace(line[index+len(" path "):])
			if path != "" {
				members = append(members, path)
			}
		}
	}
	if uuid == "" || len(members) == 0 {
		return "", nil, fmt.Errorf("btrfs filesystem show omitted uuid or devices")
	}
	sort.Strings(members)
	return uuid, members, nil
}

func (a *Adapter) probeClone(o *model.Observation, mount mountRecord) {
	switch mount.FilesystemType {
	case "ext2", "ext3", "ext4":
		o.Facts["copy_on_write_clone"] = model.Fact{Known: true, Value: false, Evidence: "proc-self-mountinfo-fstype-v1:" + mount.FilesystemType, ProbeState: "complete"}
	case "btrfs":
		shared := o.Facts["shared_free_pool"]
		if shared.Known {
			o.Facts["copy_on_write_clone"] = model.Fact{Known: true, Value: true, Evidence: "btrfs-ficlone-implementation-v1:" + o.BackingPool.Reference, ProbeState: "complete"}
		} else {
			o.Facts["copy_on_write_clone"] = model.Fact{Known: false, Evidence: shared.Evidence, ProbeState: shared.ProbeState, Reason: "btrfs filesystem identity was not verified"}
		}
	case "xfs":
		data, err := a.run(xfsInfoPath, "/")
		if err != nil {
			o.Facts["copy_on_write_clone"] = failedFact(err, "xfs-info-reflink-v1")
			return
		}
		value, err := parseXFSReflink(data)
		if err != nil {
			o.Facts["copy_on_write_clone"] = failedFact(err, "xfs-info-reflink-v1")
			return
		}
		o.Facts["copy_on_write_clone"] = model.Fact{Known: true, Value: value, Evidence: fmt.Sprintf("xfs-info-reflink-v1:%t", value), ProbeState: "complete"}
	default:
		o.Facts["copy_on_write_clone"] = model.Fact{Known: false, Evidence: "proc-self-mountinfo-fstype-v1:" + mount.FilesystemType, ProbeState: "partial", Reason: "reflink assurance is not implemented for filesystem type " + mount.FilesystemType}
	}
}

func parseXFSReflink(data []byte) (bool, error) {
	fields := strings.Fields(string(data))
	var values []bool
	for _, field := range fields {
		if !strings.HasPrefix(field, "reflink=") {
			continue
		}
		switch strings.TrimSuffix(strings.TrimPrefix(field, "reflink="), ",") {
		case "0":
			values = append(values, false)
		case "1":
			values = append(values, true)
		default:
			return false, fmt.Errorf("xfs_info returned invalid reflink value")
		}
	}
	if len(values) != 1 {
		return false, fmt.Errorf("xfs_info returned %d reflink fields", len(values))
	}
	return values[0], nil
}
