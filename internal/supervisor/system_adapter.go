package supervisor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

const maxSystemArtifactBytes = 1024 * 1024

const systemctlShowProperties = "LoadState,ActiveState,SubState,UnitFileState,Result"

var errAdminInstallUnavailable = errors.New("administrative installation is unavailable")

// systemAdapter observes boot-persistent system units for a caller-resolved
// account. It never looks up accounts, never uses --user or gui domains, and
// refuses every Apply operation in this integration phase.
type systemAdapter struct {
	goos  string
	run   Runner
	owner SystemOwner
	files artifactInspector
}

type artifactInspector interface {
	inspect(path string) (artifactView, error)
}

type artifactView struct {
	mode os.FileMode
	uid  uint32
	body []byte
}

type osArtifactInspector struct{}

func (osArtifactInspector) inspect(path string) (artifactView, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return artifactView{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return artifactView{}, errors.New("lstat identity unavailable")
	}
	view := artifactView{mode: info.Mode(), uid: stat.Uid}
	if !info.Mode().IsRegular() {
		return view, nil
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return artifactView{}, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return artifactView{}, errors.New("system artifact identity changed during observation")
	}
	if !opened.Mode().IsRegular() {
		return artifactView{}, errors.New("opened system artifact is not a regular file")
	}
	openedStat, ok := opened.Sys().(*syscall.Stat_t)
	if !ok {
		return artifactView{}, errors.New("opened system artifact ownership unavailable")
	}
	view.mode, view.uid = opened.Mode(), openedStat.Uid
	body, err := io.ReadAll(io.LimitReader(f, maxSystemArtifactBytes+1))
	if err != nil {
		return artifactView{}, err
	}
	if len(body) > maxSystemArtifactBytes {
		return artifactView{}, errors.New("system artifact exceeds observation limit")
	}
	view.body = body
	return view, nil
}

func NewSystem(goos string, runner Runner, owner SystemOwner) Adapter {
	if runner == nil {
		runner = OSRunner{}
	}
	return &systemAdapter{goos: goos, run: runner, owner: owner}
}

func (s *systemAdapter) ID() string {
	switch s.goos {
	case "darwin":
		return "supervisor/launchd-system"
	case "linux":
		return "supervisor/systemd-system"
	default:
		return "unavailable"
	}
}

func (s *systemAdapter) Derive(spec config.Supervisor, paths Paths) ([]Artifact, error) {
	return DeriveSystemStorage(s.goos, spec, paths, s.owner)
}

func (s *systemAdapter) DeriveConfigSource(paths Paths) ([]Artifact, error) {
	return DeriveSystemConfigSource(s.goos, paths, s.owner)
}

func (s *systemAdapter) Observe(spec config.Supervisor, paths Paths, artifacts []Artifact) State {
	return s.ObserveAt(spec, paths, artifacts, time.Now())
}

func (s *systemAdapter) ObserveAt(spec config.Supervisor, paths Paths, artifacts []Artifact, now time.Time) State {
	st := State{Adapter: s.ID(), Writable: domainWritable(s.unitDir()), WillSurviveReboot: false, Drift: []Drift{}}
	matched, reason := s.matchDerived(spec, paths, artifacts)
	unit := ""
	if matched {
		unit = executionUnit(artifacts)
	}
	sourceArtifacts, sourceErr := DeriveSystemConfigSource(s.goos, paths, s.owner)
	if matched && sourceErr == nil && artifactsIdentityEqual(artifacts, sourceArtifacts) {
		st.Run = neverInspectedRun(spec, "", "config-source execution uses its separate receipt; storage execution is not inspected for this unit")
	} else {
		st.Run = inspectRun(spec, paths, unit, now)
	}
	st.Run.Unit = unit
	if !matched {
		st.Evidence = reason
		return st
	}
	if s.goos != "darwin" && s.goos != "linux" {
		st.Evidence = fmt.Sprintf("no supported system supervisor on %s", s.goos)
		return st
	}
	installed, readable, drift := s.observeFiles(artifacts)
	st.Drift = drift
	st.Installed = installed
	if !readable {
		s.observeNative(&st, artifacts)
		st.Available = false
		if st.Evidence == "" {
			st.Evidence = "system unit file could not be observed"
		} else {
			st.Evidence = "system unit file could not be observed; " + st.Evidence
		}
		s.noteReceiptIsNotScheduling(&st)
		return st
	}
	s.observeNative(&st, artifacts)
	s.noteReceiptIsNotScheduling(&st)
	if st.Evidence == "" {
		st.Evidence = s.baseEvidence()
	}
	return st
}

func (s *systemAdapter) Apply(string, config.Supervisor, Paths, []Artifact) error {
	return errAdminInstallUnavailable
}

func (s *systemAdapter) unitDir() string {
	if s.goos == "linux" {
		return linuxSystemUnitDir
	}
	return darwinSystemUnitDir
}

func (s *systemAdapter) inspector() artifactInspector {
	if s.files != nil {
		return s.files
	}
	return osArtifactInspector{}
}

func (s *systemAdapter) matchDerived(spec config.Supervisor, paths Paths, artifacts []Artifact) (bool, string) {
	if paths.Home != s.owner.Home {
		return false, "system owner home does not match supervisor paths"
	}
	storage, err := DeriveSystemStorage(s.goos, spec, paths, s.owner)
	if err == nil && artifactsIdentityEqual(artifacts, storage) {
		return true, ""
	}
	judge, err := DeriveSystemStorage(s.goos, judgmentSpec(spec), paths, s.owner)
	if err == nil && artifactsIdentityEqual(artifacts, judgmentArtifacts(judge)) {
		return true, ""
	}
	// The claims publisher unit is derived from its own claims spec, which
	// the composing adapter passes here unchanged.
	if claims, err := DeriveSystemStorage(s.goos, spec, paths, s.owner); err == nil && artifactsIdentityEqual(artifacts, claimsArtifacts(claims)) {
		return true, ""
	}
	source, err := DeriveSystemConfigSource(s.goos, paths, s.owner)
	if err == nil && artifactsIdentityEqual(artifacts, source) {
		return true, ""
	}
	return false, "supplied artifacts do not match derived system storage or config-source units"
}

func artifactsIdentityEqual(got, want []Artifact) bool {
	if len(got) != len(want) {
		return false
	}
	index := make(map[string]Artifact, len(want))
	for _, a := range want {
		if _, exists := index[a.Name]; exists {
			return false
		}
		index[a.Name] = a
	}
	for _, a := range got {
		expected, ok := index[a.Name]
		if !ok || expected.Path != a.Path || expected.Content != a.Content {
			return false
		}
		delete(index, a.Name)
	}
	return len(index) == 0
}

func (s *systemAdapter) observeFiles(artifacts []Artifact) (installed, readable bool, drift []Drift) {
	readable = true
	drift = []Drift{}
	installed = len(artifacts) > 0
	for _, a := range artifacts {
		view, err := s.inspector().inspect(a.Path)
		switch {
		case err == nil:
		case errors.Is(err, os.ErrNotExist):
			installed = false
			drift = append(drift, Drift{a.Name, "exists", "true", "false"})
			continue
		default:
			readable = false
			installed = false
			drift = append(drift, Drift{a.Name, "readable", "true", err.Error()})
			continue
		}
		if !view.mode.IsRegular() {
			installed = false
			actual := view.mode.String()
			if view.mode&os.ModeSymlink != 0 {
				actual = "symlink"
			}
			drift = append(drift, Drift{a.Name, "type", "regular", actual})
			continue
		}
		if view.mode != 0o644 {
			installed = false
			drift = append(drift, Drift{a.Name, "mode", "0644", fmt.Sprintf("%04o", view.mode.Perm())})
		}
		if view.uid != 0 {
			installed = false
			drift = append(drift, Drift{a.Name, "owner", "0", fmt.Sprint(view.uid)})
		}
		if string(view.body) != a.Content {
			installed = false
			drift = append(drift, Drift{a.Name, "content", Digest([]Artifact{a}), "different"})
		}
	}
	if !readable {
		installed = false
	}
	return installed && readable, readable, drift
}

func (s *systemAdapter) observeNative(st *State, artifacts []Artifact) {
	switch s.goos {
	case "darwin":
		s.observeDarwin(st, artifacts)
	case "linux":
		s.observeLinux(st, artifacts)
	}
}

// shallowestLaunchdState returns the least-indented "state = " value.
// launchctl print nests calendar-interval state under the job. Two values at
// that same indent are ambiguous. found is false when no line matched.
func shallowestLaunchdState(out string) (value string, ambiguous, found bool) {
	minIndent := -1
	var values []string
	for _, line := range strings.Split(out, "\n") {
		raw := strings.TrimRight(line, "\r")
		indent := 0
		for indent < len(raw) && raw[indent] == '\t' {
			indent++
		}
		rest := raw[indent:]
		got, ok := strings.CutPrefix(rest, "state = ")
		if !ok {
			continue
		}
		got = strings.TrimSpace(got)
		if minIndent < 0 || indent < minIndent {
			minIndent = indent
			values = []string{got}
			continue
		}
		if indent == minIndent {
			values = append(values, got)
		}
	}
	switch len(values) {
	case 0:
		return "", false, false
	case 1:
		return values[0], false, true
	default:
		return "", true, true
	}
}

func (s *systemAdapter) observeDarwin(st *State, artifacts []Artifact) {
	if !commandAvailable(s.run, "launchctl") {
		st.Available = false
		st.Evidence = "launchctl absent"
		return
	}
	label := launchdLabel(artifacts)
	target := "system/" + label
	out, err := s.run.Run("launchctl", "print", target)
	if nativeAbsence(err) {
		st.Available = true
		st.Loaded = false
		st.Active = false
		st.Evidence = target + " is not loaded; administrative installation is unavailable; file presence does not establish reboot persistence"
		return
	}
	if err != nil {
		st.Available = false
		st.Loaded = false
		st.Active = false
		st.Evidence = target + " derived unit state could not be observed: " + nativeFailureReason(err)
		return
	}
	st.Available = true
	st.Loaded = true
	// Only recognized native states establish activity. Unknown text is not a
	// successful observation merely because launchctl itself exited zero.
	// Nested calendar-interval "state = active" lines are not a second job state.
	nativeState, ambiguous, found := shallowestLaunchdState(string(out))
	if ambiguous || !found {
		st.Available = false
		if ambiguous {
			st.Evidence = target + " reported ambiguous native execution state"
		} else {
			st.Evidence = target + " did not report recognized native execution state"
		}
		return
	}
	switch nativeState {
	case "running":
		st.Active = true
	case "not running", "waiting":
		st.Active = false
	default:
		st.Available, st.Active = false, false
		st.Evidence = target + " did not report recognized native execution state"
		return
	}
	for _, line := range strings.Split(string(out), "\n") {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), "last exit code = "); found {
			value = strings.TrimSpace(value)
			if value == "(never exited)" {
				continue
			}
			codeText, _, _ := strings.Cut(value, ": ")
			code, err := strconv.Atoi(codeText)
			if err != nil {
				st.Available = false
				st.Evidence = target + " reported an unreadable last exit code"
				return
			}
			if code != 0 {
				st.Drift = append(st.Drift, Drift{label, "last_exit_code", "0", codeText})
			}
		}
	}
	st.Evidence = target + " is loaded; administrative installation is unavailable; current load does not establish reboot persistence"
}

func (s *systemAdapter) observeLinux(st *State, artifacts []Artifact) {
	if !commandAvailable(s.run, "systemctl") {
		st.Available = false
		st.Evidence = "systemctl absent"
		return
	}
	timerName := systemdTimerName(artifacts)
	serviceName := systemdServiceName(artifacts)
	timer, timerErr := s.systemctlShow(timerName)
	service, serviceErr := s.systemctlShow(serviceName)
	if timerErr != nil {
		st.Available = false
		st.Loaded = false
		st.Active = false
		st.Evidence = "systemd system manager query for " + timerName + " failed: " + nativeFailureReason(timerErr)
		return
	}
	if serviceErr != nil {
		st.Available = false
		st.Loaded = false
		st.Active = false
		st.Evidence = "systemd system manager query for " + serviceName + " failed: " + nativeFailureReason(serviceErr)
		return
	}
	timerLoad := timer["LoadState"]
	serviceLoad := service["LoadState"]
	if timerLoad == "not-found" && serviceLoad == "not-found" {
		st.Available = true
		st.Loaded = false
		st.Active = false
		st.Evidence = timerName + " is not loaded; administrative installation is unavailable; file presence does not establish reboot persistence"
		return
	}
	if timerLoad != "loaded" || serviceLoad != "loaded" {
		st.Available = false
		st.Loaded = false
		st.Active = false
		st.Evidence = "systemd system timer and service observations disagree or omitted load state; administrative installation is unavailable"
		return
	}
	for _, observed := range []map[string]string{timer, service} {
		switch observed["ActiveState"] {
		case "active", "inactive", "failed", "activating", "deactivating", "reloading":
		default:
			st.Available, st.Loaded, st.Active = false, false, false
			st.Evidence = "systemd returned an unrecognized active state"
			return
		}
	}
	enabled := timer["UnitFileState"] == "enabled"
	timerActive := timer["ActiveState"] == "active"
	st.Available = true
	st.Active = service["ActiveState"] == "active" || service["ActiveState"] == "activating"
	serviceHealthy := service["ActiveState"] != "failed" && service["Result"] == "success"
	st.Loaded = enabled && timerActive
	if !serviceHealthy {
		st.Drift = append(st.Drift, Drift{serviceName, "last_result", "success", service["Result"]})
	}
	switch {
	case !serviceHealthy:
		st.Evidence = serviceName + " has failed or unavailable execution state; a historical receipt does not establish current health"
	case !enabled:
		st.Evidence = timerName + " is disabled; a historical hostctl receipt does not establish current system scheduling; administrative installation is unavailable"
	case !timerActive:
		st.Evidence = timerName + " is inactive; a historical hostctl receipt does not establish current system scheduling; administrative installation is unavailable"
	default:
		st.Evidence = timerName + " is enabled and active; administrative installation is unavailable; enablement was not proven to survive reboot"
	}
}

func (s *systemAdapter) systemctlShow(unit string) (map[string]string, error) {
	out, err := s.run.Run("systemctl", "show", unit, "--property="+systemctlShowProperties, "--no-pager")
	if err != nil {
		return nil, err
	}
	return parseSystemctlShow(out)
}

func parseSystemctlShow(out []byte) (map[string]string, error) {
	if len(out) == 0 || bytes.IndexByte(out, 0) >= 0 {
		return nil, errors.New("empty systemctl show")
	}
	fields := map[string]string{}
	for _, line := range strings.Split(strings.Trim(string(out), "\n"), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, errors.New("malformed systemctl show")
		}
		if _, duplicate := fields[key]; duplicate {
			return nil, errors.New("duplicate systemctl show field")
		}
		fields[key] = value
	}
	for _, key := range strings.Split(systemctlShowProperties, ",") {
		if _, ok := fields[key]; !ok {
			return nil, fmt.Errorf("systemctl show omitted %s", key)
		}
	}
	return fields, nil
}

func (s *systemAdapter) baseEvidence() string {
	return "system domain; administrative installation is unavailable; file presence does not establish reboot persistence"
}

func (s *systemAdapter) noteReceiptIsNotScheduling(st *State) {
	if st.Loaded {
		return
	}
	switch st.Run.Status {
	case "healthy", "partial", "stale", "no_progress", "failed", "unfinished":
		st.Run.Constraints = append(st.Run.Constraints, "historical hostctl receipt does not establish current system scheduling")
	}
}

func nativeAbsence(err error) bool {
	var nativeExit interface{ ExitCode() int }
	return errors.As(err, &nativeExit) && nativeExit.ExitCode() == 113
}

func nativeFailureReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, os.ErrPermission) {
		return "permission denied"
	}
	return err.Error()
}
