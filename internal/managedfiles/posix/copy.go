package posix

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/Git-on-my-level/hostctl/internal/managedfiles"
	managedconfig "github.com/Git-on-my-level/hostctl/internal/managedfiles/config"
)

// pinnedDir is one ancestor of a copy target, held open after it was checked
// so that the next component is resolved relative to the inode that passed.
type pinnedDir struct {
	path     string
	fd       int
	dev, ino uint64
}

type chainResult struct {
	dirs   []pinnedDir
	state  string // safe, unsafe or missing
	path   string // first unsafe or missing ancestor
	reason string // why that ancestor is unsafe
	// pinned is false when the walk could not descend to the target's parent
	// (a missing, symlinked or non-directory ancestor).
	pinned bool
}

func (c chainResult) close() {
	for _, dir := range c.dirs {
		_ = unix.Close(dir.fd)
	}
}

// inspectCopy compares a root-owned copy target with the prescription: a
// regular file owned by root, with the exact mode, no ACL entry granting a
// non-root principal write-class rights, the reviewed source bytes, and
// ancestors that no unprivileged principal can rewrite. It only reads; a
// drifted copy is the privileged install authority's to repair.
//
// Every ancestor is opened with O_NOFOLLOW relative to the previous checked
// directory, and the target is examined relative to its pinned parent, so a
// rename during the walk cannot redirect the observation. After hashing, every
// ancestor path and the target path are lstat'ed again and must still name the
// inodes that were checked; otherwise the observation is indeterminate. What
// remains is the point-in-time window after the observation returns.
func (a *Adapter) inspectCopy(observation managedfiles.Observation, reference managedconfig.Reference) managedfiles.Observation {
	target := reference.Target
	copyObservation := &managedfiles.CopyObservation{ExpectedOwner: target.Owner, ExpectedMode: target.Mode, ContentState: "not_read", ACLState: "not_read", ParentChain: "not_checked", Mismatches: []string{}, InstallAuthority: "privileged_external"}
	observation.Copy = copyObservation
	chain, reason := a.walkParents(filepath.Dir(target.Path))
	defer chain.close()
	if reason != "" {
		return indeterminate(observation, reason)
	}
	copyObservation.ParentChain = chain.state
	if chain.path != "" {
		path := chain.path
		copyObservation.UnsafeParent = &path
	}
	if chain.reason != "" {
		why := chain.reason
		copyObservation.UnsafeReason = &why
	}
	if chain.state == "unsafe" {
		copyObservation.Mismatches = append(copyObservation.Mismatches, "parent")
	}
	if chain.state == "missing" {
		observation.State = "absent"
		return observation
	}
	if !chain.pinned {
		// A symlinked or non-directory ancestor: the target cannot be resolved
		// through checked directories, so it is not inspected at all.
		observation.State = copyState(copyObservation)
		return observation
	}
	parent := chain.dirs[len(chain.dirs)-1]
	name := filepath.Base(target.Path)
	var stat unix.Stat_t
	if err := unix.Fstatat(parent.fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			observation.State = "absent"
			return observation
		}
		return indeterminate(observation, "target_lstat_failed")
	}
	kind := statType(uint32(stat.Mode))
	uid := stat.Uid
	mode := fmt.Sprintf("%04o", uint32(stat.Mode)&0o7777)
	copyObservation.ObservedType, copyObservation.ObservedOwnerUID, copyObservation.ObservedMode = &kind, &uid, &mode
	if kind != "regular_file" {
		copyObservation.Mismatches = append(copyObservation.Mismatches, "type")
		observation.State = copyState(copyObservation)
		return observation
	}
	if uid != a.RootUID {
		copyObservation.Mismatches = append(copyObservation.Mismatches, "owner")
	}
	aclState, err := aclAt(parent.fd, name)
	if err != nil {
		return indeterminate(observation, "target_acl_unreadable")
	}
	copyObservation.ACLState = aclState
	if aclState == "unsafe_grant" {
		copyObservation.Mismatches = append(copyObservation.Mismatches, "acl")
	}
	if uint32(stat.Mode)&0o7777 != target.PermissionBits() {
		copyObservation.Mismatches = append(copyObservation.Mismatches, "mode")
	}
	size := stat.Size
	copyObservation.ObservedBytes = &size
	if size > reference.Source.MaxBytes {
		copyObservation.ContentState = "differs"
	} else {
		digest, state, reason := readCopyAt(parent.fd, name, stat, reference.Source.MaxBytes)
		if reason != "" {
			return indeterminate(observation, reason)
		}
		copyObservation.ContentState = state
		if digest != "" {
			copyObservation.ObservedDigest = &digest
			if digest == reference.Source.SHA256 {
				copyObservation.ContentState = "match"
			} else {
				copyObservation.ContentState = "differs"
			}
		}
	}
	if copyObservation.ContentState == "differs" {
		copyObservation.Mismatches = append(copyObservation.Mismatches, "content")
	}
	if reason := recheckPaths(chain.dirs, target.Path, stat); reason != "" {
		return indeterminate(observation, reason)
	}
	observation.State = copyState(copyObservation)
	if observation.State == "current" && copyObservation.ContentState != "match" {
		return indeterminate(observation, "target_unreadable")
	}
	return observation
}

// walkParents opens every ancestor from the filesystem root to dir. Each must
// be a real directory owned by root (or by the expected owner), writable by
// neither group nor world, and carry no ACL entry granting a non-root principal
// write-class rights. The first unsafe ancestor is recorded and the walk goes
// on through real directories, so the target can still be described. A
// non-empty reason means the chain could not be classified at all.
func (a *Adapter) walkParents(dir string) (chainResult, string) {
	result := chainResult{state: "safe"}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return result, "target_parent_open_failed"
	}
	if reason := a.pin(&result, "/", fd); reason != "" {
		return result, reason
	}
	current := "/"
	for _, component := range strings.Split(strings.TrimPrefix(dir, "/"), "/") {
		if component == "" {
			continue
		}
		parent := result.dirs[len(result.dirs)-1]
		current = filepath.Join(current, component)
		next, err := unix.Openat(parent.fd, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			var stat unix.Stat_t
			switch statErr := unix.Fstatat(parent.fd, component, &stat, unix.AT_SYMLINK_NOFOLLOW); {
			case errors.Is(statErr, unix.ENOENT):
				if result.state == "safe" {
					result.state, result.path = "missing", current
				}
				return result, ""
			case statErr != nil:
				return result, "target_parent_lstat_failed"
			case stat.Mode&unix.S_IFMT == unix.S_IFLNK:
				result.markUnsafe(current, "symlink")
				return result, ""
			case stat.Mode&unix.S_IFMT != unix.S_IFDIR:
				result.markUnsafe(current, "not_directory")
				return result, ""
			default:
				return result, "target_parent_open_failed"
			}
		}
		if reason := a.pin(&result, current, next); reason != "" {
			return result, reason
		}
	}
	result.pinned = true
	return result, ""
}

// pin records an opened ancestor and checks its owner, mode bits and ACL.
func (a *Adapter) pin(result *chainResult, path string, fd int) string {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = unix.Close(fd)
		return "target_parent_lstat_failed"
	}
	result.dirs = append(result.dirs, pinnedDir{path: path, fd: fd, dev: uint64(stat.Dev), ino: uint64(stat.Ino)})
	switch {
	case stat.Mode&unix.S_IFMT != unix.S_IFDIR:
		result.markUnsafe(path, "not_directory")
	case stat.Uid != 0 && stat.Uid != a.RootUID:
		result.markUnsafe(path, "owner")
	case uint32(stat.Mode)&0o022 != 0:
		result.markUnsafe(path, "group_or_world_write")
	}
	aclState, err := aclFd(fd)
	if err != nil {
		return "target_parent_acl_unreadable"
	}
	if aclState == "unsafe_grant" {
		result.markUnsafe(path, "acl")
	}
	return ""
}

func (c *chainResult) markUnsafe(path, reason string) {
	if c.state == "unsafe" {
		return
	}
	c.state, c.path, c.reason = "unsafe", path, reason
}

// readCopyAt hashes a target that fstatat reported as a regular file. The open
// is relative to the pinned parent, refuses a final-component symlink, cannot
// block on a FIFO swapped in afterwards, and must reach the inode fstatat saw.
// Permission denial is unreadable content, never a match or a drift.
func readCopyAt(parentFD int, name string, initial unix.Stat_t, maxBytes int64) (digest, state, reason string) {
	fd, err := unix.Openat(parentFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
			return "", "unreadable", ""
		}
		return "", "", "target_open_failed"
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil || opened.Dev != initial.Dev || opened.Ino != initial.Ino || opened.Mode&unix.S_IFMT != unix.S_IFREG {
		return "", "", "target_identity_raced_before_read"
	}
	hash := sha256.New()
	written, err := io.Copy(hash, io.LimitReader(file, maxBytes+1))
	if err != nil {
		return "", "", "target_read_failed"
	}
	var after unix.Stat_t
	if err := unix.Fstat(fd, &after); err != nil || after.Dev != opened.Dev || after.Ino != opened.Ino || after.Size != written {
		return "", "", "target_identity_raced_after_read"
	}
	if written > maxBytes {
		return "", "differs", ""
	}
	return fmt.Sprintf("sha256:%x", hash.Sum(nil)), "", ""
}

// recheckPaths proves that, at the end of the observation, the path names
// still resolve to the inodes that were checked. A rename or replacement of
// any ancestor or of the target during the observation is indeterminate.
func recheckPaths(dirs []pinnedDir, targetPath string, target unix.Stat_t) string {
	var stat unix.Stat_t
	for _, dir := range dirs {
		if err := unix.Lstat(dir.path, &stat); err != nil || uint64(stat.Dev) != dir.dev || uint64(stat.Ino) != dir.ino {
			return "target_parent_raced"
		}
	}
	if err := unix.Lstat(targetPath, &stat); err != nil || stat.Dev != target.Dev || stat.Ino != target.Ino {
		return "target_identity_raced_after_read"
	}
	return ""
}

// copyState picks one state by severity; Mismatches still lists every drift.
func copyState(observation *managedfiles.CopyObservation) string {
	for _, pair := range [][2]string{{"type", "collision"}, {"owner", "wrong_owner"}, {"acl", "unsafe_acl"}, {"parent", "unsafe_parent"}, {"mode", "wrong_mode"}, {"content", "stale_copy"}} {
		for _, mismatch := range observation.Mismatches {
			if mismatch == pair[0] {
				return pair[1]
			}
		}
	}
	return "current"
}

func statType(mode uint32) string {
	switch mode & unix.S_IFMT {
	case unix.S_IFLNK:
		return "symlink"
	case unix.S_IFREG:
		return "regular_file"
	case unix.S_IFDIR:
		return "directory"
	default:
		return "other"
	}
}
