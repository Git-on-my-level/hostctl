package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/recovery"
	"io"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/host"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
	"github.com/Git-on-my-level/hostctl/internal/managedfiles"
	managedconfig "github.com/Git-on-my-level/hostctl/internal/managedfiles/config"
	"github.com/Git-on-my-level/hostctl/internal/packages"
	packageconfig "github.com/Git-on-my-level/hostctl/internal/packages/config"
	"github.com/Git-on-my-level/hostctl/internal/schema"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
	"github.com/Git-on-my-level/hostctl/internal/secrets/darwinkeychain"
	"github.com/Git-on-my-level/hostctl/internal/services"
	serviceconfig "github.com/Git-on-my-level/hostctl/internal/services/config"
	"github.com/Git-on-my-level/hostctl/internal/services/procfact"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims"
	"github.com/Git-on-my-level/hostctl/internal/storage/review"
	"github.com/Git-on-my-level/hostctl/internal/supervisor"
)

// Version is what an unreleased build reports. `make release` overrides it
// with the tag via -ldflags, so this literal is only ever seen by a binary
// built straight from a working tree — which is exactly when it must not
// claim to be the last release.
var Version = "0.4.0-dev"

type StorageAdapter interface {
	AdapterID() string
	Observe() (model.Observation, error)
	Growth(model.Observation, model.Observation) (model.Growth, error)
	Capabilities(*model.Observation, error, time.Time) contract.CapabilitySet
}

// StorageApplySafetyProber is deliberately narrower than StorageAdapter so a
// platform whose apply contract is unavailable (notably Linux today) does not
// have to pretend to implement destructive safety. A class_apply capability
// may be supported only when the selected adapter implements this hook.
// StorageGitObjectGarbageProber gates a file Git has just re-reported as
// object-store garbage, where no work tree exists to probe.
type StorageGitObjectGarbageProber interface {
	ProbeGitObjectGarbageApplySafety(context.Context, string) model.ApplySafety
}

type StorageGeneratedFixtureProber interface {
	ProbeGeneratedFixtureCredentials(context.Context, string, []config.GeneratedFixtureProof) model.ApplySafety
	ProbeApplySafetyWithGeneratedFixtures(context.Context, string, []config.GeneratedFixtureProof) model.ApplySafety
}

type StorageApplySafetyProber interface {
	ProbeApplySafety(string) model.ApplySafety
}

// StorageOpenHandleProber answers only whether anything holds the target
// open. Recovery actions need exactly that and nothing more.
type StorageOpenHandleProber interface {
	ProbeOpenHandles(ctx context.Context, path string, directory bool) model.ApplySafety
}

// StorageWorktreeApplySafetyProber is the destroy-scope gate set. It is kept
// separate because tracked repository content blocks ordinary cache reclaim
// but is expected in a whole linked worktree.
type StorageWorktreeApplySafetyProber interface {
	ProbeWorktreeApplySafety(path, remote string) model.ApplySafety
}

// StorageWorktreeSafetyOptionsProber is the destroy-scope gate set with a
// class's opt-in members applied. A class that declares one of those members
// requires this hook; without it the candidate is refused, never probed with
// the member silently dropped.
type StorageWorktreeSafetyOptionsProber interface {
	ProbeWorktreeApplySafetyOptions(ctx context.Context, path string, options model.WorktreeSafetyOptions) model.ApplySafety
}

// StorageWorktreeFinalContentActivityProber rechecks local ignored content and
// activity after archival, without re-running network or private-lock probes.
type StorageWorktreeFinalContentActivityProber interface {
	ProbeWorktreeContentActivity(context.Context, string, model.WorktreeSafetyOptions) model.ApplySafety
}

// StorageWorktreeIgnoredContentProber supplies a fresh read-only admission
// check before whole-worktree candidates spend planning quotas. Final native
// removal independently repeats its full safety conjunction.
type StorageWorktreeIgnoredContentProber interface {
	ProbeWorktreeIgnoredContent(context.Context, string, bool) model.ApplySafety
}

// StorageLeftoverWorktreeProber is the unregistered leftover destroy path:
// a gitdir file the live registry does not claim. It must not use
// git worktree remove or origin-sync.
type StorageLeftoverWorktreeProber interface {
	ProbeLeftoverWorktreeApplySafety(path string) model.ApplySafety
}

type App struct {
	Progress                  io.Writer
	Now                       func() time.Time
	Sleep                     func(time.Duration)
	Storage                   StorageAdapter
	Secrets                   secrets.Adapter
	Packages                  packages.Adapter
	ManagedFiles              managedfiles.Adapter
	Services                  services.Adapter
	ManagedFilesSharedLock    func() (io.Closer, error)
	ManagedFilesExclusiveLock func() (io.Closer, error)
	Supervisor                supervisor.Adapter
	Host                      func() contract.Host
	SourcePaths               func() (configsource.Paths, error)
	SupervisorPaths           func(config.Source) (supervisor.Paths, error)
	ConfigSourceSchedulePaths func() (supervisor.Paths, error)
	// ApplyRemove and ApplyBeforeAction are narrow test seams around the only
	// destructive syscall in hostctl. Production leaves them nil and therefore
	// uses os.Remove with no callback.
	ApplyRemove       func(string) error
	ApplyBeforeAction func(int, storageplan.Action)
	// ApplyMeasure and ApplyRemoveDirectory are test seams for directory-unit
	// measurement and recursive removal. Production leaves them nil.
	// PlanMeasure is the matching planning-accounting seam; nil in production.
	PlanMeasure  func(context.Context, string) (int64, error)
	ApplyMeasure func(context.Context, string, os.FileInfo, bool) (int64, error)
	// RecoveryAuthority is a test seam for the retained-recovery review
	// authority; production uses the shipped anx reader.
	RecoveryAuthority    func(config.RecoveryReview) recovery.Authority
	ApplyRemoveDirectory func(context.Context, string) error
	// ApplyBudget is an optional invocation budget used by fault-injection tests.
	// Production derives item, byte, time, and probe ceilings from the frozen
	// plan; callers cannot weaken them through argv.
	ApplyBudget *ApplyBudget
	// ClaimFreshWait bounds how long apply waits for an active-claim
	// document that is stale at the moment a candidate is checked. Zero never
	// waits (tests); production waits a few publish intervals.
	ClaimFreshWait time.Duration
	// ObserveProcesses is a test seam for the built-in claims publisher's
	// process observation; production uses procclaims.Observe.
	ObserveProcesses func(context.Context) (procclaims.Observation, error)
	// AutoLockWait bounds how long storage auto waits for the exclusive
	// storage lock before recording a contention skip. Zero never waits
	// (tests); production uses defaultAutoLockWait.
	AutoLockWait time.Duration
	// LockWaitSleep is the cancellable pause between storage-lock attempts.
	// Nil uses a real timer; tests inject a fake clock through it and Now.
	LockWaitSleep func(context.Context, time.Duration) error
	// Context is the parent of cancellable waits. Nil means Background;
	// storage auto additionally cancels its lock wait on SIGINT or SIGTERM.
	Context context.Context
	Input   io.Reader
	// ProcessLookup is the application-readiness pid probe. Production leaves
	// it nil and reads the kernel process table.
	ProcessLookup procfact.Inspector
}

// defaultClaimFreshWait covers several publisher ticks of a minutely claims
// authority without letting one stale document stall a run indefinitely.
const defaultClaimFreshWait = 150 * time.Second

// defaultAutoLockWait is storage auto's bounded wait for the storage lock. It
// stays below the five-minute minimum supervisor interval the config validator
// admits, so a waiting tick gives up before the fastest permitted next tick is
// due, and is a small fraction of the hourly default cadence and of the
// fifteen-minute evaluation budget that follows admission. It is long enough
// to outlast a doctor, plan, review, or short per-class apply.
const defaultAutoLockWait = 3 * time.Minute

// claimFreshPoll is how often a stale claims document is re-read while waiting.
const claimFreshPoll = 5 * time.Second

func New() *App {
	return &App{Now: time.Now, Sleep: time.Sleep, Storage: defaultStorageAdapter(), Secrets: defaultSecretsAdapter(), Packages: defaultPackagesAdapter(), ManagedFiles: defaultManagedFilesAdapter(), Services: defaultServicesAdapter(), ManagedFilesSharedLock: defaultManagedFilesSharedLock, ManagedFilesExclusiveLock: defaultManagedFilesExclusiveLock, Supervisor: supervisor.Default(), Host: host.Identity, SourcePaths: configsource.DefaultPaths, SupervisorPaths: defaultSupervisorPaths, ClaimFreshWait: defaultClaimFreshWait, AutoLockWait: defaultAutoLockWait, Input: os.Stdin}
}

type Request struct {
	Command      string
	ConfigPath   string
	Class        string
	Requirements []string
	Output       string
	Remote       string
	Ref          string
	Topic        string
	Code         string
	Plan         bool
	// PlanPath is the `--plan <path>` argument of `storage apply`: the one
	// explicit reference to a complete plan artifact SPEC §5 requires. It is a
	// separate field from Plan because the same flag token is a boolean dry-run
	// switch for `config source init|update`.
	PlanPath  string
	DryRun    bool
	Operation string
	// MatchedSet is the inventory-only opt-in that includes the pre-budget
	// matched candidate paths in the result. Default inventory stays bounded.
	MatchedSet bool
	// Acknowledgements are the `--acknowledgement <path>` documents presented
	// to `storage plan`, one per review class. Each names the class it
	// approves, so the flag may repeat and order does not matter.
	Acknowledgements []string
	WorkspaceRef     string
	WorkspaceBytes   int64
	Owner            string
	SecretRef        string
	Overwrite        bool
	Attended         bool
	// Roots are the repeatable `--root DIR` arguments of `storage init`: the
	// directories that hold git checkouts and linked worktrees.
	Roots []string
}

// Run dispatches the request, preserves explicit follow-up selections, and
// enforces SPEC §7's rule that every doctor carries a next action. These rules
// are enforced here,
// once, rather than at each doctor's return sites: a doctor refuses from its
// verdict, from a missing class prescription, from an unavailable lock and from
// an adapter error, and a rule honoured at only the paths someone remembered is
// the rule that produced the empty next_actions array it exists to prevent.
func (a *App) Run(request Request) (contract.Envelope, int) {
	switch request.Command {
	case "storage.auto", "storage.judge", "storage.publish-claims", "config.source.update":
		// The commands derived supervisor units run keep those units' logs
		// bounded; rotation touches only the inode this process writes to.
		if home, err := os.UserHomeDir(); err == nil {
			supervisor.RotateOwnLogs(home, supervisor.DerivedLogLimitBytes)
		}
	}
	envelope, exit := a.run(request)
	ensureDoctorNextAction(&envelope, request.Command)
	for i := range envelope.NextActions {
		if argv, ok := envelope.NextActions[i].Details["argv"].([]string); ok {
			envelope.NextActions[i].Details["argv"] = a.scopeFollowupArgv(request, argv)
		}
	}
	return envelope, exit
}

// ensureDoctorNextAction enforces SPEC §7's floor: a doctor envelope that named
// no action of its own gets that subsystem's own read-only status command,
// which shows the detail behind the verdict. A doctor that already named an
// action keeps it — the fallback is a floor, not a replacement, so storage
// doctor's prescribed next_storage_plan survives unchanged.
func ensureDoctorNextAction(envelope *contract.Envelope, command string) {
	if len(envelope.NextActions) != 0 {
		return
	}
	switch command {
	case "doctor":
		envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_context", Message: "inspect the host identity, config source and runtime locks this fan-out judged", Details: map[string]any{"argv": []string{"hostctl", "context"}}})
	case "storage.doctor":
		envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_storage_status", Message: "inspect the storage classes and observed capacity behind this verdict", Details: map[string]any{"argv": []string{"hostctl", "storage", "status"}}})
	case "services.doctor":
		envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_services_status", Message: "inspect the per-unit service references behind this verdict", Details: map[string]any{"argv": []string{"hostctl", "services", "status"}}})
	case "packages.doctor":
		envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_packages_status", Message: "inspect the per-package references behind this verdict", Details: map[string]any{"argv": []string{"hostctl", "packages", "status"}}})
	case "managed-files.doctor":
		envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_managed_files_status", Message: "inspect the managed-file references behind this verdict", Details: map[string]any{"argv": []string{"hostctl", "managed-files", "status"}}})
	case "secrets.doctor":
		envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_secrets_status", Message: "inspect the secret references behind this verdict", Details: map[string]any{"argv": []string{"hostctl", "secrets", "status"}}})
	}
}

func (a *App) run(request Request) (contract.Envelope, int) {
	if a.Secrets == nil {
		a.Secrets = defaultSecretsAdapter()
	}
	if a.Packages == nil {
		a.Packages = defaultPackagesAdapter()
	}
	if a.ManagedFiles == nil {
		a.ManagedFiles = defaultManagedFilesAdapter()
	}
	if a.Services == nil {
		a.Services = defaultServicesAdapter()
	}
	if a.ManagedFilesSharedLock == nil {
		a.ManagedFilesSharedLock = defaultManagedFilesSharedLock
	}
	if a.ManagedFilesExclusiveLock == nil {
		a.ManagedFilesExclusiveLock = defaultManagedFilesExclusiveLock
	}
	now := a.Now()
	hostIdentity := a.Host()
	if strings.HasPrefix(request.Command, "config.source.") {
		return a.runConfigSource(request, hostIdentity, now)
	}
	source, sourceStatus := a.resolveConfig(request.ConfigPath, hostIdentity.ID, now, requestConfigClass(request))
	envelope := contract.NewEnvelope(request.Command, now, hostIdentity, source.Identity)
	envelope.Warnings = append(envelope.Warnings, sourceStatus.Warnings...)
	switch request.Command {
	case "version":
		envelope.Result = versionResult()
		return envelope, contract.ExitOK
	case "help":
		return runHelp(request, envelope)
	case "explain":
		return runExplain(request, envelope)
	case "doctor":
		return a.runDoctor(request, envelope)
	case "install.check":
		return a.runInstallCheck(request, source, envelope)
	case "config.lint":
		return runConfigLint(request, envelope, now)
	case "schema":
		entries, err := schema.List()
		if err != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "schema_bundle_unavailable", "bundled schemas could not be read", map[string]any{"error": err.Error()})
		}
		envelope.Result = map[string]any{
			"schemas":                  entries,
			"accepted_schema_versions": map[string]any{"storage": config.AcceptedStorageSchemaVersions(), "secrets": []string{secretconfig.SchemaVersion}, "packages": []string{packageconfig.SchemaVersion}, "managed-files": []string{managedconfig.SchemaVersion}, "services": []string{serviceconfig.SchemaVersion}, "workspace": []string{"1.0"}, "host": []string{"1.0"}},
			"exit_codes":               exitTable(),
		}
		return envelope, contract.ExitOK
	case "context":
		executable, _ := os.Executable()
		envelope.Result = map[string]any{
			"config_pointer":      config.DefaultPointer,
			"prescriptions":       contextPrescriptions(configDirectory(request, source)),
			"config_source":       sourceStatus,
			"runtime_lock":        runtimeLockResult(executable),
			"host_summary":        map[string]any{"id": hostIdentity.ID, "basis": hostIdentity.Basis, "adapter_candidate": a.Storage.AdapterID()},
			"service_orientation": serviceOrientation(configDirectory(request, source), hostIdentity.ID),
			"human_gates": []any{
				a.storageHumanGate(),
				map[string]any{"id": "secret_set_attended", "status": "required", "reason": "secret writes default to an attended assertion; preauthorized absent-only creation may be unattended. The flag is not authenticated human approval; overwrite remains explicit", "evidence": "secrets-set-contract"},
			},
		}
		if source.Identity.State != "ready" {
			envelope.Warnings = append(envelope.Warnings, contract.ConfigWarning(source.Identity))
		}
		return envelope, contract.ExitOK
	case "capabilities.storage", "storage.status", "storage.inventory", "storage.doctor", "storage.plan", "storage.review":
		return a.runStorage(request, source, envelope)
	case "storage.census":
		return a.runStorageCensus(request, source, envelope)
	case "storage.activity":
		return a.runStorageActivity(request, source, envelope)
	case "storage.apply":
		return a.runStorageApply(request, source, envelope)
	case "storage.judge":
		return a.runStorageJudge(request, source, envelope)
	case "storage.publish-claims":
		return a.runStoragePublishClaims(request, source, envelope)
	case "storage.init":
		return a.runStorageInit(request, envelope, now)
	case "storage.preview":
		return a.runStoragePreview(request, source, envelope)
	case "storage.auto":
		return a.runStorageAuto(request, source, envelope)
	case "workspace.status", "workspace.acquire", "workspace.renew", "workspace.release":
		return a.runWorkspace(request, source, envelope)
	case "capabilities.supervisor":
		return a.runSupervisorCapabilities(request, source, envelope)
	case "capabilities.secrets":
		return a.runSecretsCapabilities(request, envelope)
	case "capabilities.packages":
		return a.runPackagesCapabilities(request, envelope)
	case "secrets.status", "secrets.inventory", "secrets.doctor", "secrets.set", "secrets.resolve":
		return a.runSecrets(request, source, envelope)
	case "packages.status", "packages.inventory", "packages.doctor":
		return a.runPackages(request, source, envelope)
	case "capabilities.managed-files":
		return a.runManagedFilesCapabilities(request, envelope)
	case "capabilities.services":
		return a.runServicesCapabilities(request, envelope)
	case "services.status", "services.inventory", "services.doctor":
		return a.runServices(request, source, envelope)
	case "managed-files.status", "managed-files.inventory", "managed-files.doctor":
		return a.runManagedFiles(request, source, envelope)
	case "managed-files.plan":
		return a.runManagedFilesPlan(request, source, envelope)
	case "managed-files.apply", "managed-files.reverse":
		return a.runManagedFilesMutation(request, source, envelope)
	case "supervisor.plan":
		return a.runSupervisorPlan(request, source, envelope)
	case "supervisor.apply":
		return a.runSupervisorApply(request, source, envelope)
	default:
		// Unreachable through Parse, which only ever produces commands declared in
		// command-contract.json; kept as the fail-closed answer for a programmatic
		// caller that builds a Request and calls Run directly.
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "command is not implemented", map[string]any{"command": request.Command})
	}
}

func defaultSupervisorPaths(source config.Source) (supervisor.Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return supervisor.Paths{}, err
	}
	binary, err := os.Executable()
	if err != nil {
		return supervisor.Paths{}, err
	}
	if source.Identity.Source == nil {
		return supervisor.Paths{}, errors.New("config source path unavailable")
	}
	paths := supervisor.HostPaths(home, binary, *source.Identity.Source)
	store, err := maintenance.DefaultStore()
	if err != nil {
		return supervisor.Paths{}, err
	}
	paths.ReceiptPath = store.Path
	return paths, nil
}

func requestConfigClass(request Request) string {
	// `doctor` fans out to per-class commands that each resolve their own class;
	// the top-level envelope reports the host-level source, not one class's.
	if request.Command == "context" || request.Command == "doctor" {
		return "host"
	}
	if request.Command == "install.check" {
		return "secrets"
	}
	for _, class := range []string{"secrets", "packages", "managed-files", "services", "workspace"} {
		if strings.HasPrefix(request.Command, class+".") {
			return class
		}
	}
	return "storage"
}

func (a *App) resolveConfig(explicit string, hostID *string, now time.Time, classes ...string) (config.Source, configsource.Status) {
	class := "storage"
	if len(classes) > 0 {
		class = classes[0]
	}
	if a.SourcePaths == nil {
		return config.ResolveClass(explicit, hostID, now, class), configsource.Status{State: "absent", RemoteFreshness: "unknown", CheckoutRefRelation: "unknown", Diagnostics: []string{}}
	}
	paths, err := a.SourcePaths()
	if err != nil {
		status := configsource.Status{State: "unavailable", RemoteFreshness: "unknown", CheckoutRefRelation: "unknown", Diagnostics: []string{err.Error()}}
		if explicit != "" {
			return config.ResolveClass(explicit, hostID, now, class), status
		}
		return config.Source{Identity: contract.Config{State: "unavailable", RemoteFreshness: "unknown", Diagnostics: []contract.ConfigDiagnostic{{Code: "config_source_paths_unavailable", Message: "managed config source paths could not be resolved", Path: "/source"}}}}, status
	}
	return config.ResolveWithManagedClass(explicit, hostID, now, paths, class)
}

func (a *App) runConfigSource(request Request, hostIdentity contract.Host, now time.Time) (contract.Envelope, int) {
	paths, err := a.SourcePaths()
	absent := contract.Config{State: "absent", RemoteFreshness: "unknown", Diagnostics: []contract.ConfigDiagnostic{}}
	envelope := contract.NewEnvelope(request.Command, now, hostIdentity, absent)
	// The side-effect class is declared by the command shape, not by whether a
	// write happened before a refusal (SPEC §8).
	if request.Command == "config.source.schedule.apply" || (!request.Plan && (request.Command == "config.source.init" || request.Command == "config.source.update")) {
		envelope.SideEffectClass = "local_operational_write"
	}
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "config_source_paths_unavailable", "config source paths could not be resolved", map[string]any{"error": err.Error()})
	}
	if strings.HasPrefix(request.Command, "config.source.schedule.") {
		return a.runConfigSourceSchedule(request, envelope, paths)
	}
	switch request.Command {
	case "config.source.status":
		status := configsource.Inspect(paths, hostIdentity.ID)
		envelope.Result = status
		envelope.Warnings = append(envelope.Warnings, status.Warnings...)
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
		envelope.Warnings = append(envelope.Warnings, status.Warnings...)
		return envelope, contract.ExitOK
	case "config.source.update":
		state, stateErr := configsource.ReadState(paths)
		if stateErr != nil {
			nextConfigSourceInit(&envelope)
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
		envelope.Warnings = append(envelope.Warnings, status.Warnings...)
		return envelope, contract.ExitOK
	default:
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "config source command is not implemented", nil)
	}
}

// runtimeLockResult reports the shared M0 lock plus the pre-provisioned
// exclusive-lock inode for the storage class. It only ever stats the inode; a
// read-only command never creates it (SPEC §6). provisioned false is the
// installation state `context` is required to surface — apply will refuse
// until the installer has provisioned the inode.
func runtimeLockResult(executable string) map[string]any {
	exclusive := map[string]any{"class": "storage", "path": nil, "provisioned": false}
	if path, err := lock.LockPath("storage"); err == nil {
		exclusive["path"] = path
		if info, statErr := os.Lstat(path); statErr == nil && info.Mode().IsRegular() {
			exclusive["provisioned"] = true
		}
	}
	secretsExclusive := map[string]any{"class": "secrets", "path": nil, "provisioned": false}
	if path, err := lock.LockPath("secrets"); err == nil {
		secretsExclusive["path"] = path
		if info, statErr := os.Lstat(path); statErr == nil && info.Mode().IsRegular() {
			secretsExclusive["provisioned"] = true
		}
	}
	managedFilesExclusive := map[string]any{"class": "managed-files", "path": nil, "provisioned": false}
	if path, err := lock.LockPath("managed-files"); err == nil {
		managedFilesExclusive["path"] = path
		if info, statErr := os.Lstat(path); statErr == nil && info.Mode().IsRegular() {
			managedFilesExclusive["provisioned"] = true
		}
	}
	return map[string]any{"mode": "shared_executable_inode", "path": nullableString(executable), "artifact_created": false, "exclusive": exclusive, "secrets_exclusive": secretsExclusive, "managed_files_exclusive": managedFilesExclusive}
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
	if (request.Command == "storage.doctor" || request.Command == "storage.plan" || request.Command == "storage.review") && source.Identity.State != "ready" {
		notReadyNextActions(&envelope, request, source, true)
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "prescription agreement requires a ready config source", contract.ConfigStateDetails(source.Identity))
	}
	if request.Command == "storage.inventory" && request.MatchedSet && source.Identity.State != "ready" {
		notReadyNextActions(&envelope, request, source, true)
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "matched-set inventory requires a ready config source", contract.ConfigStateDetails(source.Identity))
	}
	storage := source.Storage
	if (request.Command == "storage.doctor" || request.Command == "storage.plan" || request.Command == "storage.review" || (request.Command == "storage.inventory" && request.MatchedSet)) && request.Class != "" {
		scoped, err := scopedStorage(source.Storage, request.Class)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitConfig, "storage_class_unknown", err.Error(), map[string]any{"class": request.Class})
		}
		storage = scoped
	}
	if source.Identity.State != "ready" {
		envelope.Warnings = append(envelope.Warnings, contract.ConfigWarning(source.Identity))
		notReadyNextActions(&envelope, request, source, false)
	}
	shared, err := lock.AcquireShared()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "shared_lock_unavailable", "M0 shared advisory lock could not be acquired", map[string]any{"error": err.Error()})
	}
	defer shared.Close()
	// Once the installer has provisioned the class inode, consistency-sensitive
	// readers coordinate with the mutator. storage apply is the exception on both
	// branches: mutation takes its exclusive descriptor after validation, while
	// the byte-stable dry run observes and reports the inode without acquiring it.
	if request.Command != "storage.apply" {
		classShared, classLockErr := lock.AcquireSharedClass("storage")
		if classLockErr == nil {
			defer classShared.Close()
		} else if !errors.Is(classLockErr, lock.ErrLockInodeAbsent) {
			return envelope, envelope.Fail(contract.ExitRefusal, "shared_lock_unavailable", "storage class advisory lock could not be acquired", map[string]any{"error": classLockErr.Error()})
		}
	}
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
		if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the host was probed"); changed {
			return envelope, exit
		}
		envelope.Result = map[string]any{"class": "storage", "adapter": a.Storage.AdapterID(), "capabilities": set, "requirements": results}
		if !matched {
			envelope.OK = false
			nextCapabilitiesStorage(&envelope)
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "capability_requirement_unsatisfied", Message: "one or more capability requirements were not satisfied", Details: map[string]any{"requirements": results}})
			return envelope, contract.ExitRefusal
		}
		return envelope, contract.ExitOK
	}
	if probeErr != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "storage_probe_failed", "storage capacity facts could not be verified", map[string]any{"adapter": a.Storage.AdapterID(), "error": probeErr.Error()})
	}
	if request.Command == "storage.review" {
		return a.runStorageReview(request, source, envelope, storage)
	}
	var acknowledgements map[string]review.Document
	if len(request.Acknowledgements) > 0 {
		loaded, ackErr := loadAcknowledgements(request.Acknowledgements)
		if ackErr != nil {
			return envelope, acknowledgementRefusal(&envelope, ackErr)
		}
		acknowledgements = loaded
	}
	var planning storagePlanningProjection
	if request.Command == "storage.plan" || request.Command == "storage.doctor" {
		capabilities := a.Storage.Capabilities(&first, nil, a.Now())
		if validationErr := contract.ValidateCapabilities(capabilities, contract.StorageBaselines, a.Now()); validationErr != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "capability_schema_invalid", "adapter capability projection violated its assurance schema", map[string]any{"error": validationErr.Error()})
		}
		pressure := storageeval.SelectPressure(first, storage)
		planning = projectStoragePlan(storageplan.BuildInput{MeasureDirectory: a.PlanMeasure, HostID: pointerValue(envelope.Host.ID), AdapterID: first.AdapterID, AdapterVersion: first.AdapterVersion, HostctlVersion: Version, Now: a.Now(), Source: source.Identity, Storage: storage, Capabilities: capabilities, Pressure: &pressure}, acknowledgements, a.Storage)
		envelope.Warnings = append(envelope.Warnings, planning.RecoveryWarnings...)
		if planning.AckErr != nil {
			return envelope, acknowledgementRefusal(&envelope, planning.AckErr)
		}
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
		if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the plan was frozen"); changed {
			return envelope, exit
		}
		envelope.Result = planning.Artifact
		warnRejectedAcknowledgements(&envelope, planning.Rejections)
		if vanished := vanishedCount(planning.Artifact); vanished > 0 {
			envelope.Warnings = append(envelope.Warnings, contract.Message{Code: "storage_plan_vanished_candidates", Message: "one or more candidates disappeared while the plan was frozen", Details: map[string]any{"vanished_candidates": vanished}})
		}
		if planning.Artifact.Limits.Truncated {
			reason := strings.Join(planning.Artifact.Limits.Reasons, ",")
			envelope.Limits = contract.Limits{Limited: true, Reason: &reason}
			for _, class := range truncatedClasses(planning.Artifact) {
				nextStoragePlanClass(&envelope, class)
			}
		} else {
			nextStorageApplyDryRun(&envelope)
		}
		for _, class := range classesAwaitingReview(planning.Reports, acknowledgements) {
			nextStorageReview(&envelope, class)
		}
		return envelope, contract.ExitOK
	}
	if request.Command == "storage.inventory" {
		if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the host was probed"); changed {
			return envelope, exit
		}
		result := inventoryResult(first)
		if request.MatchedSet {
			result["matched_set"] = matchedSetResult(evaluateClassesContext(context.Background(), storage, a.Now(), nil, a.Storage))
		}
		envelope.Result = result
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
		if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the host was probed"); changed {
			return envelope, exit
		}
		prescription := source.Storage
		if source.Identity.State != "ready" {
			prescription = nil
		}
		result := statusResult(second, growth, prescription)
		history, findings := growthHistoryResult(second, a.Now(), prescription)
		result["growth_history"] = history
		for _, item := range findings {
			envelope.Warnings = append(envelope.Warnings, contract.Warn(item.Code, item.Message, item.Evidence))
		}
		envelope.Result = result
		return envelope, contract.ExitOK
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the host was probed"); changed {
		return envelope, exit
	}
	var planLimits *storageplan.Limits
	if planning.Available {
		planLimits = &planning.Artifact.Limits
		if planning.Artifact.Limits.Truncated {
			reason := strings.Join(planning.Artifact.Limits.Reasons, ",")
			envelope.Limits = contract.Limits{Limited: true, Reason: &reason}
			for _, class := range truncatedClasses(planning.Artifact) {
				nextStoragePlanClass(&envelope, class)
			}
		}
	}
	result, _ := doctorResult(second, growth, source.Storage, planning.Reports, planLimits)
	history, growthFindings := growthHistoryResult(second, a.Now(), source.Storage)
	result["observation"].(map[string]any)["growth_history"] = history
	result["findings"] = append(result["findings"].([]finding), growthFindings...)
	a.addJudgmentHealth(result, source, planning.Reports, &envelope)
	a.addClaimsPublisherHealth(result, source, &envelope)
	addMaintenanceHealth(result, a.Now(), source.Storage.Supervisor != nil, maintenanceFreshness(source.Storage.Supervisor))
	if source.Storage.Supervisor != nil {
		state, observeErr := a.observeSupervisor(source)
		if observeErr != nil {
			result["supervisor"] = map[string]any{"available": false, "evidence": observeErr.Error()}
			fs := result["findings"].([]finding)
			result["findings"] = append(fs, finding{"supervisor_unavailable", "information", "the prescribed user supervisor could not be observed", map[string]any{"error": observeErr.Error()}})
		} else {
			result["supervisor"] = state
			if len(state.Drift) > 0 {
				fs := result["findings"].([]finding)
				result["findings"] = append(fs, finding{"supervisor_unit_drift", "critical", "derived supervisor artifacts differ from the installed artifacts", map[string]any{"drift": state.Drift}})
			}
		}
	}
	// The verdict is derived once, from the complete finding list, after every
	// contributor has appended. Deriving it here rather than threading a bool
	// through each contributor is what keeps result.healthy, envelope.ok and the
	// exit code from disagreeing when a new finding is added later.
	criticalFinding, warned := doctorVerdict(result["findings"].([]finding))
	result["healthy"] = !criticalFinding
	for _, item := range warned {
		envelope.Warnings = append(envelope.Warnings, contract.Warn(item.Code, item.Message, item.Evidence))
	}
	envelope.Result = result
	// `hostctl storage plan` is the obvious next command on both sides of the
	// branch: codes.json already prescribes it as the remediation for the
	// headroom and growth findings, and it is what a caller acting on a
	// refusal needs to run. Emitting it only on the OK path left every doctor
	// refusal with an empty next_actions array — a refusal that names no way
	// forward.
	nextStoragePlan(&envelope)
	if criticalFinding {
		envelope.OK = false
		// The findings that failed the verdict belong in the error itself: a
		// caller acting on exit 2 should not have to diff result.findings
		// against the severity rules to learn which facts drifted. Only
		// critical findings are listed, because only they failed it.
		unhealthy := []map[string]any{}
		for _, f := range result["findings"].([]finding) {
			if f.Severity != "critical" {
				continue
			}
			unhealthy = append(unhealthy, map[string]any{"code": f.Code, "severity": f.Severity})
		}
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "storage_prescription_drift", Message: "host facts do not satisfy the storage prescription", Details: map[string]any{"findings": unhealthy}})
		return envelope, contract.ExitRefusal
	}
	return envelope, contract.ExitOK
}

type storagePlanningProjection struct {
	Artifact  storageplan.Artifact
	Reports   map[string]storageeval.Report
	Err       error
	Available bool
	// AckErr is the presented acknowledgement's own refusal, kept apart from
	// Err because a bad sheet is the operator's paperwork, not a projection
	// failure, and carries its own code and details.
	AckErr *review.Error
	// Rejections are approved candidates this run declined to plan, per class.
	Rejections map[string][]review.Rejection
	// RecoveryWarnings report retained recoveries that could not be planned.
	RecoveryWarnings []contract.Message
}

// projectStoragePlan is the sole answer to "what action set would be produced" for both
// storage plan and storage doctor. It evaluates the selected classes once, applies each
// class's own plan budget, then projects the artifact's candidate-root and
// literal-action plan counts back into the doctor reports.
func projectStoragePlan(input storageplan.BuildInput, acknowledgements map[string]review.Document, adapters ...StorageAdapter) storagePlanningProjection {
	reports := input.Reports
	if reports == nil {
		reports = evaluateClassesContext(context.Background(), input.Storage, input.Now, input.Pressure, adapters...)
	} else {
		// Auto already completed class evaluation under its storage lock.
		// Freeze that observation rather than traversing the forest twice.
		// Apply still rechecks each exact candidate immediately before acting.
		supplied := reports
		reports = make(map[string]storageeval.Report, len(input.Storage.Classes))
		for name := range input.Storage.Classes {
			report, found := supplied[name]
			if !found || report.Name != name {
				return storagePlanningProjection{Err: fmt.Errorf("completed evaluation missing or mismatched for class %q", name)}
			}
			reports[name] = report
		}
	}
	projection := storagePlanningProjection{Reports: reports}
	for _, report := range reports {
		if report.State != "healthy" {
			return projection
		}
	}
	if len(acknowledgements) > 0 {
		bindings, rejections, ackErr := bindAcknowledgements(acknowledgements, reports, input.Storage, input.HostID, pointerValue(input.Source.Digest), input.Now)
		if ackErr != nil {
			projection.AckErr = ackErr
			return projection
		}
		input.Acknowledgements, projection.Rejections = bindings, rejections
	}
	input.Reports = reports
	if input.Recoveries == nil {
		input.Recoveries, projection.RecoveryWarnings = recoveryTargets(input.Storage, input.Now)
	}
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

// confirmConfigUnchanged re-resolves the prescription source after the host has
// been probed and refuses if it moved underneath the run. Every probe-then-report
// path funnels through this one helper so the re-verification cannot drift
// between commands or be forgotten by a new one.
func (a *App) confirmConfigUnchanged(envelope *contract.Envelope, request Request, source config.Source, during string) (int, bool) {
	after, _ := a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now(), requestConfigClass(request))
	if !configChanged(source, after) {
		return contract.ExitOK, false
	}
	return envelope.Fail(contract.ExitConfig, "config_changed_during_probe", "config source changed while "+during, nil), true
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

func matchedSetResult(reports map[string]storageeval.Report) map[string]any {
	names := make([]string, 0, len(reports))
	for name := range reports {
		names = append(names, name)
	}
	sort.Strings(names)
	classes := make([]map[string]any, 0, len(names))
	for _, name := range names {
		report := reports[name]
		matchedPaths := append([]string{}, report.MatchedPaths...)
		sort.Strings(matchedPaths)
		eligiblePaths := make([]string, 0, len(report.Candidates))
		for _, candidate := range report.Candidates {
			eligiblePaths = append(eligiblePaths, candidate.Path)
		}
		sort.Strings(eligiblePaths)
		// The retained set with its reasons is the half of the matched set an
		// operator tuning a prescription actually reads: "matched 33, eligible
		// 0" is a riddle until each retention names its gate. Doctor's
		// evidence sample is capped and shared with every other finding, so
		// this is the one surface that answers it completely — which means
		// reading the withheld set, not the planning one. Dogfooded on m4-air:
		// a class reporting 29 matched and 12 eligible listed 4 retentions,
		// because the other 13 were gate refusals plan has no use for and
		// therefore never recorded as retained.
		retained := make([]map[string]any, 0, len(report.Withheld))
		for _, candidate := range report.Withheld {
			retained = append(retained, map[string]any{"path": candidate.Path, "reason": candidate.Reason})
		}
		sort.Slice(retained, func(i, j int) bool { return retained[i]["path"].(string) < retained[j]["path"].(string) })
		entry := map[string]any{
			"name":                name,
			"matched_candidates":  report.MatchedCandidates,
			"eligible_candidates": report.EligibleCandidates,
			"matched_paths":       matchedPaths,
			"eligible_paths":      eligiblePaths,
			// paths is the storage-inventory/1.0 compatibility alias. New
			// consumers use the explicitly named populations above.
			"paths":    append([]string{}, matchedPaths...),
			"retained": retained,
		}
		// A class gated on liveness cannot be tuned without seeing what the
		// authority said, and "retained: active_claim:indeterminate" repeated
		// N times does not say whether the authority is absent, stale, or
		// simply silent about these paths.
		// Match omitempty on the doctor/receipt projections: nil and empty
		// counts carry no additional admission evidence.
		if len(report.AdmissionRejections) != 0 {
			entry["admission_rejections"] = report.AdmissionRejections
		}
		if report.ActiveClaim != nil {
			entry["active_claim"] = report.ActiveClaim
		}
		classes = append(classes, entry)
	}
	return map[string]any{"classes": classes}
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

// overlapPathSampleLimit caps the paths named in one cross-class overlap
// finding. The shared-path count is always reported in full; only the sample
// is bounded, and a truncated sample says so.
const overlapPathSampleLimit = 8

// doctorVerdict is the single rule that turns doctor findings into a verdict,
// and it is mechanical on severity so no finding added later can invent its own
// answer (SPEC §7):
//
//	critical    the host does not satisfy its prescription. doctor refuses:
//	            ok:false, exit 2.
//	warning     a threshold the prescription itself declares as advisory was
//	            crossed. doctor succeeds — ok:true, exit 0 — and the finding is
//	            echoed in envelope.warnings so a consumer keying on codes still
//	            sees it.
//	information an input that could not be judged. No effect on the verdict.
//
// Before this rule, "warning" and "critical" were verdict-identical, so the
// severity label was documentary and a host sitting between its warn and
// critical free-space floors — precisely the state the warn floor exists to
// name — exited 2 with every class healthy. A refusal that a caller must learn
// to ignore is worse than no refusal: it trains the caller to ignore the real
// one.
func doctorVerdict(findings []finding) (critical bool, warnings []finding) {
	warnings = []finding{}
	for _, item := range findings {
		switch item.Severity {
		case "critical":
			critical = true
		case "warning":
			warnings = append(warnings, item)
		}
	}
	return critical, warnings
}

// doctorResult returns the doctor result object and whether the verdict passed.
// The bool is exactly "no critical finding": warnings are reported, not refused.
func doctorResult(o model.Observation, growth model.Growth, storage *config.Storage, classes map[string]storageeval.Report, planLimits *storageplan.Limits) (map[string]any, bool) {
	findings := []finding{}
	critical := gibBytes(storage.Headroom.CriticalFreeGiB)
	warn := gibBytes(storage.Headroom.WarnFreeGiB)
	if o.FreeBytes <= critical {
		findings = append(findings, finding{"storage_critical_free_space", "critical", "measured capacity free space is at or below the critical threshold", map[string]any{"free_bytes": o.FreeBytes, "threshold_bytes": critical, "capacity_kind": o.CapacityKind}})
	} else if o.FreeBytes <= warn {
		// Warning, not critical, and therefore not a refusal: the prescription
		// declares a separate critical floor for the state that is a refusal.
		findings = append(findings, finding{"storage_warn_free_space", "warning", "measured capacity free space is at or below the warning threshold", map[string]any{"free_bytes": o.FreeBytes, "threshold_bytes": warn, "capacity_kind": o.CapacityKind}})
	}
	// A headroom verdict is about the capacity that was measured. Where an
	// adapter reports a distinct pool behind that capacity and could not measure
	// its free space, the verdict covers less than the caller is likely to read
	// into it: on a thin-provisioned volume the pool, not the filesystem, is what
	// gates a write, so "free space is fine" can be true of the filesystem and
	// irrelevant to whether the next write succeeds. SPEC section 12 requires
	// that constraint to be reported rather than assumed, so an unmeasured pool
	// is stated here instead of being left to whoever reads free_bytes. It is
	// information, not a health failure, for the same reason a short growth
	// window is: an input that could not be judged is not a finding that the host
	// is unhealthy.
	if o.BackingPool != nil && o.BackingPool.FreeBytes == nil && o.BackingPool.Reference != o.CapacityReference {
		findings = append(findings, finding{"storage_backing_pool_unmeasured", "information", "a pool behind the measured capacity reported no free space, so the headroom verdict covers the measured capacity only", map[string]any{"pool_kind": o.BackingPool.Kind, "pool_reference": o.BackingPool.Reference, "capacity_kind": o.CapacityKind, "capacity_reference": o.CapacityReference, "free_bytes": o.FreeBytes}})
	}
	growthWarn := float64(1<<30) * storage.Headroom.GrowthWarnGiBHour
	if growth.Quality == "short_noisy" {
		code := "storage_growth_short_window"
		message := "growth window was too short and noise-sensitive to evaluate the warning threshold"
		if growth.BytesPerHour >= growthWarn {
			// The two codes mean different things, so they must not carry the same
			// sentence: this one reports that the unusable window nonetheless read
			// high, which is a reason to re-measure rather than a verdict.
			code = "storage_growth_rate_noisy_high"
			message = "growth window was too short and noise-sensitive to evaluate the warning threshold, and the rate it did read is at or above that threshold"
		}
		findings = append(findings, finding{code, "information", message, map[string]any{"bytes_per_hour": growth.BytesPerHour, "threshold_bytes_per_hour": growthWarn, "window_seconds": growth.WindowSeconds, "quality": growth.Quality}})
	} else if growth.BytesPerHour >= growthWarn {
		// The prescription names one growth threshold and names it a warning
		// (`growth_warn_gib_per_hour`); there is no critical growth tier. A rate
		// above it is a fact worth reporting on a successful run, not a refusal
		// to answer.
		findings = append(findings, finding{"storage_growth_rate_high", "warning", "measured storage growth is at or above the warning threshold", map[string]any{"bytes_per_hour": growth.BytesPerHour, "threshold_bytes_per_hour": growthWarn, "window_seconds": growth.WindowSeconds}})
	}
	for name, report := range classes {
		if report.State != "healthy" {
			code := "storage_class_coverage_drift"
			if report.State == "indeterminate" {
				code = "storage_class_indeterminate"
			}
			findings = append(findings, finding{code, "critical", "storage class evaluation did not prove prescription coverage", map[string]any{"class": name, "state": report.State}})
		}
	}
	classList := make([]storageeval.Report, 0, len(classes))
	for _, report := range classes {
		classList = append(classList, report.WithEvaluationMetrics())
	}
	sort.Slice(classList, func(i, j int) bool { return classList[i].Name < classList[j].Name })
	if claimFindings := activeClaimFindings(classList); len(claimFindings) > 0 {
		findings = append(findings, claimFindings...)
	}
	// Two classes matching the same concrete path is a prescription defect, not
	// a host-health measurement. Validation already rejects overlap the declared
	// roots prove; this reports the remainder, which only exists once globs or
	// markers have been observed on disk. Critical, and therefore a refusal:
	// SPEC §6 calls the overlap a prescription defect that validation MUST
	// reject where it can state it, and two independent classes that both claim
	// a path will contend on apply. Reporting the observed remainder more
	// quietly than validation rejects the stated form would be the wrong
	// direction. Information stays reserved for inputs that could not be judged
	// (short growth window, unmeasured pool).
	if overlap := crossClassPathOverlapFindings(classList); len(overlap) > 0 {
		findings = append(findings, overlap...)
	}
	criticalFinding, _ := doctorVerdict(findings)
	healthy := !criticalFinding
	result := map[string]any{
		"direction": "both", "prescription_checked": true, "healthy": healthy, "findings": findings, "classes": classList,
		"doctor_state": map[string]any{"ineffective_reclaim_streak": map[string]any{"status": "unavailable", "consecutive": nil, "reason": "cross-run ineffective-reclaim streak persistence is not implemented"}},
		"observation":  statusResult(o, growth, storage),
	}
	if planLimits != nil {
		result["plan_limits"] = *planLimits
	}
	return result, healthy
}

// activeClaimFindings makes an unanswerable liveness gate loud.
//
// A class whose claims authority is missing, broken, or stale retains every
// candidate, satisfies every floor it has, and exits green. That shape — the
// class does nothing, forever, and nobody is told — is the motivating incident
// wearing this gate's clothes, and it is exactly the shape a reclaim tool must
// never be allowed to have. Two findings cover it: the authority did not
// answer at all, and the authority answered but nothing it said was definite.
func activeClaimFindings(reports []storageeval.Report) []finding {
	out := []finding{}
	for _, report := range reports {
		probe := report.ActiveClaim
		if probe == nil {
			continue
		}
		if !probe.Answering {
			evidence := map[string]any{"class": report.Name, "gate": "active_claim_absent", "matched_candidates": report.MatchedCandidates, "candidates_asked": probe.Outcomes["indeterminate"]}
			for key, value := range probe.Details {
				evidence[key] = value
			}
			out = append(out, finding{probe.Code, "critical", probe.Reason, evidence})
			continue
		}
		if probe.Saturated() {
			out = append(out, finding{"gate_indeterminate_saturation", "critical",
				"every candidate that reached the active-claim gate was retained on an indeterminate answer, so the class cannot reclaim anything while this remains true",
				map[string]any{
					"class": report.Name, "gate": "active_claim_absent",
					"authority_id": probe.AuthorityID, "document": probe.Document,
					"coverage_roots": probe.CoverageRoots, "outcomes": probe.Outcomes,
					"matched_candidates": report.MatchedCandidates,
				}})
		}
	}
	return out
}

func crossClassPathOverlapFindings(reports []storageeval.Report) []finding {
	out := []finding{}
	for i := 0; i < len(reports); i++ {
		left := sortedCopy(reports[i].MatchedPaths)
		for j := i + 1; j < len(reports); j++ {
			shared := intersectSortedStrings(left, sortedCopy(reports[j].MatchedPaths))
			if len(shared) == 0 {
				continue
			}
			out = append(out, crossClassPathOverlapFinding(reports[i].Name, reports[j].Name, shared))
		}
	}
	return out
}

func crossClassPathOverlapFinding(left, right string, shared []string) finding {
	truncated := len(shared) > overlapPathSampleLimit
	limit := len(shared)
	if truncated {
		limit = overlapPathSampleLimit
	}
	sample := append([]string{}, shared[:limit]...)
	message := fmt.Sprintf("classes %q and %q both matched %d candidate paths", left, right, len(shared))
	if len(shared) == 1 {
		message = fmt.Sprintf("classes %q and %q both matched candidate path %q", left, right, shared[0])
	}
	if truncated {
		message += fmt.Sprintf("; sample truncated after %d", overlapPathSampleLimit)
	}
	return finding{"storage_cross_class_path_overlap", "critical", message, map[string]any{
		"classes":          []string{left, right},
		"path_count":       len(shared),
		"sample_paths":     sample,
		"sample_truncated": truncated,
		"sample_limit":     overlapPathSampleLimit,
	}}
}

func sortedCopy(values []string) []string {
	out := append([]string{}, values...)
	sort.Strings(out)
	return out
}

func intersectSortedStrings(left, right []string) []string {
	i, j := 0, 0
	shared := []string{}
	for i < len(left) && j < len(right) {
		switch {
		case left[i] < right[j]:
			i++
		case left[i] > right[j]:
			j++
		default:
			shared = append(shared, left[i])
			i++
			j++
		}
	}
	return shared
}

// automaticClassEvaluationTimeout is the default unattended parent deadline
// shared by the class pool; automatic.evaluation_timeout_seconds overrides it.
// It is independent of automatic.planning_timeout_seconds, which still bounds
// plan projection only (SPEC default 120s). Doctor, plan, and inventory do not
// inherit this parent: each class keeps its own evaluation timeout. Exhaustion
// is reported as an incomplete evaluation, never as a partial plan.
const automaticClassEvaluationTimeout = 15 * time.Minute

// defaultClassEvaluationWorkers sizes the read-only class pool unless
// automatic.evaluation_workers says otherwise.
const defaultClassEvaluationWorkers = 2

func automaticEvaluationTimeout(storage *config.Storage) time.Duration {
	if storage != nil && storage.Automatic.EvaluationTimeoutSeconds != nil {
		return time.Duration(*storage.Automatic.EvaluationTimeoutSeconds) * time.Second
	}
	return automaticClassEvaluationTimeout
}

func classEvaluationWorkers(storage *config.Storage) int {
	if storage != nil && storage.Automatic.EvaluationWorkers != nil {
		return *storage.Automatic.EvaluationWorkers
	}
	return defaultClassEvaluationWorkers
}

func evaluateClasses(storage *config.Storage, now time.Time) map[string]storageeval.Report {
	return evaluateClassesWithPressure(storage, now, nil)
}

func evaluateClassesWithPressure(storage *config.Storage, now time.Time, pressure *storageeval.PressureEvidence) map[string]storageeval.Report {
	return evaluateClassesContext(context.Background(), storage, now, pressure)
}

func evaluateClassesContext(parent context.Context, storage *config.Storage, now time.Time, pressure *storageeval.PressureEvidence, adapters ...StorageAdapter) map[string]storageeval.Report {
	if storage == nil {
		return map[string]storageeval.Report{}
	}
	if parent == nil {
		parent = context.Background()
	}
	started := time.Now()
	clockContext := parent
	parent = storageeval.WithObservationClock(parent, func() time.Time {
		return storageeval.ObservationTime(clockContext, now.Add(time.Since(started)))
	})
	// A class deadline is not a whole-run deadline. Automatic supplies a parent
	// so eight classes at their permitted 10-minute evaluations cannot hold the
	// storage lock for more than an hour. Read commands pass Background.
	// Results are merged in sorted name order below, keeping evidence and plan
	// ordering deterministic while allowing independent read-only class walks
	// to overlap.
	names := storageeval.ScheduledClasses(parent, sortedNames(storage.Classes))
	reports := make(map[string]storageeval.Report, len(names))
	if len(names) == 0 {
		return reports
	}
	workers := classEvaluationWorkers(storage)
	if len(names) < workers {
		workers = len(names)
	}
	var fixtureGate storageeval.GeneratedFixtureGate
	var ignoredGate storageeval.WorktreeIgnoredContentGate
	var activityGate storageeval.WorktreeActivityGate
	if len(adapters) != 0 {
		activityGate = func(ctx context.Context, path string) (bool, string) {
			verdict := ephemeralWorktreeActivity(ctx, adapters[0], path, "")
			return verdict.safe, verdict.reason
		}
		if prober, supported := adapters[0].(StorageGeneratedFixtureProber); supported {
			fixtureGate = func(ctx context.Context, path string, proofs []config.GeneratedFixtureProof) (bool, string) {
				verdict := prober.ProbeGeneratedFixtureCredentials(ctx, path, proofs)
				return verdict.Safe, verdict.Code + ": " + verdict.Detail
			}
		}
		if prober, supported := adapters[0].(StorageWorktreeIgnoredContentProber); supported {
			ignoredGate = func(ctx context.Context, path string, ignoredCopies bool) (bool, string) {
				verdict := prober.ProbeWorktreeIgnoredContent(ctx, path, ignoredCopies)
				reason := verdict.Code + ": " + verdict.Detail
				if !verdict.Safe && (ctx.Err() != nil || strings.Contains(verdict.Code, "failed") || strings.Contains(verdict.Code, "timeout") || strings.Contains(verdict.Code, "indeterminate") || strings.Contains(verdict.Code, "unavailable") || strings.Contains(verdict.Code, "ambiguous") || strings.Contains(verdict.Code, "partial") || strings.Contains(verdict.Code, "missing") || strings.Contains(verdict.Code, "permission_denied") || strings.Contains(verdict.Code, "not_repository")) {
					reason = "indeterminate:" + reason
				}
				return verdict.Safe, reason
			}
		}
	}
	trackedCache := storageeval.NewTrackedStateCache()
	type result struct {
		name   string
		report storageeval.Report
	}
	results := make(chan result, len(names))
	storageeval.RunScheduledClasses(parent, storage.Classes, names, workers, storage.SharedDiscoveryReaders(), func(name string) {
		storageeval.BeginScheduledClass(parent, name)
		class := storage.Classes[name]
		report := storageeval.EvaluateContextWithAdmissionGates(parent, name, class, now, pressure, trackedCache, fixtureGate, ignoredGate, activityGate)
		results <- result{name: name, report: report}
	})
	close(results)
	ordered := make([]result, 0, len(names))
	for item := range results {
		ordered = append(ordered, item)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].name < ordered[j].name })
	for _, item := range ordered {
		reports[item.name] = item.report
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
	return map[string]any{"provenance": provenance(), "version": Version, "schema_version": contract.SchemaVersion, "go_version": runtime.Version(), "native_keychain": darwinkeychain.NativeAvailable, "target": runtime.GOOS + "/" + runtime.GOARCH, "exit_codes": exitTable()}
}

// ----------------------------------------------------------- self-description
//
// help and explain render the two normative documents the binary already
// embeds -- the command table and the code registry. They hold no second copy of
// that data as prose, so the caller-facing surface cannot drift from the
// artifacts the conformance suite enforces.

type contractTable struct {
	SchemaVersion    string                  `json:"schema_version"`
	OutputText       string                  `json:"output_text"`
	ArgvParseFailure map[string]any          `json:"argv_parse_failure"`
	GlobalFlags      []string                `json:"global_flags"`
	FlagArity        map[string]string       `json:"flag_arity"`
	Commands         map[string]tableCommand `json:"commands"`
}

type helpAlias struct {
	Argv  []string `json:"argv"`
	Topic string   `json:"topic"`
}

type tableCommand struct {
	Aliases []helpAlias `json:"aliases,omitempty"`
	Argv    []string    `json:"argv"`
	Flags   []string    `json:"flags"`
	// FlagArity is set only for a command that lists a flag the table marks
	// per_command, and states that flag's arity for this command.
	FlagArity           map[string]string `json:"flag_arity,omitempty"`
	RequiredFlags       []string          `json:"required_flags"`
	SideEffectClass     string            `json:"side_effect_class"`
	PlanSideEffectClass *string           `json:"plan_flag_side_effect_class"`
	// DryRunSideEffectClass and DryRunResultSchema are the `--dry-run` variant of
	// the same declaration: `storage apply` is a local operational write, and its
	// dry run is read-only and has its own result schema.
	DryRunSideEffectClass *string `json:"dry_run_flag_side_effect_class"`
	RequiresReadyConfig   bool    `json:"requires_ready_config"`
	AllowedExits          []int   `json:"allowed_exits"`
	ResultSchema          *string `json:"result_schema"`
	PlanResultSchema      *string `json:"plan_flag_result_schema"`
	DryRunResultSchema    *string `json:"dry_run_flag_result_schema"`
}

type helpCommand struct {
	Name string `json:"name"`
	tableCommand
}

func loadContractTable() (contractTable, error) {
	var table contractTable
	data, err := schema.Read("command-contract.json")
	if err != nil {
		return table, err
	}
	if err := json.Unmarshal(data, &table); err != nil {
		return table, err
	}
	if len(table.Commands) == 0 {
		return table, fmt.Errorf("bundled command contract declares no commands")
	}
	return table, nil
}

func runHelp(request Request, envelope contract.Envelope) (contract.Envelope, int) {
	table, err := loadContractTable()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "schema_bundle_unavailable", "the bundled command contract could not be read", map[string]any{"error": err.Error()})
	}
	names := sortedNames(table.Commands)
	if request.Topic != "" {
		selected := []string{}
		for _, name := range names {
			if name == request.Topic || strings.HasPrefix(name, request.Topic+".") {
				selected = append(selected, name)
			}
		}
		if len(selected) == 0 {
			return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "unknown help topic", map[string]any{"topic": request.Topic, "known_topics": names})
		}
		names = selected
	}

	commands := make([]helpCommand, 0, len(names))
	for _, name := range names {
		entry := table.Commands[name]
		entry.Argv = nonNilStrings(entry.Argv)
		entry.Flags = nonNilStrings(entry.Flags)
		entry.RequiredFlags = nonNilStrings(entry.RequiredFlags)
		commands = append(commands, helpCommand{Name: name, tableCommand: entry})
	}
	envelope.Result = map[string]any{
		"contract_schema_version": table.SchemaVersion,
		"topic":                   nullableString(request.Topic),
		"commands":                commands,
		"global_flags":            nonNilStrings(table.GlobalFlags),
		"flag_arity":              table.FlagArity,
		"exit_codes":              exitTable(),
		"argv_parse_failure":      table.ArgvParseFailure,
		"output_text":             table.OutputText,
	}
	nextContext(&envelope)
	return envelope, contract.ExitOK
}

type codeRegistry struct {
	DynamicCodes map[string]dynamicCodeEntry `json:"dynamic_codes"`
	Codes        map[string]codeEntry        `json:"codes"`
}

type dynamicCodeEntry struct {
	Site       string   `json:"site"`
	Pattern    string   `json:"pattern"`
	Expansions []string `json:"expansions"`
}

type codeEntry struct {
	Kind        json.RawMessage `json:"kind"`
	Meaning     string          `json:"meaning"`
	Remediation string          `json:"remediation"`
}

// kinds accepts the registry's single-kind string or its multi-kind array.
func (e codeEntry) kinds() ([]string, error) {
	var single string
	if err := json.Unmarshal(e.Kind, &single); err == nil {
		return []string{single}, nil
	}
	var many []string
	if err := json.Unmarshal(e.Kind, &many); err != nil {
		return nil, fmt.Errorf("registry kind is neither a string nor an array of strings")
	}
	return many, nil
}

func loadCodeRegistry() (codeRegistry, error) {
	var registry codeRegistry
	data, err := schema.Read("codes.json")
	if err != nil {
		return registry, err
	}
	if err := json.Unmarshal(data, &registry); err != nil {
		return registry, err
	}
	if len(registry.Codes) == 0 {
		return registry, fmt.Errorf("bundled code registry declares no codes")
	}
	return registry, nil
}

func runExplain(request Request, envelope contract.Envelope) (contract.Envelope, int) {
	registry, err := loadCodeRegistry()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "schema_bundle_unavailable", "the bundled code registry could not be read", map[string]any{"error": err.Error()})
	}
	entry, known := registry.Codes[request.Code]
	if !known {
		// Deliberately says nothing about the argument beyond the fact that it is
		// not a registered code: an unknown --code is a caller mistake, not a host
		// condition, and the registry is enumerable through `hostctl help`.
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "the requested code is not in the hostctl code registry", map[string]any{
			"registered_code_count": len(registry.Codes),
			"next":                  []string{"hostctl", "help"},
		})
	}
	kinds, err := entry.kinds()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "schema_bundle_unavailable", "the bundled code registry entry could not be decoded", map[string]any{"error": err.Error()})
	}
	sites := []map[string]any{}
	for _, name := range sortedNames(registry.DynamicCodes) {
		dynamic := registry.DynamicCodes[name]
		if stringSliceContains(dynamic.Expansions, request.Code) {
			sites = append(sites, map[string]any{"name": name, "site": dynamic.Site, "pattern": dynamic.Pattern})
		}
	}
	envelope.Result = map[string]any{
		"code": request.Code, "kinds": kinds, "meaning": entry.Meaning, "remediation": entry.Remediation,
		"dynamic_sites": sites, "registered_code_count": len(registry.Codes),
	}
	return envelope, contract.ExitOK
}

// runConfigLint is the off-host half of prescription validation: the document is
// judged on its own terms so a config repository can gate its own CI without a
// host to bind to.
func runConfigLint(request Request, envelope contract.Envelope, now time.Time) (contract.Envelope, int) {
	report := config.Lint(request.ConfigPath, now)
	if report.Limited {
		reason := "config lint exceeded its document byte or diagnostic count limit"
		envelope.Limits = contract.Limits{Limited: true, Reason: &reason}
	}
	if len(report.Diagnostics) != 0 {
		return envelope, envelope.Fail(contract.ExitConfig, "config_lint_failed", "host prescriptions did not pass off-host validation", map[string]any{"directory": request.ConfigPath, "diagnostics": report.Diagnostics, "documents": report.Documents})
	}
	if len(report.Warnings) != 0 {
		envelope.Warnings = append(envelope.Warnings, contract.Message{Code: "config_lint_warnings", Message: "host prescriptions are valid as documents but carry lint warnings", Details: map[string]any{"warnings": report.Warnings}})
	}
	envelope.Result = report
	return envelope, contract.ExitOK
}

func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func stringSliceContains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------- next actions
//
// Every next action is a registered code carrying the exact argv a caller should
// run next, so an agent never has to reconstruct a command from prose.

func nextConfigSourceStatus(envelope *contract.Envelope) {
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_config_source_status", Message: "inspect the managed config source before trusting or acting on this result", Details: map[string]any{"argv": []string{"hostctl", "config", "source", "status"}}})
}

func nextConfigSourceUpdate(envelope *contract.Envelope) {
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_config_source_update", Message: "the prescription in use is no longer current; plan a config source update", Details: map[string]any{"argv": []string{"hostctl", "config", "source", "update", "--plan"}}})
}

func nextConfigSourceInit(envelope *contract.Envelope) {
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_config_source_init", Message: "no config source is configured; plan an init against the host's config repository", Details: map[string]any{"argv": []string{"hostctl", "config", "source", "init", "--remote", "<git-url>", "--ref", "<ref>", "--plan"}}})
}

func nextConfigLint(envelope *contract.Envelope, directory string) {
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_config_lint", Message: "validate the prescription document itself, off-host and without a host binding", Details: map[string]any{"argv": []string{"hostctl", "config", "lint", "--config", directory}}})
}

func nextCapabilitiesStorage(envelope *contract.Envelope) {
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_capabilities_storage", Message: "read the adapter's full capability projection to see which assurance is missing", Details: map[string]any{"argv": []string{"hostctl", "capabilities", "storage"}}})
}

func nextStoragePlanClass(envelope *contract.Envelope, class string) {
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_storage_plan_class", Message: "the plan stopped early at a class budget; re-plan that class alone to see its full action set", Details: map[string]any{"argv": []string{"hostctl", "storage", "plan", "--class", class}, "class": class}})
}

func nextStorageReview(envelope *contract.Envelope, class string) {
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_storage_review", Message: "this class holds candidates that passed every gate and wait only on a person; issue its acknowledgement sheet", Details: map[string]any{"argv": []string{"hostctl", "storage", "review", "--class", class}, "class": class}})
}

func nextStoragePlanAcknowledged(envelope *contract.Envelope, class string) {
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_storage_plan_acknowledged", Message: "save this sheet, set acknowledged:true on the candidates you approve and acknowledged_by to your name, then plan it", Details: map[string]any{"argv": []string{"hostctl", "storage", "plan", "--class", class, "--acknowledgement", "PATH"}, "class": class}})
}

func nextStoragePlan(envelope *contract.Envelope) {
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_storage_plan", Message: "freeze and review the current host's storage plan", Details: map[string]any{"argv": []string{"hostctl", "storage", "plan"}}})
}

func nextContext(envelope *contract.Envelope) {
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_context", Message: "inspect this host's identity, config source, adapter, and runtime lock before choosing an operation", Details: map[string]any{"argv": []string{"hostctl", "context"}}})
}

func nextStorageApplyDryRun(envelope *contract.Envelope) {
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_storage_apply_dry_run", Message: "save this frozen plan, review it, then re-check it through the apply path without mutating the host", Details: map[string]any{"argv": []string{"hostctl", "storage", "apply", "--plan", "<saved-plan.json>", "--dry-run"}}})
}

// configDirectory is the directory a caller can point `config lint` at: the
// explicit --config path when given, otherwise the source the resolver actually
// read. Empty means no directory is known and no lint action is suggested.
func configDirectory(request Request, source config.Source) string {
	if request.ConfigPath != "" {
		return request.ConfigPath
	}
	return pointerValue(source.Identity.Source)
}

// notReadyNextActions is the shared response to a prescription source that is
// not ready, whether that ended the command or only warned.
// notReadyNextActions is the shared response to a prescription source that is
// not ready, whether that refused the command (includeLint: the caller needs to
// know what is wrong with the document) or only warned.
func notReadyNextActions(envelope *contract.Envelope, request Request, source config.Source, includeLint bool) {
	nextConfigSourceStatus(envelope)
	if source.Identity.State == "stale" {
		nextConfigSourceUpdate(envelope)
	}
	if directory := configDirectory(request, source); includeLint && directory != "" {
		nextConfigLint(envelope, directory)
	}
}

func truncatedClasses(artifact storageplan.Artifact) []string {
	var names []string
	for name, counts := range artifact.ClassCounts {
		if counts.Truncated {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// Parse reads argv against the grammar in command-contract.json: the table
// decides which word sequences are commands, which tokens are flags, whether
// each flag consumes a value, and which flags each command accepts and
// requires. What Parse adds is which Request field each flag fills and the
// wording of each refusal. Checks run in a fixed order, so an argv that breaks
// several rules always gets the same message.
func (a *App) Parse(args []string) (Request, error) {
	grammar, err := loadParseGrammar()
	if err != nil {
		return Request{}, fmt.Errorf("the bundled command contract could not be read: %v", err)
	}
	request := Request{Output: "json"}
	var positionals []string
	// `--plan` is two different flags in the normative table: a boolean dry-run
	// switch for `config source init|update`, and the mandatory path of the
	// frozen plan artifact for `storage apply` (SPEC §5, which forbids a digest,
	// "latest", or an implicit cached plan). The token alone cannot say which,
	// so the table marks it per_command and the verb decides, before any flag is
	// read (parseGrammar.flagArity).
	//
	// `--json` is an alias for `--output json`, the spelling the shared JSON
	// contract asks every machine-output tool to accept. Both flags select the
	// same mode, so a request may repeat one of them, but mixing `--json` with
	// `--output text` is refused rather than letting the last flag win.
	outputSet, jsonSet := false, false
	for i := 0; i < len(args); i++ {
		flag := args[i]
		isFlag, takesValue := grammar.flagArity(flag, args)
		if !isFlag {
			positionals = append(positionals, flag)
			continue
		}
		// A value flag with no word after it is refused below, in that flag's
		// own words.
		value, hasValue := "", false
		if takesValue && i+1 < len(args) {
			i++
			value, hasValue = args[i], true
		}
		switch flag {
		case "--config":
			if !hasValue || request.ConfigPath != "" {
				return Request{}, fmt.Errorf("--config requires exactly one directory")
			}
			request.ConfigPath = value
		case "--output":
			if !hasValue {
				return Request{}, fmt.Errorf("--output requires json or text")
			}
			if value != "json" && value != "text" {
				return Request{}, fmt.Errorf("--output requires json or text")
			}
			if jsonSet && value != "json" {
				return Request{}, fmt.Errorf("--json conflicts with --output %s", value)
			}
			outputSet = true
			request.Output = value
		case "--json":
			if outputSet && request.Output != "json" {
				return Request{}, fmt.Errorf("--json conflicts with --output %s", request.Output)
			}
			jsonSet = true
			request.Output = "json"
		case "--require":
			if !hasValue {
				return Request{}, fmt.Errorf("--require needs an expression")
			}
			request.Requirements = append(request.Requirements, value)
		case "--class":
			if !hasValue || request.Class != "" {
				return Request{}, fmt.Errorf("--class requires exactly one storage class name")
			}
			request.Class = value
		case "--remote":
			if !hasValue || request.Remote != "" {
				return Request{}, fmt.Errorf("--remote requires exactly one git URL")
			}
			request.Remote = value
		case "--ref":
			if !hasValue || request.Ref != "" {
				return Request{}, fmt.Errorf("--ref requires exactly one git ref")
			}
			request.Ref = value
		case "--topic":
			if !hasValue || request.Topic != "" {
				return Request{}, fmt.Errorf("--topic requires exactly one command name")
			}
			request.Topic = value
		case "--code":
			if !hasValue || request.Code != "" {
				return Request{}, fmt.Errorf("--code requires exactly one code")
			}
			request.Code = value
		case "--plan":
			if takesValue {
				if !hasValue || request.PlanPath != "" {
					return Request{}, fmt.Errorf("--plan requires exactly one plan artifact path")
				}
				request.PlanPath = value
				break
			}
			if request.Plan {
				return Request{}, fmt.Errorf("--plan may be specified once")
			}
			request.Plan = true
		case "--dry-run":
			if request.DryRun {
				return Request{}, fmt.Errorf("--dry-run may be specified once")
			}
			request.DryRun = true
		case "--operation":
			if !hasValue || request.Operation != "" {
				return Request{}, fmt.Errorf("--operation requires exactly one operation")
			}
			request.Operation = value
		case "--matched-set":
			if request.MatchedSet {
				return Request{}, fmt.Errorf("--matched-set may be specified once")
			}
			request.MatchedSet = true
		case "--acknowledgement":
			if !hasValue {
				return Request{}, fmt.Errorf("--acknowledgement requires one acknowledgement document path")
			}
			request.Acknowledgements = append(request.Acknowledgements, value)
		case "--owner":
			if !hasValue || request.Owner != "" {
				return Request{}, fmt.Errorf("--owner requires exactly one execution identity")
			}
			request.Owner = value
		case "--bytes":
			if !hasValue || request.WorkspaceBytes != 0 {
				return Request{}, fmt.Errorf("--bytes requires exactly one positive byte count")
			}
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err != nil || parsed <= 0 {
				return Request{}, fmt.Errorf("--bytes must be a positive integer")
			}
			request.WorkspaceBytes = parsed
		case "--overwrite":
			if request.Overwrite {
				return Request{}, fmt.Errorf("--overwrite may be specified once")
			}
			request.Overwrite = true
		case "--attended":
			if request.Attended {
				return Request{}, fmt.Errorf("--attended may be specified once")
			}
			request.Attended = true
		case "--root":
			if !hasValue || value == "" {
				return Request{}, fmt.Errorf("--root requires one directory")
			}
			request.Roots = append(request.Roots, value)
		default:
			// The table declares a flag this parser has no field for. A test
			// keeps the two in step; at run time the argv is refused.
			return Request{}, fmt.Errorf("flag %s is declared by the command contract but not implemented", flag)
		}
	}
	if topic, ok := positionalHelpTopic(positionals); ok {
		if request.Topic != "" {
			return Request{}, fmt.Errorf("help accepts one positional topic or --topic, not both")
		}
		request.Topic = topic
		positionals = []string{"help"}
	}

	command, ok := grammar.command(positionals)
	if !ok {
		// Bare `hostctl`, `hostctl --help` and `hostctl -h` all land here: the
		// parse-failure contract (usage on stderr, empty stdout, exit 1) is the
		// documented no-envelope exception, and `hostctl help` is its structured
		// counterpart.
		// Bracketed subsystem groups: the flat single-line form read as though
		// every verb after a subsystem name were a top-level verb of its own,
		// which is how `hostctl doctor` came to look like a typo for something
		// that did not exist. `doctor` really is a top-level verb now, and the
		// per-subsystem verbs are grouped under the subsystem they belong to.
		rejected := ""
		var unknownFlag string
		var commandWords []string
		for _, tok := range positionals {
			if strings.HasPrefix(tok, "-") {
				if tok != "--help" && tok != "-h" && unknownFlag == "" {
					unknownFlag = tok
				}
				continue
			}
			commandWords = append(commandWords, tok)
		}
		switch {
		case unknownFlag != "":
			if len(commandWords) > 0 && commandWords[0] == "secrets" {
				// Never echo unrecognized flag-shaped tokens after `secrets`,
				// which could be a secret value starting with `-`.
				rejected = "unknown flag for secrets command\n"
			} else {
				rejected = "unknown flag " + strconv.Quote(unknownFlag) + "\n"
			}
		case len(commandWords) > 0:
			// Never echo stray trailing arguments after `secrets <verb>`, which
			// might be a secret value passed on argv by mistake instead of stdin.
			if commandWords[0] == "secrets" && len(commandWords) > 2 {
				commandWords = commandWords[:2]
			}
			rejected = "unknown command " + strconv.Quote(strings.Join(commandWords, " ")) + "\n"
		}
		return Request{}, fmt.Errorf("%s", rejected+usageText+grammarHint(positionals))
	}
	request.Command = command
	// words is the command as the user typed it, for refusals.
	words := strings.ReplaceAll(command, ".", " ")

	if strings.HasPrefix(command, "workspace.") {
		request.WorkspaceRef = request.Ref
		request.Ref = ""
		if (grammar.requires(command, "--ref") && request.WorkspaceRef == "") || (grammar.requires(command, "--owner") && request.Owner == "") {
			return Request{}, fmt.Errorf("workspace mutations require --ref and --owner")
		}
		if grammar.requires(command, "--bytes") && request.WorkspaceBytes == 0 {
			return Request{}, fmt.Errorf("%s requires --bytes", words)
		}
	}
	if request.Owner != "" && !grammar.allows(command, "--owner") {
		return Request{}, fmt.Errorf("--owner is valid only for workspace mutations")
	}
	if request.WorkspaceBytes != 0 && !grammar.allows(command, "--bytes") {
		return Request{}, fmt.Errorf("--bytes is valid only for workspace acquire")
	}
	secretRefCommand := strings.HasPrefix(command, "secrets.") && grammar.allows(command, "--ref")
	if secretRefCommand {
		request.SecretRef = request.Ref
		request.Ref = ""
	}
	if len(request.Requirements) > 0 && !grammar.allows(command, "--require") {
		return Request{}, fmt.Errorf("--require is valid only for capabilities storage, capabilities supervisor, capabilities secrets, capabilities packages, capabilities managed-files, or capabilities services")
	}
	// A review sheet is issued for one named class. Issuing one document
	// covering several classes would make a single signature approve work in
	// more than one place, which is the opposite of what per-candidate
	// acknowledgement is for. That is why `storage review`, like `storage
	// census`, requires --class.
	if grammar.requires(command, "--class") && request.Class == "" {
		return Request{}, fmt.Errorf("%s requires --class NAME", words)
	}
	if request.Class != "" && !grammar.allows(command, "--class") {
		return Request{}, fmt.Errorf("--class is valid only for storage census, storage activity, storage plan, storage doctor, storage apply, storage auto, storage judge, storage inventory, storage review, and storage preview")
	}
	// SPEC §5: auto considers only eligibility:auto classes and never treats
	// absence of a human as approval, so it has no acknowledgement flag at all.
	if len(request.Acknowledgements) > 0 && !grammar.allows(command, "--acknowledgement") {
		return Request{}, fmt.Errorf("--acknowledgement is valid only for storage plan")
	}
	if request.MatchedSet && !grammar.allows(command, "--matched-set") {
		return Request{}, fmt.Errorf("--matched-set is valid only for storage inventory")
	}
	if secretRefCommand && grammar.requires(command, "--ref") && request.SecretRef == "" {
		return Request{}, fmt.Errorf("secrets set/resolve requires --ref NAME")
	}
	if request.SecretRef != "" && !secretRefCommand {
		return Request{}, fmt.Errorf("secret --ref is valid only for secrets set or resolve")
	}
	if request.Overwrite && !grammar.allows(command, "--overwrite") {
		return Request{}, fmt.Errorf("--overwrite is valid only for secrets set")
	}
	if request.Attended && !grammar.allows(command, "--attended") {
		return Request{}, fmt.Errorf("--attended is valid only for secrets set")
	}
	// SPEC §5: apply receives exactly one explicit plan reference, always. There
	// is no invocation of apply without one, so a missing --plan is a usage error
	// with no envelope, exactly like `explain` without --code.
	if grammar.requires(command, "--plan") && request.PlanPath == "" {
		return Request{}, fmt.Errorf("%s requires --plan PATH", words)
	}
	if request.PlanPath != "" && !grammar.allowsAs(command, "--plan", arityValue) {
		return Request{}, fmt.Errorf("--plan takes a plan artifact path only for storage apply, supervisor apply, config source schedule apply, managed-files apply, or managed-files reverse")
	}
	if grammar.requires(command, "--operation") && request.Operation == "" {
		return Request{}, fmt.Errorf("%s requires --operation", words)
	}
	if request.Operation != "" && !grammar.allows(command, "--operation") {
		return Request{}, fmt.Errorf("--operation is valid only for supervisor plan or config source schedule plan")
	}
	if request.DryRun && !grammar.allows(command, "--dry-run") {
		return Request{}, fmt.Errorf("--dry-run is valid only for storage apply, managed-files apply, or managed-files reverse")
	}
	// --ref has already been moved into WorkspaceRef or SecretRef for the
	// commands that read it that way, so what remains here is the config
	// source's git ref.
	if request.Command == "config.source.init" {
		if request.Remote == "" || request.Ref == "" {
			return Request{}, fmt.Errorf("config source init requires --remote and --ref")
		}
	} else if request.Remote != "" || request.Ref != "" {
		return Request{}, fmt.Errorf("--remote and --ref are valid only for config source init")
	}
	if request.Plan && !grammar.allowsAs(command, "--plan", aritySwitch) {
		return Request{}, fmt.Errorf("--plan is valid only for config source init, config source update and storage init")
	}
	// storage init writes a new host root, so the directory is named, never
	// inferred, and it needs at least one place where worktrees live.
	if grammar.requires(command, "--root") && (request.ConfigPath == "" || len(request.Roots) == 0) {
		return Request{}, fmt.Errorf("%s requires --config DIR and at least one --root DIR", words)
	}
	if len(request.Roots) != 0 && !grammar.allows(command, "--root") {
		return Request{}, fmt.Errorf("--root is valid only for storage init")
	}
	// Not grammar.allows: the table does not list --config for `help` or
	// `explain`, but Parse has always accepted it there. Only the config source
	// commands refuse it.
	if request.ConfigPath != "" && strings.HasPrefix(command, "config.source.") {
		return Request{}, fmt.Errorf("--config is not valid for config source commands")
	}
	if request.Topic != "" && !grammar.allows(command, "--topic") {
		return Request{}, fmt.Errorf("--topic is valid only for help")
	}
	if grammar.requires(command, "--code") && request.Code == "" {
		return Request{}, fmt.Errorf("%s requires --code", words)
	}
	if request.Code != "" && !grammar.allows(command, "--code") {
		return Request{}, fmt.Errorf("--code is valid only for explain")
	}
	// config lint is deliberately not served by the managed source fallback: it
	// validates a document a caller names, off-host, so the directory is required.
	if grammar.requires(command, "--config") && request.ConfigPath == "" {
		return Request{}, fmt.Errorf("%s requires --config DIR", words)
	}
	return request, nil
}

// usageText is the argv parse-failure usage block (SPEC §8). It groups each
// subsystem's verbs under that subsystem; a test holds it to the command
// table so a command cannot be added to one and not the other.
const usageText = "usage: hostctl [--config DIR] [--output json|text] <command>\n" +
	"  global:        help | explain --code CODE | context | schema | version | doctor\n" +
	"  install:       install check\n" +
	"  capabilities:  capabilities {storage | supervisor | secrets | packages | managed-files | services}\n" +
	"  storage:       storage {status | init | inventory | doctor | plan | apply | auto | judge | publish-claims | review | activity | census | preview}\n" +
	"  secrets:       secrets {status | inventory | doctor | set | resolve}\n" +
	"  packages:      packages {status | inventory | doctor}\n" +
	"  managed-files: managed-files {status | inventory | doctor | plan | apply | reverse}\n" +
	"  services:      services {status | inventory | doctor}\n" +
	"  workspace:     workspace {status | acquire | renew | release}\n" +
	"  supervisor:    supervisor {plan | apply}\n" +
	"  config:        config lint | config source {status | init | update | schedule {plan | apply}}\n" +
	"\n" +
	"`doctor` alone fans out to every subsystem's read-only doctor on this host."
