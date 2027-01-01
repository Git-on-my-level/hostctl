package procclaims

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
)

// Observed is one live process and every absolute path it was seen to use:
// its working directory, its root when chrooted, and the explicit build
// destinations the apply-time check also recognises. Paths are clean and
// deduplicated; a build path appears both as written and resolved.
type Observed struct {
	PID   int      `json:"pid"`
	Paths []string `json:"paths"`
}

// Observation is one complete pass over the process table. A pass that could
// not be completed is an error, never an Observation with fewer processes.
type Observation struct {
	Processes []Observed `json:"processes"`
	// Listed counts every process entry the table reported.
	Listed int `json:"listed"`
	// Inspected counts processes whose paths were fully read.
	Inspected int `json:"inspected"`
	// Exited counts processes that disappeared between listing and reading.
	Exited int `json:"exited"`
	// NotVisible counts processes whose working directory the kernel does
	// not permit this caller to read: another user's, and on Linux the
	// caller's own when they are non-dumpable or hold a capability the caller
	// lacks. They are outside what the observer can claim, not evidence of
	// absence.
	NotVisible int `json:"not_visible"`
}

// errOtherUser marks a process an unprivileged caller is not permitted to
// read. It is the only read failure an observation may skip.
var errOtherUser = errors.New("process is not readable by this user")

func (p process) observedPaths() ([]string, error) {
	if !filepath.IsAbs(p.cwd) {
		return nil, errors.New("process working directory is not absolute")
	}
	seen := map[string]bool{}
	var out []string
	add := func(path string) {
		if !filepath.IsAbs(path) {
			return
		}
		path = filepath.Clean(path)
		if !seen[path] {
			seen[path] = true
			out = append(out, path)
		}
	}
	add(p.cwd)
	add(strings.TrimSuffix(p.cwd, " (deleted)"))
	if p.root != "" && p.root != "/" {
		add(strings.TrimSuffix(p.root, " (deleted)"))
	}
	for _, value := range p.buildPaths() {
		add(value)
		resolved, err := resolvePath(value)
		if err != nil {
			return nil, errors.New("explicit build path could not be resolved")
		}
		add(resolved)
	}
	if p.envRedacted && len(p.argv) > 0 && cargoTool(filepath.Base(p.argv[0])) {
		return nil, errors.New("Cargo process environment is redacted")
	}
	sort.Strings(out)
	return out, nil
}

// ObserveProcFS reads every process under procRoot (normally /proc). euid is
// the caller's effective uid; root must be able to read every process.
//
// Fail-closed: a listing error, an unreadable own-user process, or a context
// deadline aborts the whole observation. A process that vanished mid-read is
// skipped only after its directory is confirmed gone or it is a zombie.
func ObserveProcFS(ctx context.Context, procRoot string, euid int) (Observation, error) {
	obs := Observation{Processes: []Observed{}}
	dir, err := os.Open(procRoot)
	if err != nil {
		return obs, fmt.Errorf("could not list %s: %w", procRoot, err)
	}
	entries, err := dir.ReadDir(boundedfs.MaxEntries + 1)
	_ = dir.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return obs, fmt.Errorf("could not list %s: %w", procRoot, err)
	}
	if len(entries) > boundedfs.MaxEntries {
		return obs, errors.New("process list exceeds the read limit")
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return obs, err
		}
		pid, convErr := strconv.Atoi(entry.Name())
		if convErr != nil || pid <= 0 || !entry.IsDir() {
			continue
		}
		obs.Listed++
		pidDir := filepath.Join(procRoot, entry.Name())
		observed, err := observeProcFSPID(ctx, pidDir, euid)
		switch {
		case err == nil:
			obs.Inspected++
			observed.PID = pid
			obs.Processes = append(obs.Processes, observed)
		case errors.Is(err, errVanished):
			obs.Exited++
		case errors.Is(err, errOtherUser):
			obs.NotVisible++
		default:
			return obs, metadataError(pid, err)
		}
	}
	return obs, ctx.Err()
}

var errVanished = errors.New("process exited")

// exitSettle bounds how long a process whose metadata read as absent may take
// to finish exiting. It releases its memory before it becomes a zombie, so a
// read in that gap fails while its state still looks live. After the bound the
// process is unreadable, not exited.
const (
	exitSettle     = 500 * time.Millisecond
	exitSettlePoll = 5 * time.Millisecond
)

func observeProcFSPID(ctx context.Context, pidDir string, euid int) (Observed, error) {
	classify := func(err error) error {
		// The kernel denies an unprivileged caller another user's process,
		// and also its own when that process is non-dumpable or holds a
		// capability the caller lacks: on a systemd host every account has
		// two such, `systemd --user` and `(sd-pam)`. A privileged caller is
		// permitted to read everything, so for it a denial is a fault.
		if errors.Is(err, fs.ErrPermission) && euid != 0 {
			return errOtherUser
		}
		for deadline := time.Now().Add(exitSettle); ; {
			if gone, verifyErr := procFSGone(pidDir); verifyErr != nil {
				return verifyErr
			} else if gone {
				return errVanished
			}
			if !processAbsent(err) || !time.Now().Before(deadline) {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(exitSettlePoll):
			}
		}
	}
	cwd, err := os.Readlink(filepath.Join(pidDir, "cwd"))
	if err != nil {
		return Observed{}, classify(err)
	}
	root, err := os.Readlink(filepath.Join(pidDir, "root"))
	if err != nil {
		return Observed{}, classify(err)
	}
	args, err := readMetadata(filepath.Join(pidDir, "cmdline"))
	if err != nil {
		return Observed{}, classify(err)
	}
	argv, err := splitMetadata(args)
	if err != nil {
		return Observed{}, err
	}
	rawEnv, err := readMetadata(filepath.Join(pidDir, "environ"))
	if err != nil && len(argv) == 0 && processAbsent(err) {
		// Newer kernels answer ESRCH for a kernel thread's environ, where
		// older ones return an empty one. Both mean it has none.
		if stat, statErr := readMetadata(filepath.Join(pidDir, "stat")); statErr == nil && KernelThread(stat) {
			rawEnv, err = nil, nil
		}
	}
	if err != nil {
		return Observed{}, classify(err)
	}
	env, err := cargoEnv(rawEnv)
	if err != nil {
		return Observed{}, err
	}
	// Kernel threads have no argv and no environment; that is not redaction.
	p := process{cwd: cwd, root: root, argv: argv, env: env}
	paths, err := p.observedPaths()
	if err != nil {
		return Observed{}, err
	}
	return Observed{Paths: paths}, nil
}

// procFSGone reports whether the process no longer exists or is a zombie,
// whose links read as absent although its directory remains.
func procFSGone(pidDir string) (bool, error) {
	stat, err := readMetadata(filepath.Join(pidDir, "stat"))
	if processAbsent(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	// The state follows the parenthesised command name, which may itself
	// contain spaces and parentheses.
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 || end+2 >= len(stat) {
		return false, errors.New("process stat record is malformed")
	}
	state := stat[end+2]
	if state != 'Z' && state != 'X' {
		return false, nil
	}
	taskDir, err := os.Open(filepath.Join(pidDir, "task"))
	if processAbsent(err) {
		// On Linux a vanished task dir means the process finished exiting;
		// synthetic proc fixtures without task/ also fall through here.
		return true, nil
	}
	if err != nil {
		return false, err
	}
	tasks, readErr := taskDir.ReadDir(2)
	_ = taskDir.Close()
	if processAbsent(readErr) {
		return true, nil
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return false, readErr
	}
	// A zombie leader with surviving sibling threads still shares its descriptors.
	return len(tasks) == 1 && tasks[0].Name() == filepath.Base(pidDir), nil
}
