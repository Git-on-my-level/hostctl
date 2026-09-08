package supervisor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/config"
	"hostctl/internal/maintenance"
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
	case "install", "enable", "disable", "remove", "cutover", "reverse":
	default:
		return Plan{}, fmt.Errorf("unknown operation %q", operation)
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
	var p Plan
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return p, err
	}
	if p.SchemaVersion != "1.0" || p.Digest != planDigest(p) {
		return p, errors.New("supervisor plan digest mismatch")
	}
	return p, nil
}

func ownedOrAbsent(a Artifact) error {
	b, err := os.ReadFile(a.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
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
		if err := os.MkdirAll(filepath.Dir(a.Path), 0o755); err != nil {
			return err
		}
		tmp := a.Path + ".hostctl-new"
		if err := os.WriteFile(tmp, []byte(a.Content), 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, a.Path); err != nil {
			return err
		}
	}
	return nil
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
		b, err := os.ReadFile(a.Path)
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
		b, err := os.ReadFile(a.Path)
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
			perm := info.Mode().Perm()
			if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) == os.Geteuid() {
				return perm&0o200 != 0
			}
			return perm&0o002 != 0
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
<key>ProgramArguments</key><array><string>%s</string><string>--config</string><string>%s</string><string>storage</string><string>auto</string></array>
<key>StartCalendarInterval</key><dict><key>Hour</key><integer>%d</integer><key>Minute</key><integer>%d</integer></dict>
<key>WorkingDirectory</key><string>%s</string>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
<key>ProcessType</key><string>Background</string>
<key>LowPriorityIO</key><true/>
<key>StandardOutPath</key><string>%s/storage-auto.log</string><key>StandardErrorPath</key><string>%s/storage-auto.err.log</string>
</dict></plist>
`, Marker, xml(p.Binary), xml(p.Config), s.Schedule.Hour, s.Schedule.Minute, xml(p.Home), xml(logs), xml(logs))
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
	st.Active = st.Loaded && !bytes.Contains(out, []byte("state = not running")) && !bytes.Contains(out, []byte("active count = 0"))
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
	if !domainWritable(filepath.Join(p.Home, "Library", "LaunchAgents")) || !commandAvailable(l.run, "launchctl") {
		return errors.New("launchctl absent or user LaunchAgents domain is not writable")
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	own := domain + "/" + launchdLabel(a)
	switch op {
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
	case "enable":
		if e := requireDerivedInstalled(a); e != nil {
			return e
		}
		if previousAuthorityRequired(s) {
			if st := l.Observe(s, p, a); st.Incumbent.Enabled {
				return errors.New("previous authority is still enabled")
			}
		}
		if len(a) != 1 {
			return errors.New("derived artifact count")
		}
		_, e := l.run.Run("launchctl", "bootstrap", domain, a[0].Path)
		return e
	case "disable":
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
	case "cutover":
		if !previousAuthorityRequired(s) {
			return errors.New("unsupported operation")
		}
		if e := requireDerivedInstalled(a); e != nil {
			return e
		}
		if _, e := l.run.Run("launchctl", "bootout", s.PreviousAuthority.Unit); e != nil {
			if e := ignoreNotLoaded(e); e != nil {
				return e
			}
		}
		if _, e := l.run.Run("launchctl", "print", s.PreviousAuthority.Unit); e == nil {
			return errors.New("incumbent remained active")
		}
		if e := persistDisableIncumbent(s.PreviousAuthority.Path); e != nil {
			return e
		}
		return l.Apply("enable", s, p, a)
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
	service := fmt.Sprintf("# %s\n[Unit]\nDescription=hostctl storage scheduled one-shot\n[Service]\nType=oneshot\nWorkingDirectory=%s\nExecStart=%s --config %s storage auto\nNice=10\nIOSchedulingClass=idle\nStandardOutput=append:%s\nStandardError=append:%s\n", Marker, systemdQuote(p.Home), systemdQuote(p.Binary), systemdQuote(p.Config), systemdQuote(filepath.Join(logs, "storage-auto.log")), systemdQuote(filepath.Join(logs, "storage-auto.err.log")))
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
	_, e = s.run.Run("systemctl", "--user", "is-enabled", c.PreviousAuthority.Unit)
	st.Incumbent.Enabled = e == nil
	_, e = s.run.Run("systemctl", "--user", "is-active", c.PreviousAuthority.Unit)
	st.Incumbent.Active = e == nil
	st.Run = inspectRun(c, p, executionUnit(a), now)
	return st
}
func (s *systemd) Apply(op string, c config.Supervisor, p Paths, a []Artifact) error {
	if !domainWritable(filepath.Join(p.Home, ".config/systemd/user")) || !commandAvailable(s.run, "systemctl") {
		return errors.New("systemctl absent or systemd user domain is not writable")
	}
	switch op {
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
	case "enable":
		if e := requireDerivedInstalled(a); e != nil {
			return e
		}
		if previousAuthorityRequired(c) {
			if st := s.Observe(c, p, a); st.Incumbent.Enabled {
				return errors.New("previous authority is still enabled")
			}
		}
		_, e := s.run.Run("systemctl", "--user", "enable", "--now", systemdTimerName(a))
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
	case "cutover":
		if !previousAuthorityRequired(c) {
			return errors.New("unsupported operation")
		}
		if _, e := s.run.Run("systemctl", "--user", "disable", "--now", c.PreviousAuthority.Unit); e != nil {
			return e
		}
		if _, e := s.run.Run("systemctl", "--user", "is-active", c.PreviousAuthority.Unit); e == nil {
			return errors.New("incumbent remained active")
		}
		return s.Apply("enable", c, p, a)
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
func systemdQuote(v string) string { return `"` + strings.ReplaceAll(v, `"`, `\"`) + `"` }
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
	}
	return os.Rename(path+".hostctl-cutover-disabled", path)
}

func ignoreNotLoaded(err error) error {
	if err != nil && strings.Contains(err.Error(), "not loaded") {
		return nil
	}
	return err
}
func SortArtifacts(a []Artifact) { sort.Slice(a, func(i, j int) bool { return a[i].Name < a[j].Name }) }
