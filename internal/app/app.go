package app

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"hostctl/internal/config"
	"hostctl/internal/configsource"
	"hostctl/internal/contract"
	"hostctl/internal/host"
	"hostctl/internal/lock"
	"hostctl/internal/schema"
	storageeval "hostctl/internal/storage/eval"
	"hostctl/internal/storage/model"
	storageplan "hostctl/internal/storage/plan"
)

var Version = "0.3.0-dev"

type StorageAdapter interface {
	AdapterID() string
	Observe() (model.Observation, error)
	Growth(model.Observation, model.Observation) (model.Growth, error)
	Capabilities(*model.Observation, error, time.Time) contract.CapabilitySet
}

type App struct {
	Now         func() time.Time
	Sleep       func(time.Duration)
	Storage     StorageAdapter
	Host        func() contract.Host
	SourcePaths func() (configsource.Paths, error)
}

func New() *App {
	return &App{Now: time.Now, Sleep: time.Sleep, Storage: defaultStorageAdapter(), Host: host.Identity, SourcePaths: configsource.DefaultPaths}
}

type Request struct {
	Command      string
	ConfigPath   string
	Class        string
	Requirements []string
	Output       string
	Remote       string
	Ref          string
	Plan         bool
}

func (a *App) Run(request Request) (contract.Envelope, int) {
	now := a.Now()
	hostIdentity := a.Host()
	if strings.HasPrefix(request.Command, "config.source.") {
		return a.runConfigSource(request, hostIdentity, now)
	}
	source, sourceStatus := a.resolveConfig(request.ConfigPath, hostIdentity.ID, now)
	envelope := contract.NewEnvelope(request.Command, now, hostIdentity, source.Identity)
	switch request.Command {
	case "version":
		envelope.Result = versionResult()
		return envelope, contract.ExitOK
	case "schema":
		entries, err := schema.List()
		if err != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "schema_bundle_unavailable", "bundled schemas could not be read", map[string]any{"error": err.Error()})
		}
		envelope.Result = map[string]any{"schemas": entries, "exit_codes": exitTable()}
		return envelope, contract.ExitOK
	case "context":
		executable, _ := os.Executable()
		envelope.Result = map[string]any{
			"config_pointer": config.DefaultPointer,
			"config_source":  sourceStatus,
			"runtime_lock":   map[string]any{"mode": "shared_executable_inode", "path": nullableString(executable), "artifact_created": false},
			"host_summary":   map[string]any{"id": hostIdentity.ID, "basis": hostIdentity.Basis, "adapter_candidate": a.Storage.AdapterID()},
			"human_gates":    []any{map[string]any{"id": "storage_destructive_approval", "status": "unavailable", "reason": "storage apply is not implemented", "evidence": "m1-read-only-scope"}},
		}
		if source.Identity.State != "ready" {
			envelope.Warnings = append(envelope.Warnings, contract.ConfigWarning(source.Identity))
		}
		return envelope, contract.ExitOK
	case "capabilities.storage", "storage.status", "storage.inventory", "storage.doctor", "storage.plan":
		return a.runStorage(request, source, envelope)
	default:
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "command is not implemented", map[string]any{"command": request.Command})
	}
}

func (a *App) resolveConfig(explicit string, hostID *string, now time.Time) (config.Source, configsource.Status) {
	if a.SourcePaths == nil {
		return config.Resolve(explicit, hostID, now), configsource.Status{State: "absent", RemoteFreshness: "unknown", CheckoutRefRelation: "unknown", Diagnostics: []string{}}
	}
	paths, err := a.SourcePaths()
	if err != nil {
		status := configsource.Status{State: "malformed", RemoteFreshness: "unknown", CheckoutRefRelation: "unknown", Diagnostics: []string{err.Error()}}
		if explicit != "" {
			return config.Resolve(explicit, hostID, now), status
		}
		return config.Source{Identity: contract.Config{State: "malformed", RemoteFreshness: "unknown", Diagnostics: []contract.ConfigDiagnostic{{Code: "config_source_paths_unavailable", Message: "managed config source paths could not be resolved", Path: "/source"}}}}, status
	}
	return config.ResolveWithManaged(explicit, hostID, now, paths)
}

func (a *App) runConfigSource(request Request, hostIdentity contract.Host, now time.Time) (contract.Envelope, int) {
	paths, err := a.SourcePaths()
	absent := contract.Config{State: "absent", RemoteFreshness: "unknown", Diagnostics: []contract.ConfigDiagnostic{}}
	envelope := contract.NewEnvelope(request.Command, now, hostIdentity, absent)
	// The side-effect class is declared by the command shape, not by whether a
	// write happened before a refusal (SPEC §8).
	if !request.Plan && (request.Command == "config.source.init" || request.Command == "config.source.update") {
		envelope.SideEffectClass = "local_operational_write"
	}
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "config_source_paths_unavailable", "config source paths could not be resolved", map[string]any{"error": err.Error()})
	}
	switch request.Command {
	case "config.source.status":
		envelope.Result = configsource.Inspect(paths, hostIdentity.ID)
		return envelope, contract.ExitOK
	case "config.source.init":
		if request.Plan {
			envelope.Result = configsource.InitPlan(paths, request.Remote, request.Ref)
			return envelope, contract.ExitOK
		}
		status, initErr := configsource.Init(paths, request.Remote, request.Ref, now)
		if initErr != nil {
			return configSourceFailure(envelope, initErr)
		}
		envelope.Result = status
		return envelope, contract.ExitOK
	case "config.source.update":
		state, stateErr := configsource.ReadState(paths)
		if stateErr != nil {
			return envelope, envelope.Fail(contract.ExitConfig, "config_source_not_configured", "config source state is unavailable", map[string]any{"error": stateErr.Error()})
		}
		if request.Plan {
			envelope.Result = configsource.UpdatePlan(paths, state)
			return envelope, contract.ExitOK
		}
		status, updateErr := configsource.Update(paths, now)
		if updateErr != nil {
			return configSourceFailure(envelope, updateErr)
		}
		envelope.Result = status
		return envelope, contract.ExitOK
	default:
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "config source command is not implemented", nil)
	}
}

func configSourceFailure(envelope contract.Envelope, err error) (contract.Envelope, int) {
	var sourceErr *configsource.Error
	if errors.As(err, &sourceErr) {
		exit := contract.ExitOperational
		if sourceErr.Refusal {
			exit = contract.ExitRefusal
		}
		return envelope, envelope.Fail(exit, sourceErr.Code, sourceErr.Message, map[string]any{"error": err.Error()})
	}
	return envelope, envelope.Fail(contract.ExitOperational, "config_source_operation_failed", "config source operation failed", map[string]any{"error": err.Error()})
}

func (a *App) runStorage(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if (request.Command == "storage.doctor" || request.Command == "storage.plan") && source.Identity.State != "ready" {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "prescription agreement requires a ready config source", contract.ConfigStateDetails(source.Identity))
	}
	storage := source.Storage
	if (request.Command == "storage.doctor" || request.Command == "storage.plan") && request.Class != "" {
		scoped, err := scopedStorage(source.Storage, request.Class)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitConfig, "storage_class_unknown", err.Error(), map[string]any{"class": request.Class})
		}
		storage = scoped
	}
	if source.Identity.State != "ready" {
		envelope.Warnings = append(envelope.Warnings, contract.ConfigWarning(source.Identity))
	}
	shared, err := lock.AcquireShared()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "shared_lock_unavailable", "M0 shared advisory lock could not be acquired", map[string]any{"error": err.Error()})
	}
	defer shared.Close()
	first, probeErr := a.Storage.Observe()
	if request.Command == "capabilities.storage" {
		set := a.Storage.Capabilities(observationPointer(first, probeErr), probeErr, a.Now())
		if validationErr := contract.ValidateCapabilities(set, contract.StorageBaselines, a.Now()); validationErr != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "capability_schema_invalid", "adapter capability projection violated its assurance schema", map[string]any{"error": validationErr.Error()})
		}
		results := make([]contract.RequirementResult, 0, len(request.Requirements))
		matched := true
		for _, expression := range request.Requirements {
			result, requirementErr := contract.MatchRequirement(set, expression)
			if requirementErr != nil {
				return envelope, envelope.Fail(contract.ExitUsage, "requirement_invalid", requirementErr.Error(), map[string]any{"requirement": expression})
			}
			results = append(results, result)
			matched = matched && result.Matched
		}
		after, _ := a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now())
		if changed := configChanged(source, after); changed {
			return envelope, envelope.Fail(contract.ExitConfig, "config_changed_during_probe", "config source changed while the host was probed", nil)
		}
		envelope.Result = map[string]any{"class": "storage", "adapter": a.Storage.AdapterID(), "capabilities": set, "requirements": results}
		if !matched {
			envelope.OK = false
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "capability_requirement_unsatisfied", Message: "one or more capability requirements were not satisfied", Details: map[string]any{"requirements": results}})
			return envelope, contract.ExitRefusal
		}
		return envelope, contract.ExitOK
	}
	if probeErr != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "storage_probe_failed", "storage capacity facts could not be verified", map[string]any{"adapter": a.Storage.AdapterID(), "error": probeErr.Error()})
	}
	var planning storagePlanningProjection
	if request.Command == "storage.plan" || request.Command == "storage.doctor" {
		capabilities := a.Storage.Capabilities(&first, nil, a.Now())
		if validationErr := contract.ValidateCapabilities(capabilities, contract.StorageBaselines, a.Now()); validationErr != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "capability_schema_invalid", "adapter capability projection violated its assurance schema", map[string]any{"error": validationErr.Error()})
		}
		planning = projectStoragePlan(storageplan.BuildInput{HostID: pointerValue(envelope.Host.ID), AdapterID: first.AdapterID, AdapterVersion: first.AdapterVersion, HostctlVersion: Version, Now: a.Now(), Source: source.Identity, Storage: storage, Capabilities: capabilities})
		if planning.Err != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "storage_plan_failed", "a frozen storage plan could not be projected", map[string]any{"error": planning.Err.Error()})
		}
	}
	if request.Command == "storage.plan" {
		for name, report := range planning.Reports {
			if report.State != "healthy" {
				return envelope, envelope.Fail(contract.ExitRefusal, "storage_class_not_plannable", "class evaluation did not satisfy its coverage and safety contract", map[string]any{"class": name, "state": report.State, "report": report})
			}
		}
		after, _ := a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now())
		if configChanged(source, after) {
			return envelope, envelope.Fail(contract.ExitConfig, "config_changed_during_probe", "config source changed while the plan was frozen", nil)
		}
		envelope.Result = planning.Artifact
		if vanished := vanishedCount(planning.Artifact); vanished > 0 {
			envelope.Warnings = append(envelope.Warnings, contract.Message{Code: "storage_plan_vanished_candidates", Message: "one or more candidates disappeared while the plan was frozen", Details: map[string]any{"vanished_candidates": vanished}})
		}
		if planning.Artifact.Limits.Truncated {
			reason := strings.Join(planning.Artifact.Limits.Reasons, ",")
			envelope.Limits = contract.Limits{Limited: true, Reason: &reason}
		}
		return envelope, contract.ExitOK
	}
	if request.Command == "storage.inventory" {
		after, _ := a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now())
		if configChanged(source, after) {
			return envelope, envelope.Fail(contract.ExitConfig, "config_changed_during_probe", "config source changed while the host was probed", nil)
		}
		envelope.Result = inventoryResult(first)
		return envelope, contract.ExitOK
	}
	a.Sleep(time.Second)
	second, err := a.Storage.Observe()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "storage_probe_failed", "the second growth sample could not be verified", map[string]any{"adapter": a.Storage.AdapterID(), "error": err.Error()})
	}
	growth, err := a.Storage.Growth(first, second)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "growth_probe_failed", "growth rate could not be derived from a stable window", map[string]any{"error": err.Error()})
	}
	if request.Command == "storage.status" {
		after, _ := a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now())
		if configChanged(source, after) {
			return envelope, envelope.Fail(contract.ExitConfig, "config_changed_during_probe", "config source changed while the host was probed", nil)
		}
		prescription := source.Storage
		if source.Identity.State != "ready" {
			prescription = nil
		}
		envelope.Result = statusResult(second, growth, prescription)
		return envelope, contract.ExitOK
	}
	after, _ := a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now())
	if configChanged(source, after) {
		return envelope, envelope.Fail(contract.ExitConfig, "config_changed_during_probe", "config source changed while the host was probed", nil)
	}
	var planLimits *storageplan.Limits
	if planning.Available {
		planLimits = &planning.Artifact.Limits
		if planning.Artifact.Limits.Truncated {
			reason := strings.Join(planning.Artifact.Limits.Reasons, ",")
			envelope.Limits = contract.Limits{Limited: true, Reason: &reason}
		}
	}
	result, healthy := doctorResult(second, growth, source.Storage, planning.Reports, planLimits)
	envelope.Result = result
	if !healthy {
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "storage_prescription_drift", Message: "host facts do not satisfy the storage prescription", Details: map[string]any{}})
		return envelope, contract.ExitRefusal
	}
	return envelope, contract.ExitOK
}

type storagePlanningProjection struct {
	Artifact  storageplan.Artifact
	Reports   map[string]storageeval.Report
	Err       error
	Available bool
}

// projectStoragePlan is the sole answer to "what action set would be produced" for both
// storage plan and storage doctor. It evaluates the selected classes once, applies each
// class's own plan budget, then projects the artifact's candidate-root and
// literal-action plan counts back into the doctor reports.
func projectStoragePlan(input storageplan.BuildInput) storagePlanningProjection {
	reports := evaluateClasses(input.Storage, input.Now)
	projection := storagePlanningProjection{Reports: reports}
	for _, report := range reports {
		if report.State != "healthy" {
			return projection
		}
	}
	input.Reports = reports
	artifact, err := storageplan.Build(input)
	projection.Artifact, projection.Err = artifact, err
	if err != nil {
		return projection
	}
	for name, counts := range artifact.ClassCounts {
		report := reports[name]
		report.PlannedCandidates = counts.PlannedCandidates
		report.PlannedActions = counts.PlannedActions
		report.VanishedCandidates = counts.VanishedCandidates
		report.Truncated = counts.Truncated
		reports[name] = report
	}
	projection.Available = true
	return projection
}

func observationPointer(observation model.Observation, err error) *model.Observation {
	if err != nil {
		return nil
	}
	return &observation
}

func configChanged(before config.Source, after config.Source) bool {
	return before.Identity.State != after.Identity.State || pointerValue(before.Identity.Digest) != pointerValue(after.Identity.Digest)
}

func pointerValue(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}
func nullableString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func inventoryResult(o model.Observation) map[string]any {
	return map[string]any{
		"adapter": map[string]any{"id": o.AdapterID, "version": o.AdapterVersion}, "observed_at": o.ObservedAt,
		"capacity": map[string]any{"kind": o.CapacityKind, "reference": o.CapacityReference, "uuid": o.CapacityUUID, "total_bytes": o.TotalBytes, "free_bytes": o.FreeBytes, "used_bytes": o.UsedBytes, "allocation_unit_bytes": o.AllocationUnit, "backing_pool": o.BackingPool, "evidence": o.Evidence},
		"devices":  o.Devices,
	}
}

func statusResult(o model.Observation, growth model.Growth, storage *config.Storage) map[string]any {
	deviceIDs := make([]string, 0, len(o.Devices))
	for _, device := range o.Devices {
		deviceIDs = append(deviceIDs, device.DeviceIdentifier)
	}
	sort.Strings(deviceIDs)
	headroom := map[string]any{"warn_free_bytes": nil, "critical_free_bytes": nil, "protected_reserve_bytes": nil, "growth_warn_bytes_per_hour": nil}
	if storage != nil {
		headroom["warn_free_bytes"] = gibBytes(storage.Headroom.WarnFreeGiB)
		headroom["critical_free_bytes"] = gibBytes(storage.Headroom.CriticalFreeGiB)
		headroom["protected_reserve_bytes"] = gibBytes(storage.Headroom.ProtectedReserveGiB)
		headroom["growth_warn_bytes_per_hour"] = float64(1<<30) * storage.Headroom.GrowthWarnGiBHour
	}
	return map[string]any{
		"adapter":  map[string]any{"id": o.AdapterID, "version": o.AdapterVersion},
		"capacity": map[string]any{"kind": o.CapacityKind, "reference": o.CapacityReference, "uuid": o.CapacityUUID, "total_bytes": o.TotalBytes, "free_bytes": o.FreeBytes, "used_bytes": o.UsedBytes, "allocation_unit_bytes": o.AllocationUnit, "device_membership": deviceIDs, "backing_pool": o.BackingPool, "evidence": o.Evidence},
		"headroom": headroom, "growth": growth,
	}
}

type finding struct {
	Code     string         `json:"code"`
	Severity string         `json:"severity"`
	Message  string         `json:"message"`
	Evidence map[string]any `json:"evidence"`
}

func doctorResult(o model.Observation, growth model.Growth, storage *config.Storage, classes map[string]storageeval.Report, planLimits *storageplan.Limits) (map[string]any, bool) {
	findings := []finding{}
	healthy := true
	critical := gibBytes(storage.Headroom.CriticalFreeGiB)
	warn := gibBytes(storage.Headroom.WarnFreeGiB)
	if o.FreeBytes <= critical {
		findings = append(findings, finding{"storage_critical_free_space", "critical", "measured capacity free space is at or below the critical threshold", map[string]any{"free_bytes": o.FreeBytes, "threshold_bytes": critical, "capacity_kind": o.CapacityKind}})
		healthy = false
	} else if o.FreeBytes <= warn {
		findings = append(findings, finding{"storage_warn_free_space", "warning", "measured capacity free space is at or below the warning threshold", map[string]any{"free_bytes": o.FreeBytes, "threshold_bytes": warn, "capacity_kind": o.CapacityKind}})
		healthy = false
	}
	growthWarn := float64(1<<30) * storage.Headroom.GrowthWarnGiBHour
	if growth.Quality == "short_noisy" {
		code := "storage_growth_short_window"
		if growth.BytesPerHour >= growthWarn {
			code = "storage_growth_rate_noisy_high"
		}
		findings = append(findings, finding{code, "information", "growth window was too short and noise-sensitive to evaluate the warning threshold", map[string]any{"bytes_per_hour": growth.BytesPerHour, "threshold_bytes_per_hour": growthWarn, "window_seconds": growth.WindowSeconds, "quality": growth.Quality}})
	} else if growth.BytesPerHour >= growthWarn {
		findings = append(findings, finding{"storage_growth_rate_high", "warning", "measured storage growth is at or above the warning threshold", map[string]any{"bytes_per_hour": growth.BytesPerHour, "threshold_bytes_per_hour": growthWarn, "window_seconds": growth.WindowSeconds}})
		healthy = false
	}
	for name, report := range classes {
		if report.State != "healthy" {
			healthy = false
			code := "storage_class_coverage_drift"
			if report.State == "indeterminate" {
				code = "storage_class_indeterminate"
			}
			findings = append(findings, finding{code, "critical", "storage class evaluation did not prove prescription coverage", map[string]any{"class": name, "state": report.State}})
		}
	}
	classList := make([]storageeval.Report, 0, len(classes))
	for _, report := range classes {
		classList = append(classList, report)
	}
	sort.Slice(classList, func(i, j int) bool { return classList[i].Name < classList[j].Name })
	result := map[string]any{
		"direction": "both", "prescription_checked": true, "healthy": healthy, "findings": findings, "classes": classList,
		"doctor_state": map[string]any{"ineffective_reclaim_streak": map[string]any{"status": "unavailable", "consecutive": nil, "reason": "storage apply and its durable operational journal are not implemented in this pass"}},
		"observation":  statusResult(o, growth, storage),
	}
	if planLimits != nil {
		result["plan_limits"] = *planLimits
	}
	return result, healthy
}

func evaluateClasses(storage *config.Storage, now time.Time) map[string]storageeval.Report {
	reports := make(map[string]storageeval.Report, len(storage.Classes))
	for name, class := range storage.Classes {
		reports[name] = storageeval.Evaluate(name, class, now)
	}
	return reports
}

func scopedStorage(storage *config.Storage, className string) (*config.Storage, error) {
	class, ok := storage.Classes[className]
	if !ok {
		return nil, fmt.Errorf("storage class %q is not in the prescription", className)
	}
	scoped := *storage
	scoped.Classes = map[string]config.Class{className: class}
	return &scoped, nil
}

func vanishedCount(artifact storageplan.Artifact) int {
	total := 0
	for _, counts := range artifact.ClassCounts {
		total += counts.VanishedCandidates
	}
	return total
}

func gibBytes(gib float64) int64 { return int64(gib * float64(uint64(1)<<30)) }

func exitTable() map[string]int {
	return map[string]int{"success": 0, "usage": 1, "refusal": 2, "partial": 3, "config": 4, "operational": 5}
}
func versionResult() map[string]any {
	return map[string]any{"version": Version, "schema_version": contract.SchemaVersion, "go_version": runtime.Version(), "target": runtime.GOOS + "/" + runtime.GOARCH, "exit_codes": exitTable()}
}

func (a *App) Parse(args []string) (Request, error) {
	request := Request{Output: "json"}
	var positionals []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--config":
			if i+1 >= len(args) || request.ConfigPath != "" {
				return Request{}, fmt.Errorf("--config requires exactly one directory")
			}
			i++
			request.ConfigPath = args[i]
		case "--output":
			if i+1 >= len(args) {
				return Request{}, fmt.Errorf("--output requires json or text")
			}
			i++
			if args[i] != "json" && args[i] != "text" {
				return Request{}, fmt.Errorf("--output requires json or text")
			}
			request.Output = args[i]
		case "--require":
			if i+1 >= len(args) {
				return Request{}, fmt.Errorf("--require needs an expression")
			}
			i++
			request.Requirements = append(request.Requirements, args[i])
		case "--class":
			if i+1 >= len(args) || request.Class != "" {
				return Request{}, fmt.Errorf("--class requires exactly one storage class name")
			}
			i++
			request.Class = args[i]
		case "--remote":
			if i+1 >= len(args) || request.Remote != "" {
				return Request{}, fmt.Errorf("--remote requires exactly one git URL")
			}
			i++
			request.Remote = args[i]
		case "--ref":
			if i+1 >= len(args) || request.Ref != "" {
				return Request{}, fmt.Errorf("--ref requires exactly one git ref")
			}
			i++
			request.Ref = args[i]
		case "--plan":
			if request.Plan {
				return Request{}, fmt.Errorf("--plan may be specified once")
			}
			request.Plan = true
		default:
			positionals = append(positionals, args[i])
		}
	}
	switch {
	case len(positionals) == 1 && (positionals[0] == "context" || positionals[0] == "schema" || positionals[0] == "version"):
		request.Command = positionals[0]
	case len(positionals) == 2 && positionals[0] == "capabilities" && positionals[1] == "storage":
		request.Command = "capabilities.storage"
	case len(positionals) == 2 && positionals[0] == "storage" && (positionals[1] == "status" || positionals[1] == "inventory" || positionals[1] == "doctor" || positionals[1] == "plan"):
		request.Command = "storage." + positionals[1]
	case len(positionals) == 3 && positionals[0] == "config" && positionals[1] == "source" && (positionals[2] == "init" || positionals[2] == "status" || positionals[2] == "update"):
		request.Command = "config.source." + positionals[2]
	default:
		return Request{}, fmt.Errorf("usage: hostctl [--config DIR] [--class NAME] {context|schema|version|capabilities storage|storage status|storage inventory|storage doctor|storage plan|config source init|status|update}")
	}
	if len(request.Requirements) > 0 && request.Command != "capabilities.storage" {
		return Request{}, fmt.Errorf("--require is valid only for capabilities storage")
	}
	if request.Class != "" && request.Command != "storage.plan" && request.Command != "storage.doctor" {
		return Request{}, fmt.Errorf("--class is valid only for storage plan and storage doctor")
	}
	if request.Command == "config.source.init" {
		if request.Remote == "" || request.Ref == "" {
			return Request{}, fmt.Errorf("config source init requires --remote and --ref")
		}
	} else if request.Remote != "" || request.Ref != "" {
		return Request{}, fmt.Errorf("--remote and --ref are valid only for config source init")
	}
	if request.Plan && request.Command != "config.source.init" && request.Command != "config.source.update" {
		return Request{}, fmt.Errorf("--plan is valid only for config source init and update")
	}
	if request.ConfigPath != "" && strings.HasPrefix(request.Command, "config.source.") {
		return Request{}, fmt.Errorf("--config is not valid for config source commands")
	}
	return request, nil
}
