package darwinapfs

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"hostctl/internal/contract"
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
	return exec.CommandContext(ctx, name, args...).Output()
}

type Volume struct {
	DeviceIdentifier string  `json:"device_identifier"`
	UUID             *string `json:"uuid"`
	Name             string  `json:"name"`
	MountPoint       *string `json:"mount_point"`
	UsedBytes        *int64  `json:"used_bytes"`
}

type Observation struct {
	AdapterID          string   `json:"adapter_id"`
	AdapterVersion     string   `json:"adapter_version"`
	ObservedAt         string   `json:"observed_at"`
	ContainerReference string   `json:"container_reference"`
	ContainerUUID      *string  `json:"container_uuid"`
	TotalBytes         int64    `json:"total_bytes"`
	FreeBytes          int64    `json:"free_bytes"`
	UsedBytes          int64    `json:"used_bytes"`
	AllocationUnit     int64    `json:"allocation_unit_bytes"`
	Volumes            []Volume `json:"volumes"`
	Evidence           []string `json:"evidence"`
}

type Growth struct {
	BytesPerHour   float64 `json:"bytes_per_hour"`
	WindowSeconds  float64 `json:"window_seconds"`
	StartFreeBytes int64   `json:"start_free_bytes"`
	EndFreeBytes   int64   `json:"end_free_bytes"`
	Quality        string  `json:"quality"`
	Evidence       string  `json:"evidence"`
}

type Adapter struct {
	Runner     Runner
	Now        func() time.Time
	Timeout    time.Duration
	AllocUnit  func(string) (int64, error)
	RootDevice func(string) (string, error)
}

func New() *Adapter {
	return &Adapter{Runner: ExecRunner{}, Now: time.Now, Timeout: 5 * time.Second, AllocUnit: statfsAllocationUnit, RootDevice: statfsRootDevice}
}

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
	ctx, cancel := context.WithTimeout(context.Background(), a.Timeout)
	defer cancel()
	data, err := a.Runner.Run(ctx, "/usr/sbin/diskutil", "apfs", "list", "-plist")
	if err != nil {
		if ctx.Err() != nil {
			return Observation{}, fmt.Errorf("diskutil probe timeout: %w", ctx.Err())
		}
		return Observation{}, fmt.Errorf("diskutil APFS probe: %w", err)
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
	observation.ObservedAt = a.Now().UTC().Format(time.RFC3339Nano)
	observation.Evidence = []string{"diskutil-apfs-list-plist-v1", "statfs-root-v1"}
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
		var volumes []Volume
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
			volumes = append(volumes, Volume{DeviceIdentifier: device, UUID: uuidPtr, Name: name, MountPoint: mountPtr, UsedBytes: usedPtr})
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
		sort.Slice(volumes, func(i, j int) bool { return volumes[i].DeviceIdentifier < volumes[j].DeviceIdentifier })
		return Observation{ContainerReference: reference, ContainerUUID: uuidPtr, TotalBytes: total, FreeBytes: free, UsedBytes: total - free, Volumes: volumes}, nil
	}
	return Observation{}, fmt.Errorf("root APFS container %q is absent from diskutil plist", rootContainer)
}

func (a *Adapter) Growth(start Observation, end Observation) (Growth, error) {
	if start.ContainerReference != end.ContainerReference {
		return Growth{}, fmt.Errorf("container changed during growth window")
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
		"target_identity": impl("lstat_device_inode", "darwin-apfs-target-identity@2"), "filesystem_boundary": impl("lstat_device", "darwin-apfs-filesystem-boundary@2"), "open_handle_probe": unknown(), "tracked_content_probe": impl("config_named_git_sentinel", "storage-evaluator@2"), "ignored_content_probe": impl("config_named_git_sentinel", "storage-evaluator@2"), "reclaim_recoverability": impl("plan_only_no_reclaim", "storage-plan-read-only@2"), "lock_coverage": impl("readers_only", "hostctl-executable-shared-flock@1"), "degradation_reason": impl("open_handles_are_apply_time_only_and_apply_is_unavailable", "storage-plan-read-only@2"),
	}}
	set["class_apply"] = contract.Capability{Status: "unavailable", Executable: false, ProbedAt: probed, ValidUntil: valid, ProbeState: probeState(probeErr), Constraints: map[string]contract.Constraint{
		"target_identity": impl("lstat_device_inode", "darwin-apfs-target-identity@2"), "filesystem_boundary": impl("lstat_device", "darwin-apfs-filesystem-boundary@2"), "open_handle_probe": unknown(), "tracked_content_probe": unknown(), "ignored_content_probe": unknown(), "reclaim_recoverability": impl("unlink_no_rollback", "darwin-unlink@1"), "lock_coverage": impl("readers_only", "hostctl-executable-shared-flock@1"), "availability_reason": impl("not_implemented", "hostctl-m1-scope@1"),
	}}
	set["worktree_reclaim"] = contract.Capability{Status: "unavailable", Executable: false, ProbedAt: probed, ValidUntil: valid, ProbeState: probeState(probeErr), Constraints: map[string]contract.Constraint{
		"registered_worktree_probe": unknown(), "tracked_content_probe": unknown(), "ignored_content_probe": unknown(), "open_handle_probe": unknown(), "lock_coverage": impl("m0_readers_only", "hostctl-executable-shared-flock@1"), "availability_reason": impl("outside_m0", "hostctl-m0-scope@1"),
	}}
	if probeErr != nil || observation == nil {
		return set
	}
	probe := func(value any, evidence string) contract.Constraint {
		return constraint(value, "probe", evidence, "direct")
	}
	set["free_space"] = contract.Capability{Status: "supported", Executable: true, ProbedAt: probed, ValidUntil: valid, ProbeState: "complete", Constraints: map[string]contract.Constraint{
		"measurement_scope":     probe("apfs_container", "diskutil-apfs-list-plist-v1:"+observation.ContainerReference),
		"shared_free_pool":      probe(true, fmt.Sprintf("diskutil-apfs-container-membership-v1:%s:%d", observation.ContainerReference, len(observation.Volumes))),
		"volume_membership":     probe(volumeIdentifiers(observation.Volumes), "diskutil-apfs-container-membership-v1:"+observation.ContainerReference),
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
		"clonefile":            impl(true, "darwin-clonefile-syscall@1"),
		"same_device_required": impl(true, "darwin-clonefile-exdev@1"),
		"device_identity":      probe(observation.ContainerReference, "diskutil-apfs-list-plist-v1"),
		"lock_coverage":        impl("m0_readers", "hostctl-executable-shared-flock@1"),
	}}
	return set
}

func constraint(value any, basis, evidence, kind string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: basis, Evidence: &evidence, EvidenceKind: kind}
}
func volumeIdentifiers(volumes []Volume) []string {
	ids := make([]string, 0, len(volumes))
	for _, volume := range volumes {
		ids = append(ids, volume.DeviceIdentifier)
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
