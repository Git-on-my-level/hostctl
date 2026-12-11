package darwinapfs

import (
	"context"
	"fmt"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims"
)

const (
	AdapterID      = "storage/darwin-apfs"
	AdapterVersion = "0.1.0"
)

type Runner interface {
	Run(context.Context, string, ...string) ([]byte, error)
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return boundedexec.Run(ctx, "", nil, 0, name, args...)
}

type Device = model.Device
type Observation = model.Observation
type Growth = model.Growth

type Adapter struct {
	Runner         Runner
	ApplyRunner    ApplyProbeRunner
	ApplyToolProbe func(context.Context, string) error
	processClaims  func(context.Context, string) (bool, error)
	Now            func() time.Time
	Timeout        time.Duration
	// DirectoryProbeTimeout bounds the recursive `lsof +D` open-handle walk,
	// whose runtime scales with the subtree under reclaim. Zero means the
	// 60-second default; Timeout keeps governing every point probe.
	DirectoryProbeTimeout time.Duration
	AllocUnit             func(string) (int64, error)
	RootDevice            func(string) (string, error)
	// OpenHandleProbe replaces the lsof open-handle probe when non-nil. It is
	// the one platform-specific gate in the apply safety conjunction: the git,
	// tracked-content, ignored-content, credential and worktree gates below it
	// are platform-neutral, so another adapter reuses them by supplying only
	// this probe. It must fail closed exactly as the lsof probe does.
	OpenHandleProbe func(ctx context.Context, path string, directory bool) model.ApplySafety
}

func New() *Adapter {
	a := &Adapter{Runner: ExecRunner{}, ApplyRunner: ExecApplyProbeRunner{}, ApplyToolProbe: ExecutableToolProbe, Now: time.Now, Timeout: 30 * time.Second, DirectoryProbeTimeout: 60 * time.Second, AllocUnit: statfsAllocationUnit, RootDevice: statfsRootDevice}
	if runtime.GOOS == "darwin" {
		a.processClaims = procclaims.ScanDarwin
	}
	return a
}

// UseProcessTable makes the process-claim gate read table instead of the live
// kernel process table. The gate's logic, retries and refusals are unchanged;
// only the source is. Tests whose subject is not the live process table use
// it; production adapters come from New and read the kernel.
func (a *Adapter) UseProcessTable(table procclaims.Table) {
	a.processClaims = procclaims.Scanner{Table: table}.Scan
}

func (*Adapter) AdapterID() string { return AdapterID }

func statfsAllocationUnit(path string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Bsize), nil
}

var apfsVolumeDevice = regexp.MustCompile(`^/dev/(disk[0-9]+)s[0-9]+(?:s[0-9]+)?$`)

func rootContainerReference(device string) (string, error) {
	matches := apfsVolumeDevice.FindStringSubmatch(device)
	if matches == nil {
		return "", fmt.Errorf("root device %q is not an APFS volume device", device)
	}
	return matches[1], nil
}

func (a *Adapter) Observe() (Observation, error) {
	rootDevice, err := a.RootDevice("/")
	if err != nil {
		return Observation{}, fmt.Errorf("read root device: %w", err)
	}
	rootContainer, err := rootContainerReference(rootDevice)
	if err != nil {
		return Observation{}, fmt.Errorf("resolve root APFS container: %w", err)
	}
	data, err := a.listRootContainer(rootContainer)
	if err != nil {
		return Observation{}, err
	}
	if len(data) > boundedexec.MaxOutput {
		return Observation{}, fmt.Errorf("diskutil APFS output exceeded bound: %w", boundedexec.ErrOutputLimit)
	}
	root, err := parsePlist(data)
	if err != nil {
		return Observation{}, fmt.Errorf("parse diskutil plist: %w", err)
	}
	observation, err := observationForRoot(root, rootContainer)
	if err != nil {
		return Observation{}, err
	}
	unit, err := a.AllocUnit("/")
	if err != nil || unit <= 0 {
		return Observation{}, fmt.Errorf("statfs allocation unit: %w", err)
	}
	observation.AllocationUnit = unit
	observation.AdapterID = AdapterID
	observation.AdapterVersion = AdapterVersion
	observation.CapacityKind = "apfs_container"
	observation.ObservedAt = a.Now().UTC().Format(time.RFC3339Nano)
	observation.Evidence = []string{"diskutil-apfs-list-plist-v1", "statfs-root-v1"}
	shared := model.Fact{Known: true, Value: true, Evidence: fmt.Sprintf("diskutil-apfs-container-membership-v1:%s:%d", observation.CapacityReference, len(observation.Devices)), ProbeState: "complete"}
	observation.Facts = map[string]model.Fact{"shared_free_pool": shared}
	poolTotal, poolFree := observation.TotalBytes, observation.FreeBytes
	observation.BackingPool = &model.Pool{Kind: "apfs_container", Reference: observation.CapacityReference, UUID: observation.CapacityUUID, TotalBytes: &poolTotal, FreeBytes: &poolFree, Members: deviceIdentifiers(observation.Devices), Evidence: []string{"diskutil-apfs-list-plist-v1"}}
	return observation, nil
}

func observationForRoot(root map[string]any, rootContainer string) (Observation, error) {
	containers, ok := array(root, "Containers")
	if !ok || len(containers) == 0 {
		return Observation{}, fmt.Errorf("diskutil plist omitted APFS containers")
	}
	for _, rawContainer := range containers {
		container, ok := rawContainer.(map[string]any)
		if !ok {
			return Observation{}, fmt.Errorf("diskutil container is not a dictionary")
		}
		volumesRaw, ok := array(container, "Volumes")
		if !ok {
			return Observation{}, fmt.Errorf("diskutil container omitted volumes")
		}
		reference, ok := firstString(container, "ContainerReference", "APFSContainerReference")
		if !ok {
			return Observation{}, fmt.Errorf("diskutil APFS container omitted reference")
		}
		if reference != rootContainer {
			continue
		}
		var devices []Device
		for _, rawVolume := range volumesRaw {
			volumeMap, ok := rawVolume.(map[string]any)
			if !ok {
				return Observation{}, fmt.Errorf("diskutil volume is not a dictionary")
			}
			device, _ := stringValue(volumeMap, "DeviceIdentifier")
			name, _ := stringValue(volumeMap, "Name")
			mount, hasMount := stringValue(volumeMap, "MountPoint")
			var mountPtr *string
			if hasMount && mount != "" {
				mountPtr = &mount
			}
			uuid, hasUUID := firstString(volumeMap, "APFSVolumeUUID", "VolumeUUID")
			var uuidPtr *string
			if hasUUID {
				uuidPtr = &uuid
			}
			used, hasUsed := firstInt(volumeMap, "CapacityInUse", "VolumeSize")
			var usedPtr *int64
			if hasUsed {
				usedPtr = &used
			}
			if device == "" {
				return Observation{}, fmt.Errorf("diskutil volume omitted device identifier")
			}
			filesystemType := "apfs"
			devices = append(devices, Device{DeviceIdentifier: device, UUID: uuidPtr, Name: name, MountPoint: mountPtr, FilesystemType: &filesystemType, UsedBytes: usedPtr})
		}
		total, ok := firstInt(container, "CapacityCeiling")
		if !ok || total < 0 {
			return Observation{}, fmt.Errorf("root APFS container omitted capacity ceiling")
		}
		free, ok := firstInt(container, "CapacityFree")
		if !ok || free < 0 || free > total {
			return Observation{}, fmt.Errorf("root APFS container has invalid free capacity")
		}
		uuid, hasUUID := firstString(container, "APFSContainerUUID", "ContainerUUID")
		var uuidPtr *string
		if hasUUID {
			uuidPtr = &uuid
		}
		sort.Slice(devices, func(i, j int) bool { return devices[i].DeviceIdentifier < devices[j].DeviceIdentifier })
		return Observation{CapacityReference: reference, CapacityUUID: uuidPtr, TotalBytes: total, FreeBytes: free, UsedBytes: total - free, Devices: devices}, nil
	}
	return Observation{}, fmt.Errorf("root APFS container %q is absent from diskutil plist", rootContainer)
}

func (a *Adapter) Growth(start Observation, end Observation) (Growth, error) {
	if start.CapacityReference != end.CapacityReference || start.CapacityKind != end.CapacityKind {
		return Growth{}, fmt.Errorf("capacity domain changed during growth window")
	}
	startTime, err := time.Parse(time.RFC3339Nano, start.ObservedAt)
	if err != nil {
		return Growth{}, err
	}
	endTime, err := time.Parse(time.RFC3339Nano, end.ObservedAt)
	if err != nil {
		return Growth{}, err
	}
	seconds := endTime.Sub(startTime).Seconds()
	if seconds <= 0 {
		return Growth{}, fmt.Errorf("non-positive growth window")
	}
	// Positive growth means used space increased, which is free-space decrease.
	rate := float64(start.FreeBytes-end.FreeBytes) * 3600 / seconds
	quality := "measured"
	if seconds < 300 {
		quality = "short_noisy"
	}
	return Growth{BytesPerHour: rate, WindowSeconds: seconds, StartFreeBytes: start.FreeBytes, EndFreeBytes: end.FreeBytes, Quality: quality, Evidence: "two-container-free-space-samples-v1"}, nil
}

func (a *Adapter) Capabilities(observation *Observation, probeErr error, now time.Time) contract.CapabilitySet {
	probed := now.UTC().Format(time.RFC3339)
	valid := now.Add(30 * time.Second).UTC().Format(time.RFC3339)
	unavailable := func() contract.Capability {
		constraints := map[string]contract.Constraint{}
		if probeErr != nil {
			evidence := "diskutil-apfs-list-plist-v1"
			constraints["unavailability_reason"] = contract.Constraint{Value: probeState(probeErr), Basis: "probe", Evidence: &evidence, EvidenceKind: "direct"}
		}
		return contract.Capability{Status: "unavailable", Executable: false, Constraints: constraints, ProbedAt: probed, ValidUntil: valid, ProbeState: probeState(probeErr)}
	}
	set := contract.CapabilitySet{}
	for name := range contract.StorageBaselines {
		set[name] = unavailable()
	}
	unknown := func() contract.Constraint {
		return contract.Constraint{Value: nil, Basis: "unknown", Evidence: nil, EvidenceKind: "unknown"}
	}
	impl := func(value any, evidence string) contract.Constraint {
		return constraint(value, "implementation", evidence, "guarantee")
	}
	set["class_plan"] = contract.Capability{Status: "degraded", Executable: true, ProbedAt: probed, ValidUntil: valid, ProbeState: probeState(probeErr), Constraints: map[string]contract.Constraint{
		"target_identity": impl("lstat_device_inode", "darwin-apfs-target-identity@2"), "filesystem_boundary": impl("lstat_device", "darwin-apfs-filesystem-boundary@2"), "open_handle_probe": unknown(), "tracked_content_probe": impl("config_named_git_sentinel", "storage-evaluator@2"), "ignored_content_probe": impl("config_named_git_sentinel", "storage-evaluator@2"), "reclaim_recoverability": impl("plan_only_no_reclaim", "storage-plan-read-only@2"), "lock_coverage": impl("readers_only", "hostctl-executable-shared-flock@1"), "degradation_reason": impl("open_handles_are_apply_time_only", "storage-plan-read-only@2"),
	}}
	applyConstraints := applyBaselineConstraints()
	applyConstraints["apply_probe_tools"] = unknown()
	if probeErr != nil {
		evidence := "diskutil-apfs-list-plist-v1"
		applyConstraints["availability_reason"] = contract.Constraint{Value: "storage_observation_" + probeState(probeErr), Basis: "probe", Evidence: &evidence, EvidenceKind: "direct"}
	} else {
		applyConstraints["availability_reason"] = impl("storage_observation_unavailable", "darwin-apply-capability@1")
	}
	set["class_apply"] = contract.Capability{Status: "unavailable", Executable: false, ProbedAt: probed, ValidUntil: valid, ProbeState: probeState(probeErr), Constraints: applyConstraints}
	set["worktree_reclaim"] = contract.Capability{Status: "unavailable", Executable: false, ProbedAt: probed, ValidUntil: valid, ProbeState: probeState(probeErr), Constraints: map[string]contract.Constraint{
		"registered_worktree_probe": unknown(), "tracked_content_probe": unknown(), "ignored_content_probe": unknown(), "open_handle_probe": unknown(), "lock_coverage": impl("m0_readers_only", "hostctl-executable-shared-flock@1"), "availability_reason": impl("outside_m0", "hostctl-m0-scope@1"),
	}}
	if probeErr != nil || observation == nil {
		return a.withBoundedness(set)
	}
	set["class_apply"] = a.applyCapability(now)
	set["worktree_reclaim"] = a.worktreeReclaimCapability(now)
	probe := func(value any, evidence string) contract.Constraint {
		return constraint(value, "probe", evidence, "direct")
	}
	set["free_space"] = contract.Capability{Status: "supported", Executable: true, ProbedAt: probed, ValidUntil: valid, ProbeState: "complete", Constraints: map[string]contract.Constraint{
		"measurement_scope":     probe("apfs_container", "diskutil-apfs-list-plist-v1:"+observation.CapacityReference),
		"shared_free_pool":      probe(true, fmt.Sprintf("diskutil-apfs-container-membership-v1:%s:%d", observation.CapacityReference, len(observation.Devices))),
		"volume_membership":     probe(deviceIdentifiers(observation.Devices), "diskutil-apfs-container-membership-v1:"+observation.CapacityReference),
		"allocation_unit_bytes": probe(observation.AllocationUnit, "statfs-root-v1"),
		"lock_coverage":         impl("m0_readers", "hostctl-executable-shared-flock@1"),
	}}
	set["growth_rate"] = contract.Capability{Status: "supported", Executable: true, ProbedAt: probed, ValidUntil: valid, ProbeState: "complete", Constraints: map[string]contract.Constraint{
		"observation_window":   impl("explicit_two_sample", "darwin-apfs-growth@1"),
		"noise_classification": impl("window_under_300s_is_short_noisy", "darwin-apfs-growth@1"),
		"history_persistence":  impl(false, "m0-no-observation-writes@1"),
		"lock_coverage":        impl("m0_readers", "hostctl-executable-shared-flock@1"),
	}}
	set["clone_backed_copy"] = contract.Capability{Status: "supported", Executable: true, ProbedAt: probed, ValidUntil: valid, ProbeState: "complete", Constraints: map[string]contract.Constraint{
		"mechanism":                impl("clonefile", "darwin-clonefile-syscall@1"),
		"copy_on_write":            impl(true, "darwin-clonefile-syscall@1"),
		"same_filesystem_required": impl(true, "darwin-clonefile-exdev@1"),
		"device_identity":          probe(observation.CapacityReference, "diskutil-apfs-list-plist-v1"),
		"lock_coverage":            impl("m0_readers", "hostctl-executable-shared-flock@1"),
	}}
	return a.withBoundedness(set)
}

// listRootContainer reads the root container's APFS facts from the platform's
// own authority. The first attempt enumerates every container on the host;
// when that whole-set enumeration misses its deadline, one cheaper retry
// names the root container so diskutil only resolves the container this
// adapter reports on. The retry still runs under the same bounded deadline
// and fails closed: a probe that cannot be verified is never a capacity fact,
// and no recheck is skipped in order to proceed. It reads device metadata
// only — it never walks reclaim-target contents.
func (a *Adapter) listRootContainer(rootContainer string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), a.timeout())
	defer cancel()
	data, err := a.Runner.Run(ctx, "/usr/sbin/diskutil", "apfs", "list", "-plist")
	if ctx.Err() == nil && err == nil {
		return data, nil
	}
	whole := err
	if ctx.Err() != nil {
		whole = fmt.Errorf("diskutil probe timeout: %w", ctx.Err())
	}
	retryCtx, retryCancel := context.WithTimeout(context.Background(), a.timeout())
	defer retryCancel()
	retry, retryErr := a.Runner.Run(retryCtx, "/usr/sbin/diskutil", "apfs", "list", "-plist", rootContainer)
	if retryCtx.Err() != nil {
		return nil, fmt.Errorf("diskutil probe timeout after whole-set and root-container attempts: %w (root container attempt: %v)", retryCtx.Err(), retryErr)
	}
	if retryErr != nil {
		return nil, fmt.Errorf("diskutil APFS probe after whole-set and root-container attempts: %w; whole-set attempt: %v", retryErr, whole)
	}
	return retry, nil
}

func (a *Adapter) timeout() time.Duration {
	if a.Timeout > 0 {
		return a.Timeout
	}
	return 30 * time.Second
}

func (a *Adapter) withBoundedness(set contract.CapabilitySet) contract.CapabilitySet {
	for name, capability := range set {
		if capability.Constraints == nil {
			capability.Constraints = map[string]contract.Constraint{}
		}
		capability.Constraints["authority_timeout_ms"] = constraint(a.timeout().Milliseconds(), "implementation", "darwin-apfs-boundedexec@1", "guarantee")
		capability.Constraints["output_limit_bytes"] = constraint(boundedexec.MaxOutput, "implementation", "darwin-apfs-boundedexec@1", "guarantee")
		capability.Constraints["process_cancellation"] = constraint("process_group_on_supported_unix", "implementation", "darwin-apfs-boundedexec@1", "guarantee")
		capability.Constraints["kernel_io_deadline"] = constraint("uninterruptible_io_may_continue", "implementation", "darwin-apfs-boundedexec@1", "guarantee")
		set[name] = capability
	}
	return set
}

func constraint(value any, basis, evidence, kind string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: basis, Evidence: &evidence, EvidenceKind: kind}
}
func deviceIdentifiers(devices []Device) []string {
	ids := make([]string, 0, len(devices))
	for _, device := range devices {
		ids = append(ids, device.DeviceIdentifier)
	}
	sort.Strings(ids)
	return ids
}
func probeState(err error) string {
	if err == nil {
		return "complete"
	}
	if strings.Contains(err.Error(), "timeout") {
		return "timeout"
	}
	return "failed"
}
func array(m map[string]any, key string) ([]any, bool) {
	value, ok := m[key]
	if !ok {
		return nil, false
	}
	out, ok := value.([]any)
	return out, ok
}
func stringValue(m map[string]any, key string) (string, bool) {
	value, ok := m[key]
	if !ok {
		return "", false
	}
	out, ok := value.(string)
	return out, ok
}
func firstString(m map[string]any, keys ...string) (string, bool) {
	for _, key := range keys {
		if value, ok := stringValue(m, key); ok {
			return value, true
		}
	}
	return "", false
}
func firstInt(m map[string]any, keys ...string) (int64, bool) {
	for _, key := range keys {
		if value, ok := m[key].(int64); ok {
			return value, true
		}
	}
	return 0, false
}
