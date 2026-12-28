package plan

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/canonical"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/managedfiles"
	managedconfig "github.com/Git-on-my-level/hostctl/internal/managedfiles/config"
)

const SchemaVersion = "1.0"

type Identity struct {
	Device string `json:"device"`
	Inode  string `json:"inode"`
	Mode   uint32 `json:"mode"`
	UID    uint32 `json:"uid"`
}

type PriorTarget struct {
	State    string    `json:"state"`
	LinkText *string   `json:"link_text"`
	Identity *Identity `json:"identity"`
}

type Action struct {
	Name            string      `json:"name"`
	SourcePath      string      `json:"source_path"`
	SourceSHA256    string      `json:"source_sha256"`
	TargetPath      string      `json:"target_path"`
	DesiredLinkText string      `json:"desired_link_text"`
	Parent          Identity    `json:"parent_identity"`
	Prior           PriorTarget `json:"prior_target"`
}

// ReferenceRefusal records a target whose observed state cannot authorize an
// action. It is deferred individually so safe sibling references can still plan.
type ReferenceRefusal struct {
	Name       string `json:"name"`
	TargetPath string `json:"target_path"`
	State      string `json:"state"`
	ParentPath string `json:"parent_path,omitempty"`
}

// PrivilegedInstall names a verify-only target whose observed state differs
// from the prescription. The plan never acts on it: repairing a root-owned copy
// is the privileged install authority's job, and hostctl does not acquire root.
type PrivilegedInstall struct {
	Name         string   `json:"name"`
	TargetPath   string   `json:"target_path"`
	State        string   `json:"state"`
	Mismatches   []string `json:"mismatches"`
	UnsafeParent *string  `json:"unsafe_parent"`
}

// CopyDriftStates are the observed states of a root-owned copy that a
// privileged reinstall from the reviewed source would repair.
var CopyDriftStates = map[string]bool{"absent": true, "stale_copy": true, "wrong_owner": true, "wrong_mode": true, "unsafe_parent": true, "unsafe_acl": true, "collision": true}

// CopyMismatches is the closed vocabulary of copy.mismatches.
var CopyMismatches = map[string]bool{"type": true, "owner": true, "acl": true, "parent": true, "mode": true, "content": true}

type ConfigBinding struct {
	Source string  `json:"source"`
	Digest string  `json:"digest"`
	Commit *string `json:"commit"`
	Clean  *bool   `json:"clean"`
}

type Artifact struct {
	SchemaVersion       string        `json:"schema_version"`
	HostID              string        `json:"host_id"`
	Class               string        `json:"class"`
	AdapterID           string        `json:"adapter_id"`
	CreatedAt           string        `json:"created_at"`
	ExpiresAt           string        `json:"expires_at"`
	Prescription        ConfigBinding `json:"prescription"`
	CapabilityDigest    string        `json:"capability_digest"`
	ReferenceCount      int           `json:"reference_count"`
	AlreadyCurrentCount int           `json:"already_current_count"`
	DeferredCount       int           `json:"deferred_count"`
	Actions             []Action      `json:"actions"`
	// PrivilegedInstallRequired and Refusals are omitted when empty so that
	// plans without those outcomes keep their prior canonical bytes.
	PrivilegedInstallRequired []PrivilegedInstall `json:"privileged_install_required,omitempty"`
	Refusals                  []ReferenceRefusal  `json:"refusals,omitempty"`
	Digest                    string              `json:"digest"`
}

type BuildInput struct {
	HostID       string
	AdapterID    string
	Now          time.Time
	Source       contract.Config
	Prescription *managedconfig.Config
	Capabilities contract.CapabilitySet
	Observations map[string]managedfiles.Observation
}

func Build(input BuildInput) (Artifact, error) {
	if input.HostID == "" || input.AdapterID == "" || input.Source.Source == nil || input.Source.Digest == nil || input.Prescription == nil {
		return Artifact{}, errors.New("managed-files plan binding is incomplete")
	}
	capabilityDigest, err := input.Capabilities.StableDigest()
	if err != nil {
		return Artifact{}, fmt.Errorf("canonicalize capabilities: %w", err)
	}
	created := input.Now.UTC().Truncate(time.Second)
	artifact := Artifact{
		SchemaVersion: SchemaVersion, HostID: input.HostID, Class: "managed-files", AdapterID: input.AdapterID,
		CreatedAt: created.Format(time.RFC3339), ExpiresAt: created.Add(15 * time.Minute).Format(time.RFC3339),
		Prescription:     ConfigBinding{Source: *input.Source.Source, Digest: *input.Source.Digest, Commit: input.Source.Commit, Clean: input.Source.Clean},
		CapabilityDigest: capabilityDigest, ReferenceCount: len(input.Prescription.References), Actions: []Action{},
	}
	for _, reference := range managedconfig.SortedReferences(input.Prescription) {
		observation, ok := input.Observations[reference.Name]
		if !ok {
			return Artifact{}, fmt.Errorf("reference %s was not observed", reference.Name)
		}
		if reference.Target.VerifyOnly() {
			switch {
			case observation.State == "current":
				artifact.AlreadyCurrentCount++
			case observation.State == "source_drift" || observation.State == "source_missing":
				artifact.DeferredCount++
			case CopyDriftStates[observation.State]:
				artifact.DeferredCount++
				install := PrivilegedInstall{Name: reference.Name, TargetPath: reference.Target.Path, State: observation.State, Mismatches: []string{}}
				if observation.Copy != nil {
					install.Mismatches = append(install.Mismatches, observation.Copy.Mismatches...)
					install.UnsafeParent = observation.Copy.UnsafeParent
				}
				artifact.PrivilegedInstallRequired = append(artifact.PrivilegedInstallRequired, install)
			case observation.State == "indeterminate":
				// Unreadable bytes or an ACL with no other drift cannot authorize
				// a privileged install, but they must not refuse every sibling.
				artifact.DeferredCount++
				artifact.Refusals = append(artifact.Refusals, ReferenceRefusal{Name: reference.Name, TargetPath: reference.Target.Path, State: observation.State})
			default:
				return Artifact{}, fmt.Errorf("reference %s state %s is not safe to plan", reference.Name, observation.State)
			}
			continue
		}
		switch observation.State {
		case "current":
			artifact.AlreadyCurrentCount++
			continue
		case "source_drift", "source_missing":
			artifact.DeferredCount++
			continue
		case "absent", "wrong_link":
		case "indeterminate":
			// A failed target lookup can itself be caused by an unsafe parent,
			// for example when a component of the parent path is a regular file.
			if observation.IndeterminateBy != nil && *observation.IndeterminateBy == managedfiles.TargetLstatFailed {
				_, err := inspectParent(filepath.Dir(reference.Target.Path))
				var unsafe *unsafeParentError
				if errors.As(err, &unsafe) {
					return Artifact{}, fmt.Errorf("reference %s parent: %w", reference.Name, err)
				}
			}
			fallthrough
		case "collision":
			artifact.DeferredCount++
			artifact.Refusals = append(artifact.Refusals, ReferenceRefusal{Name: reference.Name, TargetPath: reference.Target.Path, State: observation.State})
			continue
		default:
			return Artifact{}, fmt.Errorf("reference %s state %s is not safe to plan", reference.Name, observation.State)
		}
		parentPath := filepath.Dir(reference.Target.Path)
		parent, err := inspectParent(parentPath)
		if observation.State == "absent" && errors.Is(err, fs.ErrNotExist) {
			// The parent can disappear between observation and planning.
			missingParent := observation.ParentPath
			if missingParent == "" {
				missingParent = parentPath
			}
			artifact.DeferredCount++
			artifact.Refusals = append(artifact.Refusals, ReferenceRefusal{
				Name: reference.Name, TargetPath: reference.Target.Path, State: "parent_missing", ParentPath: missingParent,
			})
			continue
		}
		if err != nil {
			return Artifact{}, fmt.Errorf("reference %s parent: %w", reference.Name, err)
		}
		prior := PriorTarget{State: observation.State}
		if observation.State == "wrong_link" {
			if observation.ObservedLink == nil {
				return Artifact{}, fmt.Errorf("reference %s wrong link has no observed text", reference.Name)
			}
			identity, err := inspectSymlink(reference.Target.Path)
			if err != nil {
				return Artifact{}, fmt.Errorf("reference %s target identity: %w", reference.Name, err)
			}
			link := *observation.ObservedLink
			prior.LinkText, prior.Identity = &link, &identity
		}
		artifact.Actions = append(artifact.Actions, Action{
			Name: reference.Name, SourcePath: observation.SourcePath, SourceSHA256: reference.Source.SHA256,
			TargetPath: reference.Target.Path, DesiredLinkText: observation.SourcePath, Parent: parent, Prior: prior,
		})
	}
	artifact.Digest, err = Digest(artifact)
	if err != nil {
		return Artifact{}, err
	}
	return artifact, nil
}

func Read(path string) (Artifact, error) {
	if path == "" || !filepath.IsAbs(path) {
		return Artifact{}, errors.New("plan path must be absolute")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Artifact{}, err
	}
	data, err = contract.UnwrapPlanEnvelope(data, "managed-files.plan")
	if err != nil {
		return Artifact{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var artifact Artifact
	if err := decoder.Decode(&artifact); err != nil {
		return Artifact{}, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return Artifact{}, errors.New("plan contains multiple JSON documents")
	}
	if err := ValidateShape(artifact); err != nil {
		return Artifact{}, err
	}
	expected, err := Digest(artifact)
	if err != nil {
		return Artifact{}, err
	}
	if artifact.Digest != expected {
		return Artifact{}, fmt.Errorf("plan digest mismatch: have %s want %s", artifact.Digest, expected)
	}
	return artifact, nil
}

func Digest(artifact Artifact) (string, error) {
	artifact.Digest = ""
	return canonical.Digest(artifact)
}

func ValidateShape(artifact Artifact) error {
	if artifact.SchemaVersion != SchemaVersion || artifact.Class != "managed-files" || artifact.HostID == "" || artifact.AdapterID == "" {
		return errors.New("plan identity is invalid")
	}
	created, err1 := time.Parse(time.RFC3339, artifact.CreatedAt)
	expires, err2 := time.Parse(time.RFC3339, artifact.ExpiresAt)
	if err1 != nil || err2 != nil || !expires.After(created) || expires.Sub(created) > 15*time.Minute {
		return errors.New("plan time window is invalid")
	}
	if !filepath.IsAbs(artifact.Prescription.Source) || !ValidDigest(artifact.Prescription.Digest) || !ValidDigest(artifact.CapabilityDigest) || artifact.ReferenceCount < 1 || artifact.AlreadyCurrentCount < 0 || artifact.DeferredCount < 0 || artifact.AlreadyCurrentCount+artifact.DeferredCount+len(artifact.Actions) != artifact.ReferenceCount {
		return errors.New("plan binding or counts are invalid")
	}
	seenNames, seenTargets := map[string]bool{}, map[string]bool{}
	if len(artifact.PrivilegedInstallRequired)+len(artifact.Refusals) > artifact.DeferredCount {
		return errors.New("plan deferred reference details exceed deferred count")
	}
	for _, install := range artifact.PrivilegedInstallRequired {
		if !validName(install.Name) || !cleanAbsolute(install.TargetPath) || !CopyDriftStates[install.State] || install.Mismatches == nil || seenNames[install.Name] || seenTargets[install.TargetPath] {
			return fmt.Errorf("plan privileged install %q is invalid", install.Name)
		}
		for _, mismatch := range install.Mismatches {
			if !CopyMismatches[mismatch] {
				return fmt.Errorf("plan privileged install %q has unknown mismatch %q", install.Name, mismatch)
			}
		}
		if install.UnsafeParent != nil && !cleanAbsolute(*install.UnsafeParent) {
			return fmt.Errorf("plan privileged install %q has an invalid unsafe parent", install.Name)
		}
		seenNames[install.Name], seenTargets[install.TargetPath] = true, true
	}
	for _, refusal := range artifact.Refusals {
		if !validName(refusal.Name) || !cleanAbsolute(refusal.TargetPath) || seenNames[refusal.Name] || seenTargets[refusal.TargetPath] {
			return fmt.Errorf("plan refusal %q is invalid", refusal.Name)
		}
		switch refusal.State {
		case "collision", "indeterminate":
			if refusal.ParentPath != "" {
				return fmt.Errorf("plan refusal %q unexpectedly names a parent", refusal.Name)
			}
		case "parent_missing":
			relative, err := filepath.Rel(refusal.ParentPath, filepath.Dir(refusal.TargetPath))
			if !cleanAbsolute(refusal.ParentPath) || err != nil || !filepath.IsLocal(relative) {
				return fmt.Errorf("plan refusal %q has an invalid missing parent", refusal.Name)
			}
		default:
			return fmt.Errorf("plan refusal %q has an invalid state", refusal.Name)
		}
		seenNames[refusal.Name], seenTargets[refusal.TargetPath] = true, true
	}
	for _, action := range artifact.Actions {
		if !validName(action.Name) || !cleanAbsolute(action.SourcePath) || !cleanAbsolute(action.TargetPath) || action.DesiredLinkText != action.SourcePath || !ValidDigest(action.SourceSHA256) || !validIdentity(action.Parent) || seenNames[action.Name] || seenTargets[action.TargetPath] {
			return fmt.Errorf("plan action %q is invalid", action.Name)
		}
		seenNames[action.Name], seenTargets[action.TargetPath] = true, true
		if action.Prior.State != "absent" && action.Prior.State != "wrong_link" {
			return fmt.Errorf("plan action %s has invalid prior state", action.Name)
		}
		if action.Prior.State == "absent" && (action.Prior.LinkText != nil || action.Prior.Identity != nil) {
			return fmt.Errorf("plan action %s absent prior carries identity", action.Name)
		}
		if action.Prior.State == "wrong_link" && (action.Prior.LinkText == nil || action.Prior.Identity == nil || *action.Prior.LinkText == action.DesiredLinkText || strings.ContainsAny(*action.Prior.LinkText, "\x00\r\n\t")) {
			return fmt.Errorf("plan action %s wrong-link prior is incomplete", action.Name)
		}
		if action.Prior.Identity != nil && !validIdentity(*action.Prior.Identity) {
			return fmt.Errorf("plan action %s prior identity is invalid", action.Name)
		}
	}
	return nil
}

func InspectParent(path string) (Identity, error)  { return inspectParent(path) }
func InspectSymlink(path string) (Identity, error) { return inspectSymlink(path) }
func IdentityFromInfo(info fs.FileInfo) (Identity, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Identity{}, errors.New("filesystem identity unavailable")
	}
	return identity(info, stat), nil
}

type unsafeParentError struct {
	reason string
	cause  error
}

func (err *unsafeParentError) Error() string { return err.reason }
func (err *unsafeParentError) Unwrap() error { return err.cause }

func inspectParent(path string) (Identity, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, syscall.ENOTDIR) {
		return Identity{}, &unsafeParentError{reason: err.Error(), cause: err}
	}
	if err != nil {
		return Identity{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return Identity{}, &unsafeParentError{reason: "parent is not a real directory"}
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Identity{}, errors.New("parent identity unavailable")
	}
	if int(stat.Uid) != os.Geteuid() {
		return Identity{}, &unsafeParentError{reason: fmt.Sprintf("parent uid %d is not the effective uid", stat.Uid)}
	}
	if info.Mode().Perm()&0o022 != 0 {
		return Identity{}, &unsafeParentError{reason: fmt.Sprintf("parent mode %04o permits group or world writes", info.Mode().Perm())}
	}
	return identity(info, stat), nil
}

func inspectSymlink(path string) (Identity, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Identity{}, err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return Identity{}, errors.New("target is not a symbolic link")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Identity{}, errors.New("target identity unavailable")
	}
	return identity(info, stat), nil
}

func SameIdentity(left, right Identity) bool {
	return left.Device == right.Device && left.Inode == right.Inode && left.Mode == right.Mode && left.UID == right.UID
}

func identity(info fs.FileInfo, stat *syscall.Stat_t) Identity {
	return Identity{Device: strconv.FormatUint(uint64(stat.Dev), 10), Inode: strconv.FormatUint(uint64(stat.Ino), 10), Mode: uint32(info.Mode()), UID: stat.Uid}
}

func ValidDigest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != 71 {
		return false
	}
	for _, r := range value[7:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func validName(value string) bool {
	if value == "" || value == "." || value == ".." {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}

func cleanAbsolute(value string) bool {
	return value != "" && filepath.IsAbs(value) && filepath.Clean(value) == value && !strings.ContainsAny(value, "\x00\r\n\t")
}
func validIdentity(value Identity) bool {
	return value.Device != "" && value.Inode != "" && value.Mode != 0
}
