package model

// ApplySafety is the adapter's fail-closed verdict from the live safety probes
// run against one exact planned path immediately before removal. Safe is true
// only when every probe completed and found no blocker. Code and Detail are
// deliberately diagnostic rather than policy inputs: callers may report them,
// but may never turn a false verdict into permission to act.
// WorktreeSafetyOptions selects the destroy-scope gate set for one class.
// Remote is the containment remote for mechanical admission; Judged selects the
// judgment-admission conjunction instead. IgnoredCopiesOfPrimary waives an
// ignored file only when it holds nothing unique: byte-identical to the same
// path in the primary checkout, or a symlink pointing outside the candidate.
type WorktreeSafetyOptions struct {
	Remote                 string
	Judged                 bool
	IgnoredCopiesOfPrimary bool
	DiscardIgnored         bool
	SalvageIgnored         bool
	SalvageIgnoredMaxBytes int64
}

type ApplySafety struct {
	Safe               bool
	Code               string
	Detail             string
	AdministrativeRoot string
}

// Device is one filesystem-facing member of the capacity domain selected by
// an adapter. Fields that an authority did not report remain nil rather than
// being inferred from a device name.
type Device struct {
	DeviceIdentifier string  `json:"device_identifier"`
	UUID             *string `json:"uuid"`
	Name             string  `json:"name"`
	MountPoint       *string `json:"mount_point"`
	FilesystemType   *string `json:"filesystem_type"`
	UsedBytes        *int64  `json:"used_bytes"`
}

// Pool describes an allocation authority behind the measured filesystem.
// APFS exposes the pool as the measured capacity domain itself. Linux LVM,
// ZFS, and Btrfs adapters may expose a distinct backing pool.
type Pool struct {
	Kind       string   `json:"kind"`
	Reference  string   `json:"reference"`
	UUID       *string  `json:"uuid"`
	TotalBytes *int64   `json:"total_bytes"`
	FreeBytes  *int64   `json:"free_bytes"`
	Members    []string `json:"members"`
	Evidence   []string `json:"evidence"`
}

// Fact is an adapter-internal directly probed assurance. Unknown facts retain
// the failed probe state and reason so capability projection can fail closed.
type Fact struct {
	Known      bool
	Value      any
	Evidence   string
	ProbeState string
	Reason     string
}

type Observation struct {
	AdapterID         string          `json:"adapter_id"`
	AdapterVersion    string          `json:"adapter_version"`
	ObservedAt        string          `json:"observed_at"`
	CapacityKind      string          `json:"capacity_kind"`
	CapacityReference string          `json:"capacity_reference"`
	CapacityUUID      *string         `json:"capacity_uuid"`
	TotalBytes        int64           `json:"total_bytes"`
	FreeBytes         int64           `json:"free_bytes"`
	UsedBytes         int64           `json:"used_bytes"`
	AllocationUnit    int64           `json:"allocation_unit_bytes"`
	Devices           []Device        `json:"devices"`
	BackingPool       *Pool           `json:"backing_pool"`
	Evidence          []string        `json:"evidence"`
	Facts             map[string]Fact `json:"-"`
}

type Growth struct {
	BytesPerHour   float64 `json:"bytes_per_hour"`
	WindowSeconds  float64 `json:"window_seconds"`
	StartFreeBytes int64   `json:"start_free_bytes"`
	EndFreeBytes   int64   `json:"end_free_bytes"`
	Quality        string  `json:"quality"`
	Evidence       string  `json:"evidence"`
}
