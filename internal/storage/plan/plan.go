package plan

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hostctl/internal/canonical"
	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/storage/eval"
	"hostctl/internal/vcs"
)

const SchemaVersion = "2.0"

type Identity struct {
	Device string `json:"device"`
	Inode  string `json:"inode"`
}

type Metadata struct {
	Mode       uint32 `json:"mode"`
	SizeBytes  int64  `json:"size_bytes"`
	ModifiedAt string `json:"modified_at"`
}

type Action struct {
	Class string `json:"class"`
	// CandidateRoot is the candidate this action belongs to: the path the
	// class selected, of which this action is one entry in the expansion.
	//
	// It exists because safety gating is candidate-atomic. Apply must evaluate
	// a gate once for a whole target and then act on all of its expansion or
	// none of it, and it cannot do that unless the plan says which actions
	// belong together. Reconstructing the grouping from path prefixes at apply
	// time would be a guess: candidates within one class can nest.
	CandidateRoot      string   `json:"candidate_root"`
	Path               string   `json:"path"`
	Operation          string   `json:"operation"`
	FilesystemIdentity string   `json:"expected_filesystem_device"`
	TargetIdentity     Identity `json:"target_identity"`
	Metadata           Metadata `json:"metadata"`
}

type Limits struct {
	MaxActionItems     int      `json:"max_action_items"`
	MaxActionBytes     int64    `json:"max_action_bytes"`
	PlannedActionItems int      `json:"planned_action_items"`
	PlannedActionBytes int64    `json:"planned_action_bytes"`
	Truncated          bool     `json:"truncated"`
	Reasons            []string `json:"reasons"`
}

type ConfigBinding struct {
	Source string  `json:"source"`
	Digest string  `json:"digest"`
	Commit *string `json:"commit"`
	Clean  *bool   `json:"clean"`
}

type ClassCounts struct {
	MatchedCandidates  int      `json:"matched_candidates"`
	EligibleCandidates int      `json:"eligible_candidates"`
	PlannedCandidates  int      `json:"planned_candidates"`
	PlannedActions     int      `json:"planned_actions"`
	VanishedCandidates int      `json:"vanished_candidates"`
	Truncated          bool     `json:"truncated"`
	TruncationReasons  []string `json:"truncation_reasons"`
}

type Artifact struct {
	SchemaVersion        string                 `json:"schema_version"`
	HostID               string                 `json:"host_id"`
	Class                string                 `json:"class"`
	AdapterID            string                 `json:"adapter_id"`
	AdapterVersion       string                 `json:"adapter_version"`
	HostctlMajorVersion  string                 `json:"hostctl_major_version"`
	CreatedAt            string                 `json:"created_at"`
	ExpiresAt            string                 `json:"expires_at"`
	Prescription         ConfigBinding          `json:"prescription"`
	CapabilityDigest     string                 `json:"capability_digest"`
	StorageClasses       []string               `json:"storage_classes"`
	ClassSelectorDigests map[string]string      `json:"class_selector_digests"`
	ClassCounts          map[string]ClassCounts `json:"class_counts"`
	Actions              []Action               `json:"actions"`
	Limits               Limits                 `json:"limits"`
	Digest               string                 `json:"digest,omitempty"`
}

type BuildInput struct {
	HostID         string
	AdapterID      string
	AdapterVersion string
	HostctlVersion string
	Now            time.Time
	Source         contract.Config
	Storage        *config.Storage
	Capabilities   contract.CapabilitySet
	Reports        map[string]eval.Report
}

func Build(input BuildInput) (Artifact, error) {
	if input.HostID == "" || input.Storage == nil || input.Source.Source == nil || input.Source.Digest == nil {
		return Artifact{}, fmt.Errorf("plan binding is incomplete")
	}
	created := input.Now.UTC().Truncate(time.Second)
	capabilityDigest, err := input.Capabilities.StableDigest()
	if err != nil {
		return Artifact{}, fmt.Errorf("canonicalize capabilities: %w", err)
	}
	classNames := make([]string, 0, len(input.Storage.Classes))
	for name := range input.Storage.Classes {
		classNames = append(classNames, name)
	}
	sort.Strings(classNames)
	artifact := Artifact{
		SchemaVersion: SchemaVersion, HostID: input.HostID, Class: "storage",
		AdapterID: input.AdapterID, AdapterVersion: input.AdapterVersion,
		HostctlMajorVersion: major(input.HostctlVersion), CreatedAt: created.Format(time.RFC3339),
		ExpiresAt:        created.Add(time.Duration(input.Storage.Plans.MaxAgeMinutes) * time.Minute).Format(time.RFC3339),
		Prescription:     ConfigBinding{Source: *input.Source.Source, Digest: *input.Source.Digest, Commit: input.Source.Commit, Clean: input.Source.Clean},
		CapabilityDigest: capabilityDigest, StorageClasses: classNames, ClassSelectorDigests: map[string]string{}, ClassCounts: map[string]ClassCounts{}, Actions: []Action{},
		Limits: Limits{MaxActionItems: input.Storage.Automatic.MaxItems, MaxActionBytes: int64(input.Storage.Automatic.MaxBytesGiB * (1 << 30)), Reasons: []string{}},
	}
	for _, className := range classNames {
		report, ok := input.Reports[className]
		if !ok {
			return Artifact{}, fmt.Errorf("class %s was not evaluated", className)
		}
		if report.State == "indeterminate" {
			return Artifact{}, fmt.Errorf("class %s evaluation is indeterminate", className)
		}
		artifact.ClassSelectorDigests[className] = report.SelectorDigest
		artifact.ClassCounts[className] = ClassCounts{MatchedCandidates: report.MatchedCandidates, EligibleCandidates: report.EligibleCandidates, VanishedCandidates: report.VanishedCandidates, TruncationReasons: []string{}}
	}
	for _, className := range classNames {
		report := input.Reports[className]
		paths := make([]string, 0, len(report.Candidates))
		candidatePaths := make(map[string]struct{}, len(report.Candidates))
		for _, candidate := range report.Candidates {
			paths = append(paths, candidate.Path)
			candidatePaths[candidate.Path] = struct{}{}
		}
		class := input.Storage.Classes[className]
		if class.Eligibility == "review" {
			counts := artifact.ClassCounts[className]
			counts.VanishedCandidates = report.VanishedCandidates
			artifact.ClassCounts[className] = counts
			input.Reports[className] = report
			continue
		}
		for _, retained := range report.Retained {
			subPaths, err := retainedSubActions(retained.Path, class.HandlerParameters.SubActions, &report)
			if err != nil {
				return Artifact{}, fmt.Errorf("class %s retained sub-actions: %w", className, err)
			}
			paths = append(paths, subPaths...)
		}
		sort.Strings(paths)
		classItems := 0
		classBytes := int64(0)
		for _, path := range unique(paths) {
			var actions []Action
			var err error
			if class.Handler == "worktree_artifacts" {
				// A venv or .build tree can be tens of thousands of files.
				// Expanding them exceeds Automatic.MaxItems and plans nothing.
				// Apply remove_directory uses RemoveAll after re-checking the root.
				actions, err = expandRoot(className, path, &report)
			} else {
				actions, err = expand(className, path, &report)
			}
			if err != nil {
				return Artifact{}, fmt.Errorf("class %s target %s: %w", className, path, err)
			}
			if class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree" {
				admin, adminErr := vcs.AdminDir(path)
				if adminErr != nil {
					return Artifact{}, fmt.Errorf("class %s target %s admin dir: %w", className, path, adminErr)
				}
				adminActions, adminErr := expand(className, admin, &report)
				if adminErr != nil {
					return Artifact{}, fmt.Errorf("class %s target %s admin expand: %w", className, path, adminErr)
				}
				for i := range adminActions {
					adminActions[i].CandidateRoot = path
				}
				actions = append(actions, adminActions...)
			}
			if len(actions) == 0 {
				continue
			}
			expansionBytes := int64(0)
			for _, action := range actions {
				expansionBytes += action.Metadata.SizeBytes
			}
			// A target is admitted whole or not at all. expand orders an expansion
			// deepest-first, so its last action is the removal of the target itself:
			// admitting a prefix would authorise emptying a directory while keeping
			// the directory, and would count that target as planned. A budget is a
			// reason to plan fewer targets, never to plan half of one.
			if len(actions) > artifact.Limits.MaxActionItems || expansionBytes > artifact.Limits.MaxActionBytes {
				// An eligible directory candidate whose only offence is entry count is
				// still one reviewable unit: collapse it to a single directory-unit
				// removal, the same representation worktree_artifacts always uses and
				// apply already executes candidate-atomically. Item overflow otherwise
				// leaves the candidate unplannable for as long as it exists, which on a
				// live host means the largest trees — the ones reclaim is for — are
				// exactly the ones never reclaimed. The byte ceiling is not negotiable
				// by representation: a tree over max_action_bytes stays skipped.
				collapsible := len(actions) > artifact.Limits.MaxActionItems &&
					expansionBytes <= artifact.Limits.MaxActionBytes &&
					actions[len(actions)-1].Operation == "remove_directory" &&
					actions[len(actions)-1].Path == path
				if _, isCandidate := candidatePaths[path]; collapsible && isCandidate {
					unit, unitErr := expandRoot(className, path, &report)
					if unitErr != nil {
						return Artifact{}, fmt.Errorf("class %s target %s directory unit: %w", className, path, unitErr)
					}
					if len(unit) == 0 {
						continue
					}
					if unit[0].Metadata.SizeBytes <= artifact.Limits.MaxActionBytes {
						actions, expansionBytes = unit, unit[0].Metadata.SizeBytes
					} else {
						limitClass(&artifact, className, "candidate_exceeds_limit")
						continue
					}
				} else {
					// This target cannot fit an empty budget either, so stopping here
					// would block every later target for as long as it exists. Skip it,
					// and say so with its own reason: the budget is too small for this
					// target rather than merely used up.
					limitClass(&artifact, className, "candidate_exceeds_limit")
					continue
				}
			}
			if classItems+len(actions) > artifact.Limits.MaxActionItems {
				limitClass(&artifact, className, "max_action_items")
				break
			}
			if classBytes+expansionBytes > artifact.Limits.MaxActionBytes {
				limitClass(&artifact, className, "max_action_bytes")
				break
			}
			artifact.Actions = append(artifact.Actions, actions...)
			artifact.Limits.PlannedActionBytes += expansionBytes
			classItems += len(actions)
			classBytes += expansionBytes
			counts := artifact.ClassCounts[className]
			counts.PlannedActions += len(actions)
			if _, isCandidate := candidatePaths[path]; isCandidate {
				counts.PlannedCandidates++
			}
			artifact.ClassCounts[className] = counts
		}
		counts := artifact.ClassCounts[className]
		counts.VanishedCandidates = report.VanishedCandidates
		artifact.ClassCounts[className] = counts
		input.Reports[className] = report
	}
	artifact.Limits.PlannedActionItems = len(artifact.Actions)
	artifact.Digest, err = digestWithoutArtifactDigest(artifact)
	if err != nil {
		return Artifact{}, fmt.Errorf("canonicalize plan: %w", err)
	}
	return artifact, nil
}

func expandRoot(class, root string, report *eval.Report) ([]Action, error) {
	info, err := os.Lstat(root)
	if err != nil {
		if eval.RecordVanished(report, root, err) {
			return nil, nil
		}
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("lstat identity unavailable")
	}
	operation := "remove_file"
	if info.IsDir() {
		operation = "remove_directory"
	}
	device := strconv.FormatUint(uint64(stat.Dev), 10)
	size := info.Size()
	if info.IsDir() {
		if walked := apparentTreeBytes(root); walked > 0 {
			size = walked
		}
	}
	return []Action{{
		Class:              class,
		CandidateRoot:      root,
		Path:               root,
		Operation:          operation,
		FilesystemIdentity: device,
		TargetIdentity:     Identity{device, strconv.FormatUint(uint64(stat.Ino), 10)},
		Metadata:           Metadata{uint32(info.Mode()), size, info.ModTime().UTC().Format(time.RFC3339Nano)},
	}}, nil
}

func apparentTreeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total
}

func expand(class, root string, report *eval.Report) ([]Action, error) {
	var actions []Action
	rootVanished := false
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if eval.RecordVanished(report, path, walkErr) {
				if path == root {
					rootVanished = true
				}
				return nil
			}
			return walkErr
		}
		info, err := os.Lstat(path)
		if err != nil {
			if eval.RecordVanished(report, path, err) {
				if path == root {
					rootVanished = true
				}
				return nil
			}
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("lstat identity unavailable")
		}
		operation := "remove_file"
		if info.IsDir() {
			operation = "remove_directory"
		}
		device := strconv.FormatUint(uint64(stat.Dev), 10)
		actions = append(actions, Action{Class: class, CandidateRoot: root, Path: path, Operation: operation, FilesystemIdentity: device, TargetIdentity: Identity{device, strconv.FormatUint(uint64(stat.Ino), 10)}, Metadata: Metadata{uint32(info.Mode()), info.Size(), info.ModTime().UTC().Format(time.RFC3339Nano)}})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if rootVanished {
		return nil, nil
	}
	sort.SliceStable(actions, func(i, j int) bool {
		depthI := len(strings.Split(filepath.Clean(actions[i].Path), string(filepath.Separator)))
		depthJ := len(strings.Split(filepath.Clean(actions[j].Path), string(filepath.Separator)))
		if depthI == depthJ {
			return actions[i].Path < actions[j].Path
		}
		return depthI > depthJ
	})
	return actions, nil
}

func retainedSubActions(root string, subActions []config.SubAction, report *eval.Report) ([]string, error) {
	var paths []string
	for _, action := range subActions {
		if action.Type != "prune_matching_descendants" {
			return nil, fmt.Errorf("unknown sub-action type %q", action.Type)
		}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if eval.RecordVanished(report, path, walkErr) {
					return nil
				}
				return walkErr
			}
			if path == root {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			for _, pattern := range action.RelativeGlobs {
				matched, err := filepath.Match(pattern, rel)
				if err != nil {
					return err
				}
				if matched {
					paths = append(paths, path)
					if entry.IsDir() {
						return filepath.SkipDir
					}
					break
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return unique(paths), nil
}

// digest and writeCanonical delegate to internal/canonical, which owns the RFC
// 8785 rule for both sides of the plan/apply boundary. They stay here as named
// package functions because the canonicalization contract is pinned from this
// package's tests (golden_test.go).
func digest(value any) (string, error) { return canonical.Digest(value) }

func writeCanonical(out *bytes.Buffer, value any) error { return canonical.Write(out, value) }

// Digest recomputes an artifact's digest over its own content with the digest
// member omitted, which is exactly what apply must do to a plan it read off
// disk. Exported so validation cannot reimplement it.
func Digest(artifact Artifact) (string, error) {
	artifact.Digest = ""
	return digest(artifact)
}

func digestWithoutArtifactDigest(artifact Artifact) (string, error) { return Digest(artifact) }

func limitClass(artifact *Artifact, className, reason string) {
	limit(&artifact.Limits, reason)
	counts := artifact.ClassCounts[className]
	counts.Truncated = true
	for _, existing := range counts.TruncationReasons {
		if existing == reason {
			artifact.ClassCounts[className] = counts
			return
		}
	}
	counts.TruncationReasons = append(counts.TruncationReasons, reason)
	artifact.ClassCounts[className] = counts
}

func limit(limits *Limits, reason string) {
	limits.Truncated = true
	for _, existing := range limits.Reasons {
		if existing == reason {
			return
		}
	}
	limits.Reasons = append(limits.Reasons, reason)
}

func unique(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

func major(version string) string {
	version = strings.TrimPrefix(version, "v")
	if at := strings.IndexByte(version, '.'); at >= 0 {
		return version[:at]
	}
	return version
}
