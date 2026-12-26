package claims

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims"
)

// ProcessAuthorityID is the fixed authority id of hostctl's built-in process
// observer. It is not configurable, so a process observation can never be
// published under the name of an authority that supervises executions.
const ProcessAuthorityID = "hostctl-processes"

// Claim states the built-in publisher writes.
const (
	StateRunning          = "running"
	StateRecentlyObserved = "recently_observed"
)

// ObservedStateSchema identifies the publisher's own linger memory.
const ObservedStateSchema = "hostctl-claims-observed-v1"

// ProcessPublication is what the built-in publisher needs from the
// prescription. Roots are the configured spellings.
type ProcessPublication struct {
	Document      string
	CoverageRoots []string
	// AliasRoots are further configured spellings below the coverage roots
	// (the roots of classes reading this document). They widen nothing.
	AliasRoots []string
	TTL        time.Duration
	Linger     time.Duration
}

// ObservedState is the sidecar the publisher keeps beside its document so a
// path stays claimed for Linger after its last process left. It is the
// publisher's memory, not desired state; hostctl's reader never consults it.
type ObservedState struct {
	Schema  string          `json:"schema"`
	Entries []ObservedEntry `json:"entries"`
}

type ObservedEntry struct {
	Path     string `json:"path"`
	Holder   string `json:"holder"`
	LastSeen string `json:"last_seen"`
}

// ObservedStatePath is the sidecar beside document.
func ObservedStatePath(document string) string { return document + ".observed" }

// PublishResult summarises one publication.
type PublishResult struct {
	Document  Document
	Running   int
	Lingering int
}

// coverage pairs a configured root with its resolved spelling. Process paths
// come from the kernel already resolved, while candidates are discovered under
// the configured spelling, and the claim gate compares paths lexically: a
// claim must be published in the spelling the candidate will be asked in.
type coverage struct{ configured, resolved string }

func resolveCoverage(roots []string) ([]coverage, error) {
	out := make([]coverage, 0, len(roots))
	for _, root := range roots {
		if !filepath.IsAbs(root) || filepath.Clean(root) != root {
			return nil, fmt.Errorf("coverage root %q is not a canonical absolute path", root)
		}
		resolved, err := resolveRoot(root)
		if err != nil {
			return nil, fmt.Errorf("coverage root %q could not be resolved: %w", root, err)
		}
		out = append(out, coverage{root, filepath.Clean(resolved)})
	}
	return out, nil
}

// resolveRoot resolves the symbolic links in root. A root that does not exist
// yet resolves through its nearest existing directory, so a directory created
// there later under a symlinked parent is still mapped. A dangling link names
// no directory and is an error.
func resolveRoot(root string) (string, error) {
	resolved, err := filepath.EvalSymlinks(root)
	if !errors.Is(err, fs.ErrNotExist) {
		return resolved, err
	}
	if _, statErr := os.Lstat(root); statErr == nil {
		return "", errors.New("a symbolic link on the path has no destination")
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return "", statErr
	}
	parent := filepath.Dir(root)
	if parent == root {
		return "", err
	}
	resolvedParent, err := resolveRoot(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolvedParent, filepath.Base(root)), nil
}

// aliases returns every spelling of path under a coverage root, or nil when
// the path is outside every root.
func aliases(path string, roots []coverage) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, root := range roots {
		if contains(root.configured, path) {
			add(path)
		}
		if root.resolved != root.configured && contains(root.resolved, path) {
			rel, err := filepath.Rel(root.resolved, path)
			if err == nil {
				add(path)
				add(filepath.Join(root.configured, rel))
			}
		}
	}
	return out
}

// BuildProcessDocument derives the complete claims-v1 document from one
// complete observation. generated is the instant the observation started, so
// the declared freshness is never newer than the evidence. prior is the
// previous linger memory; entries last seen within linger remain claimed.
func BuildProcessDocument(p ProcessPublication, observation procclaims.Observation, prior ObservedState, generated time.Time) (Document, ObservedState, PublishResult, error) {
	roots, err := resolveCoverage(p.CoverageRoots)
	if err != nil {
		return Document{}, ObservedState{}, PublishResult{}, err
	}
	// Mapping uses every configured spelling a candidate can be asked in: the
	// coverage roots and the class roots below them, any of which may be a
	// symlink. A class root that cannot be resolved, including one reached
	// through a dangling link, fails publication, so an unmappable covered
	// path never reads as covered and unclaimed.
	classRoots, err := resolveCoverage(p.AliasRoots)
	if err != nil {
		return Document{}, ObservedState{}, PublishResult{}, err
	}
	spellings := append(append([]coverage{}, roots...), classRoots...)
	ttl := int64(p.TTL / time.Second)
	if ttl < 1 || ttl > MaxTTLSeconds {
		return Document{}, ObservedState{}, PublishResult{}, fmt.Errorf("ttl %d is outside [1, %d]", ttl, MaxTTLSeconds)
	}
	generated = generated.UTC().Truncate(time.Second)
	stamp := generated.Format(time.RFC3339)

	coverageRoots := []string{}
	seenRoot := map[string]bool{}
	for _, root := range roots {
		for _, r := range []string{root.configured, root.resolved} {
			if !seenRoot[r] {
				seenRoot[r] = true
				coverageRoots = append(coverageRoots, r)
			}
		}
	}

	type key struct{ path, holder string }
	current := map[key]bool{}
	claimedPaths := map[string]bool{}
	for _, process := range observation.Processes {
		holder := "pid-" + strconv.Itoa(process.PID)
		for _, path := range process.Paths {
			for _, alias := range aliases(path, spellings) {
				current[key{alias, holder}] = true
				claimedPaths[alias] = true
			}
		}
	}

	claimsOut := []Claim{}
	next := ObservedState{Schema: ObservedStateSchema, Entries: []ObservedEntry{}}
	// seenAt is the latest instant recorded for a path still running. It starts
	// at this pass and only moves forward, including across a backward clock step.
	seenAt := map[string]time.Time{}
	for k := range current {
		claimsOut = append(claimsOut, Claim{Path: k.path, Holder: k.holder, State: StateRunning})
		next.Entries = append(next.Entries, ObservedEntry{Path: k.path, Holder: k.holder, LastSeen: stamp})
		seenAt[k.path] = generated
	}
	running := len(claimsOut)

	if prior.Schema != "" && prior.Schema != ObservedStateSchema {
		return Document{}, ObservedState{}, PublishResult{}, fmt.Errorf("linger state declares schema %q", prior.Schema)
	}
	lingering := 0
	lingered := map[string]bool{}
	for _, entry := range prior.Entries {
		last, err := time.Parse(time.RFC3339, entry.LastSeen)
		if err != nil || !filepath.IsAbs(entry.Path) || entry.Holder == "" {
			return Document{}, ObservedState{}, PublishResult{}, errors.New("linger state entry is malformed")
		}
		// A last_seen in the future (the clock stepped back) stays claimed.
		// While the path is still running the prior entry is dropped, so the
		// running entry keeps the later stamp that linger will be measured from.
		if claimedPaths[entry.Path] && last.After(seenAt[entry.Path]) {
			seenAt[entry.Path] = last
			for i := range next.Entries {
				if next.Entries[i].Path == entry.Path {
					next.Entries[i].LastSeen = entry.LastSeen
				}
			}
		}
		if claimedPaths[entry.Path] || lingered[entry.Path] || generated.Sub(last) >= p.Linger {
			continue
		}
		// A path that left every coverage root's spelling is no longer ours
		// to speak for; the reader would ignore it anyway.
		if len(aliases(entry.Path, spellings)) == 0 {
			continue
		}
		lingered[entry.Path] = true
		lingering++
		claimsOut = append(claimsOut, Claim{Path: entry.Path, Holder: entry.Holder, State: StateRecentlyObserved})
		next.Entries = append(next.Entries, entry)
	}
	sort.Slice(claimsOut, func(i, j int) bool {
		if claimsOut[i].Path != claimsOut[j].Path {
			return claimsOut[i].Path < claimsOut[j].Path
		}
		return claimsOut[i].Holder < claimsOut[j].Holder
	})
	sort.Slice(next.Entries, func(i, j int) bool {
		if next.Entries[i].Path != next.Entries[j].Path {
			return next.Entries[i].Path < next.Entries[j].Path
		}
		return next.Entries[i].Holder < next.Entries[j].Holder
	})
	document := Document{
		Protocol:      Protocol,
		AuthorityID:   ProcessAuthorityID,
		GeneratedAt:   stamp,
		TTLSeconds:    ttl,
		CoverageRoots: coverageRoots,
		Claims:        claimsOut,
	}
	if data, defect := encodeAndDecode(document); defect != "" {
		return Document{}, ObservedState{}, PublishResult{}, fmt.Errorf("derived document is invalid: %s", defect)
	} else if len(data) > localstate.MaxBytes {
		return Document{}, ObservedState{}, PublishResult{}, errors.New("derived document exceeds 4 MiB")
	}
	if stateBytes, err := marshalIndented(next); err != nil {
		return Document{}, ObservedState{}, PublishResult{}, fmt.Errorf("derived linger state is invalid: %w", err)
	} else if len(stateBytes) > localstate.MaxBytes {
		return Document{}, ObservedState{}, PublishResult{}, errors.New("derived linger state exceeds 4 MiB")
	}
	return document, next, PublishResult{Document: document, Running: running, Lingering: lingering}, nil
}

// ReadObservedState reads the linger memory. Absent is empty; anything else
// that is not a secure, decodable state file is an error, because silently
// forgetting recent observations would release claims early.
func ReadObservedState(document string) (ObservedState, error) {
	var state ObservedState
	err := localstate.Read(ObservedStatePath(document), &state)
	if errors.Is(err, fs.ErrNotExist) {
		return ObservedState{Schema: ObservedStateSchema, Entries: []ObservedEntry{}}, nil
	}
	if err != nil {
		return ObservedState{}, err
	}
	if state.Schema != ObservedStateSchema || state.Entries == nil {
		return ObservedState{}, fmt.Errorf("linger state at %s is not %s", ObservedStatePath(document), ObservedStateSchema)
	}
	return state, nil
}

// WriteProcessPublication persists linger memory, then the document. Both
// writes are atomic owner-only replacements in an owner-only directory, the
// shape the reader requires. A failed state write leaves the prior document.
func WriteProcessPublication(path string, document Document, state ObservedState) error {
	if err := localstate.Write(ObservedStatePath(path), state); err != nil {
		return fmt.Errorf("linger state: %w", err)
	}
	if err := localstate.Write(path, document); err != nil {
		return fmt.Errorf("claims document: %w", err)
	}
	return nil
}

func marshalIndented(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func encodeAndDecode(document Document) ([]byte, string) {
	data, err := marshalIndented(document)
	if err != nil {
		return nil, err.Error()
	}
	_, defect := decode(data)
	return data, defect
}
