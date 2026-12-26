package recovery

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// PinPrefixes are the ref namespaces worktree removal pins HEAD under. Pin
// pruning never reads or deletes any other ref.
var PinPrefixes = []string{"refs/hostctl/reclaimed/", "refs/hostctl/recovered/", "refs/hostctl/recovered-reflog/"}

// maxPinDeletesPerBatch bounds one atomic update-ref transaction.
const maxPinDeletesPerBatch = 500

// PinPrune is what one repository's pin pass found and did.
type PinPrune struct {
	Class      string `json:"class,omitempty"`
	Repository string `json:"repository"`
	Pins       int    `json:"pins"`
	// Merged pins name a commit the remote's default branch contains.
	Merged int `json:"merged"`
	// Expired pins were created longer ago than the prescribed age.
	Expired int `json:"expired"`
	// Undated pins have no readable creation time; they are kept unless merged.
	Undated int    `json:"undated"`
	Pruned  int    `json:"pruned"`
	Default string `json:"default_ref,omitempty"`
	// DefaultCommit is the remote's live default-branch commit, read with
	// ls-remote at prune time.
	DefaultCommit string `json:"default_commit,omitempty"`
	Error         string `json:"error,omitempty"`
}

// PrunePins deletes redundant and expired recovery pins in one Git directory.
// A pin is redundant when the remote's default branch (refs/remotes/<remote>/HEAD)
// contains its commit: that branch keeps the commit reachable. With a positive
// maxAge, a pin whose reflog says it was created longer ago is expired. Each
// deletion is compare-and-swap on the commit read, applied in atomic batches;
// a pin that moved is left for the next run. dryRun counts without deleting.
func PrunePins(ctx context.Context, gitDir, remote string, maxAge time.Duration, now time.Time, dryRun bool) (PinPrune, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	result := PinPrune{Repository: gitDir}
	git := func(limit int, args ...string) ([]byte, error) {
		return boundedexec.RunWithOutputLimit(ctx, "", localOnlyEnv(), 2*time.Minute, limit, gittool.Path,
			gittool.ReadArgs(append([]string{"--git-dir", gitDir}, args...)...)...)
	}
	listArgs := append([]string{"for-each-ref", "--format=%(objectname) %(refname)"}, PinPrefixes...)
	listing, err := git(4<<20, listArgs...)
	if err != nil {
		return result, fmt.Errorf("pins could not be listed: %w", err)
	}
	pins := map[string]string{}
	var order []string
	for _, line := range strings.Split(strings.TrimSpace(string(listing)), "\n") {
		oid, ref, ok := strings.Cut(line, " ")
		if !ok || !isPin(ref) {
			continue
		}
		pins[ref] = oid
		order = append(order, ref)
	}
	result.Pins = len(order)
	if len(order) == 0 {
		return result, nil
	}
	prune := map[string]bool{}
	// Ask the remote, not the local tracking ref: after a force-push a stale
	// tracking ref can contain a commit the remote no longer has. The live
	// default-branch commit must already be present locally; otherwise the
	// merged rule is skipped this run.
	if tip, ref := liveDefaultTip(ctx, gitDir, remote); tip != "" {
		if _, err := git(4096, "cat-file", "-e", tip+"^{commit}"); err == nil {
			result.Default = ref
			result.DefaultCommit = tip
		}
	}
	if result.DefaultCommit != "" {
		mergedArgs := append([]string{"for-each-ref", "--merged", result.DefaultCommit, "--format=%(refname)"}, PinPrefixes...)
		merged, err := git(4<<20, mergedArgs...)
		if err != nil {
			return result, fmt.Errorf("pins merged into %s could not be listed: %w", result.Default, err)
		}
		for _, ref := range strings.Split(strings.TrimSpace(string(merged)), "\n") {
			if _, ok := pins[ref]; ok && !prune[ref] {
				prune[ref] = true
				result.Merged++
			}
		}
	}
	if maxAge > 0 {
		format, err := git(4096, "rev-parse", "--show-ref-format")
		if err != nil || strings.TrimSpace(string(format)) != "files" {
			// Only the files backend keeps a reflog this pass can read.
			result.Undated = len(order) - len(prune)
		} else {
			for _, ref := range order {
				if prune[ref] {
					continue
				}
				created, ok, err := pinCreated(filepath.Join(gitDir, "logs", filepath.FromSlash(ref)))
				if err != nil {
					return result, fmt.Errorf("pin %s reflog could not be read: %w", ref, err)
				}
				if !ok {
					result.Undated++
					continue
				}
				if now.Sub(created) > maxAge {
					prune[ref] = true
					result.Expired++
				}
			}
		}
	}
	if dryRun {
		return result, nil
	}
	var batch bytes.Buffer
	pending := 0
	flush := func() error {
		if pending == 0 {
			return nil
		}
		out, err := boundedexec.RunWithInput(ctx, "", localOnlyEnv(), 2*time.Minute, 64<<10, bytes.NewReader(batch.Bytes()), gittool.Path,
			gittool.ReadArgs("--git-dir", gitDir, "update-ref", "--stdin")...)
		if err != nil {
			return fmt.Errorf("pin deletion batch refused: %w %s", err, strings.TrimSpace(string(out)))
		}
		result.Pruned += pending
		batch.Reset()
		pending = 0
		return nil
	}
	for _, ref := range order {
		if !prune[ref] {
			continue
		}
		fmt.Fprintf(&batch, "delete %s %s\n", ref, pins[ref])
		pending++
		if pending == maxPinDeletesPerBatch {
			if err := flush(); err != nil {
				return result, err
			}
		}
	}
	return result, flush()
}

// liveDefaultTip reads the remote's advertised HEAD symref and commit. Any
// failure or ambiguity returns empty strings, which disables the merged rule.
func liveDefaultTip(ctx context.Context, gitDir, remote string) (commit, ref string) {
	out, err := boundedexec.RunWithOutputLimit(ctx, "", noninteractiveRemoteEnv(), time.Minute, 64<<10, gittool.Path,
		gittool.ReadArgs("--git-dir", gitDir, "ls-remote", "--symref", remote, "HEAD")...)
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		switch {
		case len(fields) == 3 && fields[0] == "ref:" && fields[2] == "HEAD":
			ref = fields[1]
		case len(fields) == 2 && fields[1] == "HEAD" && commit == "":
			commit = fields[0]
		}
	}
	if ref == "" || !isHexOID(commit) {
		return "", ""
	}
	return commit, ref
}

func isHexOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// localOnlyEnv forbids a partial clone from fetching a missing object, so
// "present locally" means present, and every pin read stays on this host.
func localOnlyEnv() []string {
	return append(gittool.ReadEnv(), "GIT_NO_LAZY_FETCH=1")
}

// noninteractiveRemoteEnv lets ls-remote use stored credentials but never
// ask for one: no terminal prompt, askpass program, credential-manager UI or
// interactive SSH.
func noninteractiveRemoteEnv() []string {
	return append(localOnlyEnv(),
		"GIT_ASKPASS=/usr/bin/false", "SSH_ASKPASS=/usr/bin/false", "SSH_ASKPASS_REQUIRE=never",
		"GCM_INTERACTIVE=never", "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
}

func isPin(ref string) bool {
	for _, prefix := range PinPrefixes {
		if strings.HasPrefix(ref, prefix) && len(ref) > len(prefix) {
			return true
		}
	}
	return false
}

// pinCreated reads the timestamp of a reflog's first (creation) entry:
// "<old> <new> <ident> <unix-seconds> <tz>\t<message>". ok is false when the
// reflog is absent or empty, or its first entry carries no timestamp.
func pinCreated(path string) (time.Time, bool, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ENOENT) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return time.Time{}, false, err
	} else if !info.Mode().IsRegular() {
		return time.Time{}, false, fmt.Errorf("pin reflog %s is not a regular file", path)
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 4096), 1<<20)
	if !scanner.Scan() {
		return time.Time{}, false, scanner.Err()
	}
	head, _, _ := strings.Cut(scanner.Text(), "\t")
	fields := strings.Fields(head)
	if len(fields) < 2 {
		return time.Time{}, false, nil
	}
	seconds, err := strconv.ParseInt(fields[len(fields)-2], 10, 64)
	if err != nil {
		return time.Time{}, false, nil
	}
	return time.Unix(seconds, 0), true, nil
}
