package supervisor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
)

const Marker = "hostctl-derived-v1"

type Paths struct {
	Home, Binary, Config string
	// ReceiptPath is the exact hostctl-owned maintenance receipt for the
	// derived one-shot. It is supplied by the app so observation follows the
	// same state-root policy as storage auto.
	ReceiptPath string
}

type Artifact struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Content string `json:"content"`
}

type State struct {
	Available         bool      `json:"available"`
	Writable          bool      `json:"writable"`
	WillSurviveReboot bool      `json:"will_survive_reboot"`
	Adapter           string    `json:"adapter"`
	Evidence          string    `json:"evidence"`
	Installed         bool      `json:"installed"`
	Loaded            bool      `json:"loaded"`
	Active            bool      `json:"active"`
	Drift             []Drift   `json:"drift"`
	Incumbent         UnitState `json:"incumbent"`
	Run               RunState  `json:"run"`
}

// RunState is hostctl-owned execution evidence. It is deliberately separate
// from the native supervisor fields above: launchd/systemd establish scheduling
// and unit state, while this receipt establishes the outcome of hostctl's own
// command.
type RunState struct {
	Status         string         `json:"status"`
	Inspected      bool           `json:"inspected"`
	Command        string         `json:"command"`
	Unit           string         `json:"unit"`
	ReceiptPath    string         `json:"receipt_path"`
	ReceiptVersion string         `json:"receipt_version,omitempty"`
	Outcome        string         `json:"outcome,omitempty"`
	LastStart      *string        `json:"last_start"`
	LastFinish     *string        `json:"last_finish"`
	ExitCode       *int           `json:"exit_code"`
	Freshness      FreshnessState `json:"freshness"`
	Evidence       []string       `json:"evidence"`
	Constraints    []string       `json:"constraints"`
}

type FreshnessState struct {
	Expected      bool   `json:"expected"`
	Configured    bool   `json:"configured"`
	Status        string `json:"status"`
	MaxAgeSeconds int64  `json:"max_age_seconds"`
}

const runCommand = "storage auto"

type UnitState struct {
	Enabled bool `json:"enabled"`
	Active  bool `json:"active"`
}
type Drift struct {
	Artifact string `json:"artifact"`
	Property string `json:"property"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
}

// UnitOutcome is the per-unit result of an apply operation that reports one.
// Outcome is one of the Unit* constants.
type UnitOutcome struct {
	Unit     string `json:"unit"`
	Outcome  string `json:"outcome"`
	Evidence string `json:"evidence"`
}

const (
	// UnitAlreadyEnabled: the derived unit was positively observed loaded and
	// matching the derivation, so enable performed no native mutation for it.
	UnitAlreadyEnabled = "already_enabled"
	// UnitBootstrapped: launchd reported the unit absent; it was bootstrapped
	// and then positively observed loaded.
	UnitBootstrapped = "bootstrapped"
	// UnitEnabled: systemd enable --now ran and the timer was then positively
	// observed enabled and active.
	UnitEnabled = "enabled"
)

type reportingAdapter interface {
	ApplyReport(string, config.Supervisor, Paths, []Artifact) ([]UnitOutcome, error)
}

// ApplyReport applies op and returns per-unit outcomes when the adapter reports
// them. Outcomes are returned alongside an error for units already completed
// before the failure. The result is never nil.
func ApplyReport(adapter Adapter, op string, spec config.Supervisor, paths Paths, artifacts []Artifact) ([]UnitOutcome, error) {
	var outcomes []UnitOutcome
	var err error
	if reporting, ok := adapter.(reportingAdapter); ok {
		outcomes, err = reporting.ApplyReport(op, spec, paths, artifacts)
	} else {
		err = adapter.Apply(op, spec, paths, artifacts)
	}
	if outcomes == nil {
		outcomes = []UnitOutcome{}
	}
	return outcomes, err
}

// Mutated reports whether a successful apply changed native state. Only an
// enable whose every reported unit was already enabled is known to have
// changed nothing; every other successful operation is reported as mutating.
func Mutated(op string, outcomes []UnitOutcome) bool {
	if op != "enable" || len(outcomes) == 0 {
		return true
	}
	for _, outcome := range outcomes {
		if outcome.Outcome != UnitAlreadyEnabled {
			return true
		}
	}
	return false
}

type Runner interface {
	Run(name string, args ...string) ([]byte, error)
}
type OSRunner struct{}

func (OSRunner) Run(name string, args ...string) ([]byte, error) {
	return boundedexec.Run(context.Background(), "", nil, 15*time.Second, name, args...)
}

// Adapter is the one supervisor interface. Unsupported hosts use Unavailable;
// they are not a second mutation implementation.
type Adapter interface {
	ID() string
	Derive(config.Supervisor, Paths) ([]Artifact, error)
	Observe(config.Supervisor, Paths, []Artifact) State
	Apply(string, config.Supervisor, Paths, []Artifact) error
}

func New(goos string, runner Runner) Adapter {
	if runner == nil {
		runner = OSRunner{}
	}
	switch goos {
	case "darwin":
		return &launchd{runner}
	case "linux":
		return &systemd{runner}
	default:
		return unavailable{goos}
	}
}
func Default() Adapter { return New(runtime.GOOS, nil) }

func HostPaths(home, binary, configPath string) Paths {
	return Paths{Home: home, Binary: binary, Config: configPath}
}

func Digest(artifacts []Artifact) string {
	h := sha256.New()
	for _, a := range artifacts {
		h.Write([]byte(a.Name))
		h.Write([]byte{0})
		h.Write([]byte(a.Content))
		h.Write([]byte{0})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

type Plan struct {
	SchemaVersion string                   `json:"schema_version"`
	Operation     string                   `json:"operation"`
	Adapter       string                   `json:"adapter"`
	Digest        string                   `json:"digest"`
	Artifacts     []Artifact               `json:"artifacts"`
	Incumbent     config.PreviousAuthority `json:"incumbent"`
}

func BuildPlan(operation string, adapter Adapter, spec config.Supervisor, paths Paths) (Plan, error) {
	switch operation {
	case "install", "enable", "disable", "remove", "cutover", "reverse", "run":
	default:
		return Plan{}, fmt.Errorf("unknown operation %q", operation)
	}
	if (operation == "cutover" || operation == "reverse") && !previousAuthorityRequired(spec) {
		return Plan{}, fmt.Errorf("operation %q needs supervisor.previous_authority; this prescription names no previous scheduler, so install and enable are the whole path", operation)
	}
	// A plan that apply can only refuse is not a plan. With the publisher alone
	// there is no maintenance unit to run, and the publisher's own timer runs it.
	if c, ok := adapter.(*claimsAdapter); ok && operation == "run" && c.inner == nil {
		return Plan{}, errors.New("operation \"run\" starts the storage-auto unit, and no storage-auto unit is prescribed; the claims publisher is run by its own timer, or by hand with `hostctl storage publish-claims`")
	}
	a, err := adapter.Derive(spec, paths)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{SchemaVersion: "1.0", Operation: operation, Adapter: adapter.ID(), Artifacts: a, Incumbent: spec.PreviousAuthority}
	p.Digest = planDigest(p)
	return p, nil
}

func planDigest(p Plan) string {
	p.Digest = ""
	b, _ := json.Marshal(p)
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func DecodePlan(data []byte) (Plan, error) {
	unwrapped, err := contract.UnwrapPlanEnvelope(data, "supervisor.plan", "config.source.schedule.plan")
	if err != nil {
		return Plan{}, err
	}
	var p Plan
	d := json.NewDecoder(bytes.NewReader(unwrapped))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return p, err
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return p, errors.New("supervisor plan contains trailing data")
	}
	if p.SchemaVersion != "1.0" || p.Digest != planDigest(p) {
		return p, errors.New("supervisor plan digest mismatch")
	}
	return p, nil
}

const maxUnitArtifactBytes = 1 << 20

func readArtifactBounded(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() > maxUnitArtifactBytes {
		return nil, fmt.Errorf("%s exceeds %d-byte limit", path, maxUnitArtifactBytes)
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("%s changed or is not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxUnitArtifactBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxUnitArtifactBytes {
		return nil, fmt.Errorf("%s exceeds %d-byte limit", path, maxUnitArtifactBytes)
	}
	return b, nil
}

func ownedOrAbsent(a Artifact) error {
	b, err := readArtifactBounded(a.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("ownership marker failed for %s: %w", a.Path, err)
	}
	if !bytes.Contains(b, []byte(Marker)) {
		return fmt.Errorf("ownership marker failed for %s", a.Path)
	}
	return nil
}

func install(artifacts []Artifact) error {
	for _, a := range artifacts {
		if err := ownedOrAbsent(a); err != nil {
			return err
		}
	}
	for _, a := range artifacts {
		if err := writeArtifact(a); err != nil {
			return err
		}
	}
	return nil
}

func writeArtifact(a Artifact) error {
	dir := filepath.Dir(a.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(a.Path)+".hostctl-new-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.WriteString(a.Content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, a.Path); err != nil {
		return err
	}
	cleanup = false
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: dir, Err: err}
	}
	d := os.NewFile(uintptr(fd), dir)
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
func remove(artifacts []Artifact) error {
	for _, a := range artifacts {
		if err := ownedOrAbsent(a); err != nil {
			return err
		}
	}
	for _, a := range artifacts {
		if err := os.Remove(a.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
func requireDerivedInstalled(artifacts []Artifact) error {
	for _, a := range artifacts {
		b, err := readArtifactBounded(a.Path)
		if err != nil {
			return fmt.Errorf("derived artifact %s is not installed: %w", a.Path, err)
		}
		if string(b) != a.Content {
			return fmt.Errorf("derived artifact %s has content drift", a.Path)
		}
	}
	return nil
}
func drift(artifacts []Artifact) []Drift {
	var out []Drift
	for _, a := range artifacts {
		b, err := readArtifactBounded(a.Path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			out = append(out, Drift{a.Name, "exists", "true", "false"})
		case err != nil:
			out = append(out, Drift{a.Name, "readable", "true", err.Error()})
		case string(b) != a.Content:
			out = append(out, Drift{a.Name, "content", Digest([]Artifact{a}), "different"})
		}
	}
	return out
}

func domainWritable(path string) bool {
	for {
		info, err := os.Stat(path)
		if err == nil {
			if !info.IsDir() {
				return false
			}
			perm := info.Mode().Perm()
			if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) == os.Geteuid() {
				return perm&0o200 != 0
			}
			return perm&0o002 != 0
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

func commandAvailable(r Runner, name string) bool {
	if _, ok := r.(OSRunner); !ok {
		return true
	}
	_, err := exec.LookPath(name)
	return err == nil
}

type unavailable struct{ goos string }

func (u unavailable) ID() string { return "unavailable" }
func (u unavailable) Derive(config.Supervisor, Paths) ([]Artifact, error) {
	return nil, fmt.Errorf("no supported user supervisor on %s", u.goos)
}
func (u unavailable) Observe(spec config.Supervisor, paths Paths, artifacts []Artifact) State {
	return u.ObserveAt(spec, paths, artifacts, time.Now())
}
func (u unavailable) ObserveAt(spec config.Supervisor, paths Paths, artifacts []Artifact, now time.Time) State {
	run := inspectRun(spec, paths, executionUnit(artifacts), now)
	run.Constraints = append(run.Constraints, "no supported user supervisor established native scheduling evidence")
	return State{Available: false, Adapter: u.ID(), Evidence: "no supported user supervisor", Run: run}
}
func (u unavailable) Apply(string, config.Supervisor, Paths, []Artifact) error {
	return errors.New("supervisor unavailable")
}

// ObserveAt is the deterministic observation seam used by the app and tests.
// Observe remains a compatibility wrapper for callers that do not provide a
// clock.
type clockedAdapter interface {
	ObserveAt(config.Supervisor, Paths, []Artifact, time.Time) State
}

func ObserveAt(adapter Adapter, spec config.Supervisor, paths Paths, artifacts []Artifact, now time.Time) State {
	if clocked, ok := adapter.(clockedAdapter); ok {
		return clocked.ObserveAt(spec, paths, artifacts, now)
	}
	state := adapter.Observe(spec, paths, artifacts)
	return NormalizeRunState(spec, paths, artifacts, state)
}

// NormalizeRunState keeps third-party or test adapters from silently omitting
// the hostctl execution boundary while preserving their native observation.
func NormalizeRunState(spec config.Supervisor, paths Paths, artifacts []Artifact, state State) State {
	if state.Drift == nil {
		state.Drift = []Drift{}
	}
	if state.Run.Status == "" {
		state.Run = neverInspectedRun(spec, paths.ReceiptPath, "supervisor adapter did not provide hostctl execution evidence")
		state.Run.Unit = executionUnit(artifacts)
	}
	return state
}

func freshnessFor(spec config.Supervisor) (FreshnessState, time.Duration) {
	seconds := int64(maintenance.FreshFor / time.Second)
	configured := false
	if spec.Freshness != nil && spec.Freshness.MaxAgeSeconds > 0 && spec.Freshness.MaxAgeSeconds <= int64(^uint64(0)>>1)/int64(time.Second) {
		seconds = spec.Freshness.MaxAgeSeconds
		configured = true
	}
	return FreshnessState{Expected: true, Configured: configured, Status: "unknown", MaxAgeSeconds: seconds}, time.Duration(seconds) * time.Second
}

func neverInspectedRun(spec config.Supervisor, path, reason string) RunState {
	freshness, _ := freshnessFor(spec)
	return RunState{
		Status:      "never_inspected",
		Inspected:   false,
		Command:     runCommand,
		ReceiptPath: path,
		Freshness:   freshness,
		Evidence:    []string{reason},
		Constraints: []string{"hostctl execution outcome was not inspected"},
	}
}

func executionUnit(artifacts []Artifact) string {
	for _, artifact := range artifacts {
		if strings.HasSuffix(artifact.Name, ".service") {
			return artifact.Name
		}
	}
	if len(artifacts) == 1 {
		return artifacts[0].Name
	}
	return ""
}

func inspectRun(spec config.Supervisor, paths Paths, unit string, now time.Time) RunState {
	freshness, freshFor := freshnessFor(spec)
	if strings.TrimSpace(paths.ReceiptPath) == "" {
		return neverInspectedRun(spec, paths.ReceiptPath, "receipt path was not supplied by the host path projection")
	}
	run := RunState{
		Status:      "indeterminate",
		Inspected:   true,
		Command:     runCommand,
		Unit:        unit,
		ReceiptPath: paths.ReceiptPath,
		Freshness:   freshness,
		Evidence:    []string{"hostctl-owned maintenance receipt was inspected"},
		Constraints: []string{"native supervisor state does not establish hostctl execution outcome"},
	}
	health := (maintenance.Store{Path: paths.ReceiptPath}).HealthAt(now, freshFor)
	switch health.Status {
	case "unavailable":
		run.Status = "no_receipt"
		run.Evidence = append(run.Evidence, "receipt path was inspected and no receipt exists")
		run.Constraints = append(run.Constraints, "no hostctl run outcome is available")
	case "unfinished":
		run.Status = "unfinished"
		run.Evidence = append(run.Evidence, "receipt contains a started run without a durable finish")
	case "stale":
		run.Status = "stale"
		run.Freshness.Status = "stale"
		run.Evidence = append(run.Evidence, "receipt completion is outside the configured freshness expectation")
	case "healthy":
		run.Status = "healthy"
		run.Freshness.Status = "fresh"
		run.Evidence = append(run.Evidence, "receipt contains a successful complete unscoped run")
	case "no_progress":
		run.Status = "no_progress"
		run.Freshness.Status = "fresh"
		run.Evidence = append(run.Evidence, "receipt shows known backlog persisted across at least three runs without observed reclaim progress")
		run.Constraints = append(run.Constraints, "known backlog persisted without observed reclaim progress")
	case "partial":
		// A bounded automatic invocation can finish before its backlog is
		// exhausted. maintenance.HealthAt reserves this status for a run that
		// made verified reclaim progress, so expose it as partial and healthy
		// rather than collapsing it into the generic failed state below.
		run.Status = "partial"
		run.Freshness.Status = "fresh"
		run.Evidence = append(run.Evidence, "receipt contains a bounded partial run with verified reclaim progress")
		run.Constraints = append(run.Constraints, "known backlog remains for a later bounded invocation")
	case "indeterminate":
		run.Status = "indeterminate"
		run.Constraints = append(run.Constraints, "receipt integrity or accessibility prevented outcome verification")
	default:
		run.Status = "failed"
		run.Freshness.Status = "fresh"
		run.Evidence = append(run.Evidence, "receipt contains a complete unsuccessful run")
	}
	if health.State == nil {
		return run
	}
	state := health.State
	run.ReceiptVersion = state.SchemaVersion
	run.Outcome = state.Last.Outcome
	run.LastStart = stringPointer(state.Last.StartedAt)
	if state.Last.CompletedAt != "" {
		run.LastFinish = stringPointer(state.Last.CompletedAt)
	}
	run.ExitCode = state.Last.ExitCode
	return run
}

func stringPointer(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func storageAutoArgv(s config.Supervisor, p Paths) []string {
	argv := make([]string, 0, len(s.WrapperArgv)+5)
	argv = append(argv, s.WrapperArgv...)
	argv = append(argv, p.Binary, "--config", p.Config, "storage", "auto")
	return argv
}

func launchdXMLArgs(argv []string) string {
	var b strings.Builder
	for _, arg := range argv {
		b.WriteString("<string>")
		b.WriteString(xml(arg))
		b.WriteString("</string>")
	}
	return b.String()
}

func systemdExecStartLine(wrapper []string, binary, configPath string) (string, error) {
	parts := make([]string, 0, len(wrapper)+5)
	for _, arg := range wrapper {
		escaped, err := systemdEscape(arg)
		if err != nil {
			return "", fmt.Errorf("wrapper argv: %w", err)
		}
		parts = append(parts, escaped)
	}
	parts = append(parts, systemdQuote(binary), "--config", systemdQuote(configPath), "storage", "auto")
	return strings.Join(parts, " "), nil
}

type launchd struct{ run Runner }

func (l *launchd) ID() string { return "supervisor/launchd-user" }
func (l *launchd) Derive(s config.Supervisor, p Paths) ([]Artifact, error) {
	if p.Home == "" || p.Binary == "" || p.Config == "" {
		return nil, errors.New("supervisor host paths incomplete")
	}
	path := filepath.Join(p.Home, "Library/LaunchAgents/dev.hostctl.storage-auto.plist")
	logs := filepath.Join(p.Home, "Library/Logs/hostctl")
	c := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<!-- %s -->
<key>Label</key><string>dev.hostctl.storage-auto</string>
<key>ProgramArguments</key><array>%s</array>
<key>StartCalendarInterval</key><dict><key>Hour</key><integer>%d</integer><key>Minute</key><integer>%d</integer></dict>
<key>WorkingDirectory</key><string>%s</string>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
<key>ProcessType</key><string>Background</string>
<key>LowPriorityIO</key><true/>
<key>StandardOutPath</key><string>%s/storage-auto.log</string><key>StandardErrorPath</key><string>%s/storage-auto.err.log</string>
</dict></plist>
`, Marker, launchdXMLArgs(storageAutoArgv(s, p)), s.Schedule.Hour, s.Schedule.Minute, xml(p.Home), xml(logs), xml(logs))
	if s.ResourcePriority != nil && *s.ResourcePriority == "normal" {
		c = strings.Replace(c, "<key>ProcessType</key><string>Background</string>\n<key>LowPriorityIO</key><true/>", "<key>ProcessType</key><string>Standard</string>\n<key>LowPriorityIO</key><false/>", 1)
	}
	if s.Schedule.IntervalMinutes != nil {
		c = strings.Replace(c, "<key>WorkingDirectory</key>", fmt.Sprintf("<key>StartInterval</key><integer>%d</integer>\n<key>WorkingDirectory</key>", *s.Schedule.IntervalMinutes*60), 1)
	}
	return []Artifact{{"dev.hostctl.storage-auto", path, c}}, nil
}
func (l *launchd) Observe(s config.Supervisor, p Paths, a []Artifact) State {
	return l.ObserveAt(s, p, a, time.Now())
}
func (l *launchd) ObserveAt(s config.Supervisor, p Paths, a []Artifact, now time.Time) State {
	writable := domainWritable(filepath.Join(p.Home, "Library", "LaunchAgents"))
	launchctl := commandAvailable(l.run, "launchctl")
	st := State{Writable: writable, Adapter: l.ID(), Drift: drift(a), WillSurviveReboot: false}
	st.Installed = len(st.Drift) == 0
	st.Run = inspectRun(s, p, executionUnit(a), now)
	if !launchctl {
		st.Evidence = "launchctl absent"
		return st
	}
	if !writable {
		st.Evidence = "user LaunchAgents domain is not writable"
		return st
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	if _, err := l.run.Run("launchctl", "print", domain); err != nil {
		st.Evidence = domain + " domain is absent or unreadable; GUI LaunchAgents require an interactive login session"
		st.Incumbent = l.observeIncumbent(s)
		return st
	}
	st.Available = true
	st.Evidence = domain + " user domain; GUI LaunchAgents require login and do not establish boot-time unattended scheduling"
	out, err := l.run.Run("launchctl", "print", domain+"/"+launchdLabel(a))
	st.Loaded = err == nil
	if err != nil {
		var nativeExit interface{ ExitCode() int }
		if !errors.As(err, &nativeExit) || nativeExit.ExitCode() != 113 {
			st.Available = false
			st.Evidence = domain + " derived unit state could not be observed; GUI LaunchAgents require login"
		}
	}
	if st.Loaded {
		observation := parseLaunchdUnitObservation(out)
		st.Active = observation.Active()
		if observation.SpawnFailed() {
			st.Available = false
			st.Evidence += "; derived unit reports job state = spawn failed"
		}
		if observation.LastExit != "" {
			st.Evidence += "; derived unit reports last exit reason = " + observation.LastExit
		}
	}
	st.Incumbent = l.observeIncumbent(s)
	return st
}

func (l *launchd) observeIncumbent(s config.Supervisor) UnitState {
	if strings.TrimSpace(s.PreviousAuthority.Unit) == "" {
		return UnitState{}
	}
	out, err := l.run.Run("launchctl", "print", s.PreviousAuthority.Unit)
	enabled := err == nil
	active := enabled && !bytes.Contains(out, []byte("state = not running")) && !bytes.Contains(out, []byte("active count = 0"))
	return UnitState{Enabled: enabled, Active: active}
}
func (l *launchd) Apply(op string, s config.Supervisor, p Paths, a []Artifact) error {
	_, err := l.ApplyReport(op, s, p, a)
	return err
}

// ApplyReport is Apply plus the per-unit outcomes of operations that report
// them. Enable and cutover report whether each derived unit was already loaded
// or was bootstrapped by this call.
func (l *launchd) ApplyReport(op string, s config.Supervisor, p Paths, a []Artifact) ([]UnitOutcome, error) {
	if !domainWritable(filepath.Join(p.Home, "Library", "LaunchAgents")) || !commandAvailable(l.run, "launchctl") {
		return nil, errors.New("launchctl absent or user LaunchAgents domain is not writable")
	}
	switch op {
	case "enable":
		return l.enable(s, p, a)
	case "cutover":
		if !previousAuthorityRequired(s) {
			return nil, errors.New("unsupported operation")
		}
		if e := requireDerivedInstalled(a); e != nil {
			return nil, e
		}
		if _, e := l.run.Run("launchctl", "bootout", s.PreviousAuthority.Unit); e != nil {
			if e := ignoreNotLoaded(e); e != nil {
				return nil, e
			}
		}
		if _, e := l.run.Run("launchctl", "print", s.PreviousAuthority.Unit); e == nil {
			return nil, errors.New("incumbent remained active")
		}
		if e := persistDisableIncumbent(s.PreviousAuthority.Path); e != nil {
			return nil, e
		}
		return l.enable(s, p, a)
	}
	return nil, l.apply(op, s, p, a)
}

// enable is idempotent per derived unit. launchctl bootstrap refuses a service
// that is already loaded, so the unit's native state is established first:
// a positive lookup whose top-level association matches the derived artifact
// counts as already enabled, launchd's explicit not-found result is the only
// state that permits bootstrap, and every other probe result fails closed.
func (l *launchd) enable(s config.Supervisor, p Paths, a []Artifact) ([]UnitOutcome, error) {
	if e := requireDerivedInstalled(a); e != nil {
		return nil, e
	}
	if previousAuthorityRequired(s) {
		if st := l.Observe(s, p, a); st.Incumbent.Enabled {
			return nil, errors.New("previous authority is still enabled")
		}
	}
	if len(a) != 1 {
		return nil, errors.New("derived artifact count")
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	unit := domain + "/" + launchdLabel(a)
	loaded, err := probeLaunchdDerivedLoaded(l.run, unit, a[0])
	if err != nil {
		return nil, err
	}
	if loaded {
		return []UnitOutcome{{Unit: a[0].Name, Outcome: UnitAlreadyEnabled, Evidence: unit + " is loaded from the derived path with the derived program arguments; installed plist matches the derivation"}}, nil
	}
	if _, err := l.run.Run("launchctl", "bootstrap", domain, a[0].Path); err != nil {
		return nil, fmt.Errorf("launchctl bootstrap %s: %w", unit, err)
	}
	loaded, err = probeLaunchdDerivedLoaded(l.run, unit, a[0])
	if err != nil {
		return nil, fmt.Errorf("bootstrap of %s was accepted but its loaded state could not be verified: %w", unit, err)
	}
	if !loaded {
		return nil, fmt.Errorf("bootstrap of %s was accepted but the unit is not loaded", unit)
	}
	return []UnitOutcome{{Unit: a[0].Name, Outcome: UnitBootstrapped, Evidence: unit + " was absent and is now loaded from the derived path with the derived program arguments"}}, nil
}

// probeLaunchdDerivedLoaded returns true only when launchd positively reports
// the unit loaded from the artifact's exact path with the artifact's exact
// program arguments, and false only for launchd's explicit not-found exit.
// A loaded unit with any other association is not adopted or replaced.
func probeLaunchdDerivedLoaded(r Runner, unit string, artifact Artifact) (bool, error) {
	out, err := r.Run("launchctl", "print", unit)
	if err != nil {
		var exit interface{ ExitCode() int }
		if errors.As(err, &exit) && exit.ExitCode() == 113 {
			return false, nil
		}
		return false, fmt.Errorf("native state of %s could not be verified: %w", unit, err)
	}
	association, ok := parseLaunchdAssociation(out)
	if !ok {
		return false, fmt.Errorf("loaded unit %s has a malformed or incomplete native association", unit)
	}
	want, ok := launchdProgramArguments(artifact.Content)
	if !ok {
		return false, fmt.Errorf("derived artifact %s has no program arguments", artifact.Name)
	}
	if association.Path != artifact.Path || association.Program != want[0] || !equalStrings(association.Arguments, want) {
		return false, fmt.Errorf("loaded unit %s does not match the derived path or program arguments; disable it before enabling again", unit)
	}
	return true, nil
}

// launchdProgramArguments reads the ProgramArguments array of a derived plist.
// Derived plists never set Program, so launchd's program is the first argument.
func launchdProgramArguments(content string) ([]string, bool) {
	const open, closing = "<key>ProgramArguments</key><array>", "</array>"
	if strings.Count(content, open) != 1 {
		return nil, false
	}
	rest := content[strings.Index(content, open)+len(open):]
	end := strings.Index(rest, closing)
	if end < 0 {
		return nil, false
	}
	body := rest[:end]
	unescape := strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&amp;", "&")
	var args []string
	for body != "" {
		if !strings.HasPrefix(body, "<string>") {
			return nil, false
		}
		body = body[len("<string>"):]
		stop := strings.Index(body, "</string>")
		if stop < 0 {
			return nil, false
		}
		args = append(args, unescape.Replace(body[:stop]))
		body = body[stop+len("</string>"):]
	}
	return args, len(args) > 0
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (l *launchd) apply(op string, s config.Supervisor, p Paths, a []Artifact) error {
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	own := domain + "/" + launchdLabel(a)
	switch op {
	case "run":
		if err := requireStorageRunArtifacts(l, s, p, a); err != nil {
			return err
		}
		if len(a) != 1 {
			return errors.New("derived storage unit set is incomplete")
		}
		if err := requireLaunchdPreviousAuthorityAbsent(l.run, s); err != nil {
			return err
		}
		if err := requireLaunchdLoadedAssociation(l.run, own, a[0], p); err != nil {
			return err
		}
		// No -k: an active native invocation must never be killed or restarted.
		_, err := l.run.Run("launchctl", "kickstart", own)
		return err
	case "install":
		for _, x := range a {
			if err := ownedOrAbsent(x); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(filepath.Join(p.Home, "Library/Logs/hostctl"), 0o700); err != nil {
			return err
		}
		return install(a)
	case "disable":
		if len(a) != 1 {
			return errors.New("derived artifact count")
		}
		if err := ownedOrAbsent(a[0]); err != nil {
			return err
		}
		_, e := l.run.Run("launchctl", "bootout", own)
		return ignoreNotLoaded(e)
	case "remove":
		for _, x := range a {
			if err := ownedOrAbsent(x); err != nil {
				return err
			}
		}
		if l.Observe(s, p, a).Loaded {
			return errors.New("derived unit is still loaded")
		}
		return remove(a)
	case "reverse":
		if !previousAuthorityRequired(s) {
			return errors.New("unsupported operation")
		}
		if e := l.Apply("disable", s, p, a); e != nil {
			return e
		}
		if _, e := l.run.Run("launchctl", "print", own); e == nil {
			return errors.New("hostctl unit remained active")
		}
		if e := restoreIncumbent(s.PreviousAuthority.Path); e != nil {
			return e
		}
		_, e := l.run.Run("launchctl", "bootstrap", domain, s.PreviousAuthority.Path)
		return e
	}
	return errors.New("unsupported operation")
}

type systemd struct{ run Runner }

func (s *systemd) ID() string { return "supervisor/systemd-user" }
func (s *systemd) Derive(c config.Supervisor, p Paths) ([]Artifact, error) {
	if p.Home == "" || p.Binary == "" || p.Config == "" {
		return nil, errors.New("supervisor host paths incomplete")
	}
	dir := filepath.Join(p.Home, ".config/systemd/user")
	logs := filepath.Join(p.Home, ".local/state/hostctl")
	home, err := systemdPathAssignment(p.Home)
	if err != nil {
		return nil, fmt.Errorf("working directory: %w", err)
	}
	stdout, err := systemdPathAssignment(filepath.Join(logs, "storage-auto.log"))
	if err != nil {
		return nil, fmt.Errorf("standard output: %w", err)
	}
	stderr, err := systemdPathAssignment(filepath.Join(logs, "storage-auto.err.log"))
	if err != nil {
		return nil, fmt.Errorf("standard error: %w", err)
	}
	execStart, err := systemdExecStartLine(c.WrapperArgv, p.Binary, p.Config)
	if err != nil {
		return nil, err
	}
	service := fmt.Sprintf("# %s\n[Unit]\nDescription=hostctl storage scheduled one-shot\n[Service]\nType=oneshot\nWorkingDirectory=%s\nExecStart=%s\nNice=10\nIOSchedulingClass=idle\nStandardOutput=append:%s\nStandardError=append:%s\n", Marker, home, execStart, stdout, stderr)
	if c.ResourcePriority != nil && *c.ResourcePriority == "normal" {
		service = strings.Replace(service, "Nice=10\nIOSchedulingClass=idle\n", "Nice=0\nIOSchedulingClass=best-effort\nIOSchedulingPriority=4\n", 1)
	}
	timer := fmt.Sprintf("# %s\n[Unit]\nDescription=hostctl storage schedule\n[Timer]\nOnCalendar=*-*-* %02d:%02d:00\nPersistent=true\nUnit=hostctl-storage-auto.service\n[Install]\nWantedBy=timers.target\n", Marker, c.Schedule.Hour, c.Schedule.Minute)
	if c.Schedule.IntervalMinutes != nil {
		timer = strings.Replace(timer, "Persistent=true", fmt.Sprintf("OnUnitActiveSec=%ds\nPersistent=true", *c.Schedule.IntervalMinutes*60), 1)
	}

	return []Artifact{{"hostctl-storage-auto.service", filepath.Join(dir, "hostctl-storage-auto.service"), service}, {"hostctl-storage-auto.timer", filepath.Join(dir, "hostctl-storage-auto.timer"), timer}}, nil
}
func (s *systemd) Observe(c config.Supervisor, p Paths, a []Artifact) State {
	return s.ObserveAt(c, p, a, time.Now())
}
func (s *systemd) ObserveAt(c config.Supervisor, p Paths, a []Artifact, now time.Time) State {
	writable := domainWritable(filepath.Join(p.Home, ".config/systemd/user"))
	available := writable && commandAvailable(s.run, "systemctl")
	st := State{Available: available, Writable: writable, Adapter: s.ID(), Evidence: "systemd --user", Drift: drift(a)}
	if !available {
		st.Evidence = "systemctl absent or systemd user domain is not writable"
		st.Run = inspectRun(c, p, executionUnit(a), now)
		return st
	}
	st.Installed = len(st.Drift) == 0
	_, e := s.run.Run("systemctl", "--user", "is-enabled", systemdTimerName(a))
	st.Loaded = e == nil
	st.WillSurviveReboot = st.Loaded
	_, e = s.run.Run("systemctl", "--user", "is-active", systemdServiceName(a))
	st.Active = e == nil
	if previousAuthorityRequired(c) {
		_, e = s.run.Run("systemctl", "--user", "is-enabled", c.PreviousAuthority.Unit)
		st.Incumbent.Enabled = e == nil
		_, e = s.run.Run("systemctl", "--user", "is-active", c.PreviousAuthority.Unit)
		st.Incumbent.Active = e == nil
	}
	st.Run = inspectRun(c, p, executionUnit(a), now)
	return st
}
func (s *systemd) Apply(op string, c config.Supervisor, p Paths, a []Artifact) error {
	_, err := s.ApplyReport(op, c, p, a)
	return err
}

// ApplyReport is Apply plus per-unit outcomes for enable and cutover.
func (s *systemd) ApplyReport(op string, c config.Supervisor, p Paths, a []Artifact) ([]UnitOutcome, error) {
	if !domainWritable(filepath.Join(p.Home, ".config/systemd/user")) || !commandAvailable(s.run, "systemctl") {
		return nil, errors.New("systemctl absent or systemd user domain is not writable")
	}
	switch op {
	case "enable":
		return s.enable(c, p, a)
	case "cutover":
		if !previousAuthorityRequired(c) {
			return nil, errors.New("unsupported operation")
		}
		if e := requireDerivedInstalled(a); e != nil {
			return nil, e
		}
		if _, e := s.run.Run("systemctl", "--user", "disable", "--now", c.PreviousAuthority.Unit); e != nil {
			return nil, e
		}
		if _, e := s.run.Run("systemctl", "--user", "is-active", c.PreviousAuthority.Unit); e == nil {
			return nil, errors.New("incumbent remained active")
		}
		return s.enable(c, p, a)
	}
	return nil, s.apply(op, c, p, a)
}

// enable reports each derived timer as already enabled only when systemd
// positively shows it loaded from the derived path, enabled, active, and not
// awaiting a daemon reload. Any other or unreadable state runs the native
// enable, which systemd itself makes idempotent, and then requires the same
// positive state; an unverifiable result fails closed.
func (s *systemd) enable(c config.Supervisor, p Paths, a []Artifact) ([]UnitOutcome, error) {
	if e := requireDerivedInstalled(a); e != nil {
		return nil, e
	}
	if previousAuthorityRequired(c) {
		if st := s.Observe(c, p, a); st.Incumbent.Enabled {
			return nil, errors.New("previous authority is still enabled")
		}
	}
	timer, ok := systemdTimerArtifact(a)
	if !ok {
		return nil, errors.New("derived timer artifact is missing")
	}
	if enabled, _ := systemdDerivedTimerEnabled(s.run, timer); enabled {
		return []UnitOutcome{{Unit: timer.Name, Outcome: UnitAlreadyEnabled, Evidence: timer.Name + " is loaded from the derived path, enabled, and active"}}, nil
	}
	if _, e := s.run.Run("systemctl", "--user", "enable", "--now", timer.Name); e != nil {
		return nil, e
	}
	enabled, err := systemdDerivedTimerEnabled(s.run, timer)
	if err != nil {
		return nil, fmt.Errorf("enable of %s was accepted but its state could not be verified: %w", timer.Name, err)
	}
	if !enabled {
		return nil, fmt.Errorf("enable of %s was accepted but the timer is not an enabled active derived unit", timer.Name)
	}
	return []UnitOutcome{{Unit: timer.Name, Outcome: UnitEnabled, Evidence: timer.Name + " was enabled and started and is now loaded from the derived path"}}, nil
}

func systemdTimerArtifact(a []Artifact) (Artifact, bool) {
	for _, artifact := range a {
		if strings.HasSuffix(artifact.Name, ".timer") {
			return artifact, true
		}
	}
	return Artifact{}, false
}

func systemdDerivedTimerEnabled(r Runner, timer Artifact) (bool, error) {
	out, err := r.Run("systemctl", "--user", "show", timer.Name, "--property=LoadState,ActiveState,UnitFileState,FragmentPath,NeedDaemonReload", "--no-pager")
	if err != nil {
		return false, err
	}
	fields := parseSystemdFields(string(out))
	for _, key := range []string{"LoadState", "ActiveState", "UnitFileState", "FragmentPath", "NeedDaemonReload"} {
		if _, ok := fields[key]; !ok {
			return false, errors.New("systemd timer state was incomplete")
		}
	}
	return fields["LoadState"] == "loaded" && fields["ActiveState"] == "active" && fields["UnitFileState"] == "enabled" && fields["FragmentPath"] == timer.Path && fields["NeedDaemonReload"] == "no", nil
}

func (s *systemd) apply(op string, c config.Supervisor, p Paths, a []Artifact) error {
	switch op {
	case "run":
		if err := requireStorageRunArtifacts(s, c, p, a); err != nil {
			return err
		}
		if err := requireSystemdPreviousAuthorityAbsent(s.run, c); err != nil {
			return err
		}
		if err := requireSystemdLoadedAssociation(s.run, c, a, p); err != nil {
			return err
		}
		// Queue under systemd ownership; never wait for cleanup in the caller.
		_, err := s.run.Run("systemctl", "--user", "start", "--no-block", systemdServiceName(a))
		return err
	case "install":
		for _, x := range a {
			if err := ownedOrAbsent(x); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(filepath.Join(p.Home, ".local/state/hostctl"), 0o700); err != nil {
			return err
		}
		if e := install(a); e != nil {
			return e
		}
		_, e := s.run.Run("systemctl", "--user", "daemon-reload")
		return e
	case "disable":
		for _, x := range a {
			if e := ownedOrAbsent(x); e != nil {
				return e
			}
		}
		_, e := s.run.Run("systemctl", "--user", "disable", "--now", systemdTimerName(a))
		return ignoreNotLoaded(e)
	case "remove":
		for _, x := range a {
			if err := ownedOrAbsent(x); err != nil {
				return err
			}
		}
		if s.Observe(c, p, a).Loaded {
			return errors.New("derived timer is still enabled")
		}
		if err := remove(a); err != nil {
			return err
		}
		_, e := s.run.Run("systemctl", "--user", "daemon-reload")
		return e
	case "reverse":
		if !previousAuthorityRequired(c) {
			return errors.New("unsupported operation")
		}
		if e := s.Apply("disable", c, p, a); e != nil {
			return e
		}
		if _, e := s.run.Run("systemctl", "--user", "is-active", systemdServiceName(a)); e == nil {
			return errors.New("hostctl unit remained active")
		}
		_, e := s.run.Run("systemctl", "--user", "enable", "--now", c.PreviousAuthority.Unit)
		return e
	}
	return errors.New("unsupported operation")
}

func xml(v string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(v)
}

// systemdQuote renders an argv token for ExecStart=-style command lines, where
// systemd applies shell-like quoting and backslash escapes (systemd.unit(5),
// "Command lines").
func systemdQuote(v string) string { return `"` + strings.ReplaceAll(v, `"`, `\"`) + `"` }

// systemdPathAssignment validates a value interpolated into a plain systemd
// path assignment: WorkingDirectory= and the file target of
// StandardOutput=append: (systemd.exec(5)). Those keys take the raw remainder
// of the line as an absolute path — quote characters are literal and make the
// value non-absolute, so unlike ExecStart= argv they must never be quoted, and
// characters systemd would re-interpolate cannot be admitted because a raw
// assignment has no escaping mechanism.
func systemdPathAssignment(v string) (string, error) {
	if v == "" || !path.IsAbs(v) {
		return "", errors.New("path must be absolute")
	}
	if hasControl(v) || strings.ContainsAny(v, `%"$\`) {
		return "", errors.New("path is not safe for a systemd path assignment")
	}
	return v, nil
}
func persistDisableIncumbent(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("incumbent path is empty")
	}
	disabled := path + ".hostctl-cutover-disabled"
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, disabledErr := os.Stat(disabled); disabledErr == nil {
				return nil
			}
		}
		return fmt.Errorf("incumbent unit not observed: %w", err)
	}
	return os.Rename(path, disabled)
}

func restoreIncumbent(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("incumbent path is empty")
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("incumbent unit not observed: %w", err)
	}
	return os.Rename(path+".hostctl-cutover-disabled", path)
}

func ignoreNotLoaded(err error) error {
	if err != nil && strings.Contains(err.Error(), "not loaded") {
		return nil
	}
	return err
}

// A run request may target only the exact derived storage unit. It cannot start
// an incumbent, a judgment publisher, or a config-source update service.
func requireStorageRunArtifacts(adapter Adapter, spec config.Supervisor, paths Paths, artifacts []Artifact) error {
	expected, err := adapter.Derive(spec, paths)
	if err != nil {
		return err
	}
	if !artifactsIdentityEqual(expected, artifacts) {
		return errors.New("run requires exact derived storage artifacts")
	}
	return requireDerivedInstalled(artifacts)
}

// requireLaunchdPreviousAuthorityAbsent proves that an incumbent cannot run
// beside the hostctl-owned storage unit. A successful native lookup means the
// incumbent is still loaded, even when its current process is idle. A native
// lookup failure is treated as absence only for the supervisor's explicit
// not-found result; permission, transport, and malformed-output failures are
// ambiguous and fail closed.
func requireLaunchdPreviousAuthorityAbsent(r Runner, spec config.Supervisor) error {
	unit := strings.TrimSpace(spec.PreviousAuthority.Unit)
	if unit == "" {
		return nil
	}
	_, err := r.Run("launchctl", "print", unit)
	if err == nil {
		return errors.New("previous authority remains loaded")
	}
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) && exit.ExitCode() == 113 {
		return nil
	}
	return fmt.Errorf("previous authority state could not be verified: %w", err)
}

func requireSystemdPreviousAuthorityAbsent(r Runner, spec config.Supervisor) error {
	unit := strings.TrimSpace(spec.PreviousAuthority.Unit)
	if unit == "" {
		return nil
	}
	out, err := r.Run("systemctl", "--user", "show", unit, "--property=LoadState,ActiveState,UnitFileState", "--no-pager")
	if err != nil {
		return fmt.Errorf("previous authority state could not be verified: %w", err)
	}
	fields := parseSystemdFields(string(out))
	loadState, activeState := fields["LoadState"], fields["ActiveState"]
	unitFileState := fields["UnitFileState"]
	ok := loadState != "" && activeState != "" && unitFileState != ""
	if !ok {
		return errors.New("previous authority state was incomplete")
	}
	if activeState != "inactive" || (loadState != "not-found" && !(loadState == "loaded" && (unitFileState == "disabled" || unitFileState == "masked"))) {
		return errors.New("previous authority remains loaded or its state is ambiguous")
	}
	return nil
}

func requireLaunchdLoadedAssociation(r Runner, unit string, artifact Artifact, paths Paths) error {
	out, err := r.Run("launchctl", "print", unit)
	if err != nil {
		return errors.New("derived storage unit is not verifiably loaded")
	}
	association, ok := parseLaunchdAssociation(out)
	if !ok {
		return errors.New("loaded storage unit association is malformed")
	}
	if association.SpawnFailed {
		return errors.New("derived storage unit reports spawn failure")
	}
	want, ok := launchdProgramArguments(artifact.Content)
	if !ok {
		return errors.New("derived storage artifact has no program arguments")
	}
	if association.Path != artifact.Path || association.Program != want[0] {
		return errors.New("loaded storage unit does not match the derived path or program")
	}
	if len(association.Arguments) != len(want) {
		return errors.New("loaded storage unit arguments differ from the derived invocation")
	}
	for i := range want {
		if association.Arguments[i] != want[i] {
			return errors.New("loaded storage unit arguments differ from the derived invocation")
		}
	}
	return nil
}

type launchdAssociation struct {
	Path        string
	Program     string
	Arguments   []string
	SpawnFailed bool
}

// parseLaunchdAssociation reads only the unit's first-level fields. launchctl
// nests event-trigger state below those fields, so treating every matching line
// as authoritative can associate a healthy unit with a child event.
func parseLaunchdAssociation(out []byte) (launchdAssociation, bool) {
	var association launchdAssociation
	lines := strings.Split(string(out), "\n")
	firstNonEmpty := true
	topLevel := 0
	headered := false
	inArguments := false
	var arguments []string
	seen := map[string]bool{}
	for _, raw := range lines {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		indent := leadingTabs(raw)
		line := strings.TrimSpace(raw)
		if firstNonEmpty {
			firstNonEmpty = false
			if indent == 0 && strings.HasSuffix(line, "= {") {
				headered = true
				topLevel = 1
				continue
			}
		}
		if !headered && !inArguments && (raw[0] == ' ' || raw[0] == '\t') {
			continue
		}
		if headered && !inArguments && indent != topLevel {
			continue
		}
		if inArguments {
			if headered && indent == topLevel && line == "}" {
				inArguments = false
				continue
			}
			if !headered && line == "}" {
				inArguments = false
				continue
			}
			if headered && indent <= topLevel {
				return launchdAssociation{}, false
			}
			arguments = append(arguments, launchdPrintValue(line))
			continue
		}
		if strings.HasPrefix(line, "arguments = {") {
			inArguments = true
			continue
		}
		key, value, ok := strings.Cut(line, " = ")
		if !ok {
			continue
		}
		switch key {
		case "path":
			if seen[key] {
				return launchdAssociation{}, false
			}
			seen[key] = true
			association.Path = launchdPrintValue(value)
		case "program":
			if seen[key] {
				return launchdAssociation{}, false
			}
			seen[key] = true
			association.Program = launchdPrintValue(value)
		case "job state":
			if seen[key] {
				return launchdAssociation{}, false
			}
			seen[key] = true
			association.SpawnFailed = strings.EqualFold(strings.TrimSpace(value), "spawn failed")
		}
	}
	if inArguments || association.Path == "" || association.Program == "" || arguments == nil {
		return launchdAssociation{}, false
	}
	association.Arguments = arguments
	return association, true
}

func launchdPrintValue(value string) string {
	value = strings.TrimSpace(strings.TrimSuffix(value, ","))
	if unquoted, err := strconv.Unquote(value); err == nil {
		return unquoted
	}
	return value
}

func requireSystemdLoadedAssociation(r Runner, spec config.Supervisor, artifacts []Artifact, paths Paths) error {
	if len(artifacts) != 2 {
		return errors.New("derived storage unit set is incomplete")
	}
	timerName := systemdTimerName(artifacts)
	timerOut, err := r.Run("systemctl", "--user", "show", timerName, "--property=LoadState,ActiveState,FragmentPath,NeedDaemonReload,DropInPaths", "--no-pager")
	if err != nil {
		return errors.New("derived storage timer is not verifiably active")
	}
	timer, ok := parseSystemdUnitStatesWithPath(string(timerOut))
	if !ok || timer["LoadState"] != "loaded" || timer["ActiveState"] != "active" || timer["FragmentPath"] != artifacts[1].Path || timer["NeedDaemonReload"] != "no" || !emptyNativeDropIns(timer) {
		return errors.New("derived storage timer is not an active exact loaded unit")
	}
	serviceName := systemdServiceName(artifacts)
	serviceOut, err := r.Run("systemctl", "--user", "show", serviceName, "--property=LoadState,FragmentPath,ExecStart,NeedDaemonReload,DropInPaths", "--no-pager")
	if err != nil {
		return errors.New("derived storage service is not verifiably loaded")
	}
	service, ok := parseSystemdUnitStatesWithPath(string(serviceOut))
	if !ok || service["LoadState"] != "loaded" || service["FragmentPath"] != artifacts[0].Path || service["NeedDaemonReload"] != "no" || !emptyNativeDropIns(service) {
		return errors.New("derived storage service is not an exact loaded unit")
	}
	execStart := service["ExecStart"]
	want := storageAutoArgv(spec, paths)
	if !systemdExecStartMatches(execStart, want) {
		return errors.New("loaded storage service arguments differ from the derived invocation")
	}
	return nil
}

func systemdExecStartMatches(execStart string, want []string) bool {
	const marker = "argv[]="
	start := strings.Index(execStart, marker)
	if start < 0 {
		return false
	}
	// systemd can set argv[0] independently of the executable (the @ prefix).
	// Verify the executable path as well as the ordered argument vector.
	prefix := strings.TrimSpace(execStart[:start])
	if len(want) == 0 || !strings.HasPrefix(prefix, "{ path=") || !strings.HasSuffix(prefix, ";") {
		return false
	}
	executable, valid := splitSupervisorWords(strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(prefix, "{ path="), ";")))
	if !valid || len(executable) != 1 || executable[0] != want[0] {
		return false
	}
	argv := execStart[start+len(marker):]
	tail := ""
	if end := strings.Index(argv, " ;"); end >= 0 {
		tail = argv[end:]
		argv = argv[:end]
	}
	if strings.Contains(tail, marker) || strings.Contains(tail, "{ path=") {
		return false
	}
	got, ok := splitSupervisorWords(strings.TrimSpace(argv))
	if !ok || len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func splitSupervisorWords(value string) ([]string, bool) {
	var words []string
	var word strings.Builder
	inQuote := false
	escaped := false
	started := false
	flush := func() {
		if started {
			words = append(words, word.String())
			word.Reset()
			started = false
		}
	}
	for _, r := range value {
		if escaped {
			word.WriteRune(r)
			escaped = false
			started = true
			continue
		}
		if r == '\\' {
			escaped = true
			started = true
			continue
		}
		if r == '"' {
			inQuote = !inQuote
			started = true
			continue
		}
		if !inQuote && (r == ' ' || r == '\t') {
			flush()
			continue
		}
		word.WriteRune(r)
		started = true
	}
	if escaped || inQuote {
		return nil, false
	}
	flush()
	return words, len(words) > 0
}

func parseSystemdUnitStatesWithPath(out string) (map[string]string, bool) {
	fields := parseSystemdFields(out)
	_, loadOK := fields["LoadState"]
	_, pathOK := fields["FragmentPath"]
	return fields, loadOK && pathOK
}

func parseSystemdFields(out string) map[string]string {
	fields := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" || strings.Contains(key, " ") {
			return map[string]string{}
		}
		if _, exists := fields[key]; exists {
			return map[string]string{}
		}
		fields[key] = value
	}
	return fields
}

func emptyNativeDropIns(fields map[string]string) bool {
	value, inspected := fields["DropInPaths"]
	return inspected && value == ""
}
