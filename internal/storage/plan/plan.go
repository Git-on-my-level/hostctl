package plan

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/storage/eval"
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
	Class              string   `json:"class"`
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
	MatchedCandidates  int `json:"matched_candidates"`
	EligibleCandidates int `json:"eligible_candidates"`
	PlannedCandidates  int `json:"planned_candidates"`
	PlannedActions     int `json:"planned_actions"`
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
	capabilityDigest, err := digest(input.Capabilities)
	if err != nil {
		return Artifact{}, fmt.Errorf("canonicalize capabilities: %w", err)
	}
	artifact := Artifact{
		SchemaVersion: SchemaVersion, HostID: input.HostID, Class: "storage",
		AdapterID: input.AdapterID, AdapterVersion: input.AdapterVersion,
		HostctlMajorVersion: major(input.HostctlVersion), CreatedAt: created.Format(time.RFC3339),
		ExpiresAt:        created.Add(time.Duration(input.Storage.Plans.MaxAgeMinutes) * time.Minute).Format(time.RFC3339),
		Prescription:     ConfigBinding{Source: *input.Source.Source, Digest: *input.Source.Digest, Commit: input.Source.Commit, Clean: input.Source.Clean},
		CapabilityDigest: capabilityDigest, ClassSelectorDigests: map[string]string{}, ClassCounts: map[string]ClassCounts{}, Actions: []Action{},
		Limits: Limits{MaxActionItems: input.Storage.Automatic.MaxItems, MaxActionBytes: int64(input.Storage.Automatic.MaxBytesGiB * (1 << 30)), Reasons: []string{}},
	}
	classNames := make([]string, 0, len(input.Storage.Classes))
	for name := range input.Storage.Classes {
		classNames = append(classNames, name)
	}
	sort.Strings(classNames)
	for _, className := range classNames {
		report, ok := input.Reports[className]
		if !ok {
			return Artifact{}, fmt.Errorf("class %s was not evaluated", className)
		}
		if report.State == "indeterminate" {
			return Artifact{}, fmt.Errorf("class %s evaluation is indeterminate", className)
		}
		artifact.ClassSelectorDigests[className] = report.SelectorDigest
		artifact.ClassCounts[className] = ClassCounts{MatchedCandidates: report.MatchedCandidates, EligibleCandidates: report.EligibleCandidates}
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
		for _, retained := range report.Retained {
			subPaths, err := retainedSubActions(retained.Path, class.HandlerParameters.SubActions)
			if err != nil {
				return Artifact{}, fmt.Errorf("class %s retained sub-actions: %w", className, err)
			}
			paths = append(paths, subPaths...)
		}
		sort.Strings(paths)
		for _, path := range unique(paths) {
			beforeActionCount := len(artifact.Actions)
			actions, err := expand(className, path)
			if err != nil {
				return Artifact{}, fmt.Errorf("class %s target %s: %w", className, path, err)
			}
			for _, action := range actions {
				if len(artifact.Actions) >= artifact.Limits.MaxActionItems {
					limit(&artifact.Limits, "max_action_items")
					break
				}
				if artifact.Limits.PlannedActionBytes+action.Metadata.SizeBytes > artifact.Limits.MaxActionBytes {
					limit(&artifact.Limits, "max_action_bytes")
					break
				}
				artifact.Actions = append(artifact.Actions, action)
				artifact.Limits.PlannedActionBytes += action.Metadata.SizeBytes
				counts := artifact.ClassCounts[className]
				counts.PlannedActions++
				artifact.ClassCounts[className] = counts
			}
			if _, isCandidate := candidatePaths[path]; isCandidate && len(artifact.Actions) > beforeActionCount {
				counts := artifact.ClassCounts[className]
				counts.PlannedCandidates++
				artifact.ClassCounts[className] = counts
			}
			if artifact.Limits.Truncated {
				break
			}
		}
		if artifact.Limits.Truncated {
			break
		}
	}
	artifact.Limits.PlannedActionItems = len(artifact.Actions)
	artifact.Digest, err = digestWithoutArtifactDigest(artifact)
	if err != nil {
		return Artifact{}, fmt.Errorf("canonicalize plan: %w", err)
	}
	return artifact, nil
}

func expand(class, root string) ([]Action, error) {
	var actions []Action
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := os.Lstat(path)
		if err != nil {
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
		actions = append(actions, Action{Class: class, Path: path, Operation: operation, FilesystemIdentity: device, TargetIdentity: Identity{device, strconv.FormatUint(uint64(stat.Ino), 10)}, Metadata: Metadata{uint32(info.Mode()), info.Size(), info.ModTime().UTC().Format(time.RFC3339Nano)}})
		return nil
	})
	if err != nil {
		return nil, err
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

func retainedSubActions(root string, subActions []config.SubAction) ([]string, error) {
	var paths []string
	for _, action := range subActions {
		if action.Type != "prune_matching_descendants" {
			return nil, fmt.Errorf("unknown sub-action type %q", action.Type)
		}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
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
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	return unique(paths), nil
}

func digest(value any) (string, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(buffer.Bytes()))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return "", err
	}
	buffer.Reset()
	if err := writeCanonical(&buffer, decoded); err != nil {
		return "", err
	}
	data := buffer.Bytes()
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// writeCanonical implements RFC 8785 object ordering and string serialization.
// Plan and capability schemas use integral JSON numbers only, so their ECMAScript
// and decimal encodings are identical; non-integral numbers fail closed.
func writeCanonical(out *bytes.Buffer, value any) error {
	switch v := value.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		if v {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
	case string:
		encoded, err := canonicalString(v)
		if err != nil {
			return err
		}
		out.Write(encoded)
	case json.Number:
		text := v.String()
		if strings.ContainsAny(text, ".eE") {
			return fmt.Errorf("non-integral number %q is outside the plan canonicalization domain", text)
		}
		if _, err := strconv.ParseInt(text, 10, 64); err != nil {
			return fmt.Errorf("invalid integral number %q: %w", text, err)
		}
		out.WriteString(text)
	case []any:
		out.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeCanonical(out, item); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(i, j int) bool { return utf16Less(keys[i], keys[j]) })
		out.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			encoded, err := canonicalString(key)
			if err != nil {
				return err
			}
			out.Write(encoded)
			out.WriteByte(':')
			if err := writeCanonical(out, v[key]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		return fmt.Errorf("unsupported canonical JSON value %T", value)
	}
	return nil
}

func canonicalString(value string) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	encoded := bytes.TrimSpace(out.Bytes())
	encoded = bytes.ReplaceAll(encoded, []byte(`\u2028`), []byte("\u2028"))
	encoded = bytes.ReplaceAll(encoded, []byte(`\u2029`), []byte("\u2029"))
	return encoded, nil
}

func utf16Less(left, right string) bool {
	a, b := utf16.Encode([]rune(left)), utf16.Encode([]rune(right))
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}

func digestWithoutArtifactDigest(artifact Artifact) (string, error) {
	artifact.Digest = ""
	return digest(artifact)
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
