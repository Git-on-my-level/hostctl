package eval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/changestamp"
	"github.com/Git-on-my-level/hostctl/internal/claims"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

const (
	evidenceLimit          = 8
	classEvaluationTimeout = 2 * time.Minute
	// A single generated tree can contain an unbounded dependency expansion.
	// Bound its recursive measurement independently so one pathological
	// candidate cannot consume the whole class deadline and starve siblings.
	candidateEvaluationTimeout = 45 * time.Second
)

// ponytail: production stays MaxEntries; tests lower this to prove entry-limit
// overflow is incomplete accounting, not a withheld candidate.
var maxTraversalEntries = boundedfs.MaxEntries

// maxAgeTraversalEntries bounds the walk that reads an age from a candidate's
// contents. It is the planner's directory-unit measurement bound, so a tree
// the planner can size is a tree whose every entry was aged. A tree too large
// to age completely is withheld as indeterminate. Tests lower it.
var maxAgeTraversalEntries = boundedfs.MaxWorktreeEntries

// A host may budget more time for a large class without removing its deadline.
// Apply-time rechecks retain their independent, shorter action budget.
func evaluationTimeout(class config.Class) time.Duration {
	if class.EvaluationTimeoutSeconds != nil && *class.EvaluationTimeoutSeconds >= 1 && *class.EvaluationTimeoutSeconds <= 900 {
		return time.Duration(*class.EvaluationTimeoutSeconds) * time.Second
	}
	return classEvaluationTimeout
}

type Candidate struct {
	Path         string    `json:"path"`
	Identifier   string    `json:"identifier"`
	AgeTime      time.Time `json:"-"`
	AgeAt        string    `json:"age_at"`
	SizeBytes    int64     `json:"size_bytes"`
	Reason       string    `json:"reason"`
	gateEvidence []string  `json:"-"`
	sizeComplete bool
}

// CandidateRecheck is the apply-time answer for one frozen candidate. It
// repeats the candidate gates against live state without rediscovering or
// selecting any other path. Only Passed authorises the candidate's contiguous
// action group; every other answer is fail-closed.
type CandidateRecheck struct {
	Err    error `json:"-"`
	Passed bool
	Reason string
}

// RecheckCandidate repeats the gates whose facts can change between planning
// and mutation. It is intentionally narrower than Evaluate: the frozen plan
// already supplies the literal candidate path and the unchanged prescription
// supplies its scope. A retention policy depends on the whole candidate set and
// therefore cannot be reconstructed candidate-locally; such a class is refused
// until it has a set-aware apply recheck.
func RecheckCandidate(path string, class config.Class, now time.Time) CandidateRecheck {
	return RecheckCandidateContext(context.Background(), path, class, now, nil)
}

func RecheckCandidateWithPressure(path string, class config.Class, now time.Time, pressure *PressureEvidence) CandidateRecheck {
	return RecheckCandidateContext(context.Background(), path, class, now, pressure)
}

func RecheckCandidateContext(ctx context.Context, path string, class config.Class, now time.Time, pressures ...*PressureEvidence) (result CandidateRecheck) {
	defer func() {
		if !result.Passed && result.Err == nil {
			result.Err = removalrefusal.New(removalrefusal.GateCode(result.Reason), result.Reason)
		}
	}()
	if ctx == nil {
		ctx = context.Background()
	}
	var pressure *PressureEvidence
	if len(pressures) > 0 {
		pressure = pressures[0]
	}
	ctx, cancel := context.WithTimeout(ctx, classEvaluationTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return CandidateRecheck{Err: removalrefusal.Wrap(removalrefusal.Unknown, err), Reason: explainBoundError("candidate recheck", err).Error()}
	}
	if class.Retention != nil {
		return CandidateRecheck{Reason: "retention_policy_requires_set_aware_recheck"}
	}
	if class.EphemeralReclaim() {
		inScope, err := ephemeralDiscoveryScope(ctx, path, class)
		if err != nil || !inScope {
			return CandidateRecheck{Err: err, Reason: "worktree_outside_scope: path is not in the prescribed worktree discovery scope"}
		}
		linked, err := vcs.IsLinkedWorktreeContext(ctx, path)
		if err != nil || !linked {
			return CandidateRecheck{Err: err, Reason: "worktree_not_registered: linked worktree marker absent or unreadable"}
		}
	} else if class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree" {
		registered, err := vcs.IsRegisteredLinkedContext(ctx, path)
		if err != nil {
			return CandidateRecheck{Err: removalrefusal.Wrap("authority_unavailable", err), Reason: "worktree_registration_indeterminate:" + err.Error()}
		}
		if !registered {
			leftover, leftoverErr := vcs.UnregisteredLeftoverContext(ctx, path)
			if leftoverErr != nil {
				return CandidateRecheck{Err: removalrefusal.Wrap("authority_unavailable", leftoverErr), Reason: "worktree_registration_indeterminate:" + leftoverErr.Error()}
			}
			if !leftover {
				return CandidateRecheck{Reason: "worktree_not_registered"}
			}
		}
	}
	report := Report{Name: "apply-recheck", State: "healthy", EvidenceSample: []Evidence{}, vanishedPaths: map[string]struct{}{}, encounteredGitDirs: map[string]struct{}{}}
	probe := askClaimAuthority(class, now, &report)
	if class.Judgment != nil && !class.EphemeralReclaim() {
		p := JudgmentProbe(class, now)
		report.judgment = &p
	}
	candidate, safe, pinned, err := evaluateCandidate(ctx, path, class, probe, &report)
	if err != nil {
		return CandidateRecheck{Err: removalrefusal.Wrap(removalrefusal.Unknown, err), Reason: "candidate_gate_indeterminate:" + err.Error()}
	}
	if !safe {
		return CandidateRecheck{Reason: candidate.Reason}
	}
	if pinned {
		return CandidateRecheck{Reason: "exact_pin"}
	}
	if !oldEnough(candidate.AgeTime, now, SelectAge(class, pressure).SelectedMinAgeHours) {
		return CandidateRecheck{Reason: "age_below_minimum"}
	}
	if passed, reason, err := checkJudgedSalvageContent(ctx, path, class); !passed {
		return CandidateRecheck{Reason: reason, Err: err}
	}
	return CandidateRecheck{Passed: true, Reason: "candidate gates rechecked against live state"}
}

// Run only after logical admission, pins, claims and age. This is a fresh read,
// never a persisted refusal or a replacement for the remover's final capture.
func checkJudgedSalvageContent(ctx context.Context, path string, class config.Class) (bool, string, error) {
	if class.EphemeralReclaim() || class.Judgment == nil || class.Handler != "worktree_reclaim" || class.Destroy == nil || class.Destroy.Scope != "worktree" || class.Destroy.Salvage != "patch" {
		return true, "", nil
	}
	registered, err := vcs.IsRegisteredLinkedContext(ctx, path)
	if err != nil {
		return false, "indeterminate:worktree_registration_indeterminate: local salvage registration unavailable", removalrefusal.Wrap("authority_unavailable", err)
	}
	if !registered { // Leftovers use their separate native removal protocol.
		return true, "", nil
	}
	if err := vcs.CheckSalvageContentContext(ctx, path); err != nil {
		prefix := "worktree_patch_not_preservable: "
		var failure *vcs.SalvagePreflightError
		if errors.As(err, &failure) && failure.Indeterminate() {
			prefix = "indeterminate:" + prefix
		}
		return false, prefix + err.Error(), err
	}
	return true, "", nil
}

type Assertion struct {
	Name     string `json:"name"`
	Expected any    `json:"expected"`
	Actual   any    `json:"actual"`
	Status   string `json:"status"`
}

type Evidence struct {
	Path    string   `json:"path"`
	Outcome string   `json:"outcome"`
	Details []string `json:"details"`
}

type TraversalEvidence struct {
	Phase string `json:"phase"`
	*boundedfs.LimitError
}

type RootReport struct {
	DiscoveryDirectoriesProcessed *int               `json:"discovery_directories_processed,omitempty"`
	DiscoveryPendingDirectories   *int               `json:"discovery_pending_directories,omitempty"`
	DiscoveryGroupID              string             `json:"discovery_group_id,omitempty"`
	DiscoveryReaders              int                `json:"discovery_readers,omitempty"`
	DiscoveryBudgetSeconds        float64            `json:"discovery_budget_seconds,omitempty"`
	DiscoveryComplete             bool               `json:"discovery_complete"`
	ExcludedEntries               int                `json:"excluded_entries"`
	ExclusionCoverage             string             `json:"exclusion_coverage"`
	Budget                        *TraversalEvidence `json:"budget,omitempty"`

	Path   string `json:"path"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// ClaimProbeReport is what one class learned by asking its prescribed claims
// authority, projected for doctor and inventory. It is per class rather than
// per candidate because the document is read once per class evaluation.
//
// Outcomes counts only candidates that actually reached the gate. A candidate
// blocked earlier — by a protect marker, by vcs_clean, by vcs_synced — never
// asked the authority anything, and counting it here would make an unreachable
// authority look like a working one.
type ClaimProbeReport struct {
	AuthorityID   string         `json:"authority_id"`
	Document      string         `json:"document"`
	Answering     bool           `json:"answering"`
	Protocol      string         `json:"protocol"`
	Reason        string         `json:"reason"`
	Code          string         `json:"code,omitempty"`
	Details       map[string]any `json:"details,omitempty"`
	GeneratedAt   string         `json:"generated_at,omitempty"`
	ExpiresAt     string         `json:"expires_at,omitempty"`
	FreshForSecs  int64          `json:"fresh_for_seconds,omitempty"`
	Outcomes      map[string]int `json:"outcomes"`
	CoverageRoots []string       `json:"coverage_roots,omitempty"`
}

// Saturated reports the SPEC §11.1 indeterminate-saturation shape for this one
// gate: candidates reached it and every single answer was indeterminate. A
// definite answer — passed, or claimed — is the class working and clears it.
func (c *ClaimProbeReport) Saturated() bool {
	if c == nil {
		return false
	}
	asked := c.Outcomes["passed"] + c.Outcomes["claimed"] + c.Outcomes["indeterminate"]
	return asked > 0 && c.Outcomes["indeterminate"] == asked
}

// EvaluationMetrics describes this invocation only, including failed scans.
// Discovery counters count entries inspected (including excluded entries);
// shared counters describe physical group work, not a sum across its members.
type EvaluationMetrics struct {
	EvaluationStartedAt         string  `json:"evaluation_started_at"`
	EvaluationEndedAt           string  `json:"evaluation_ended_at"`
	EvaluationDurationSeconds   float64 `json:"evaluation_duration_seconds"`
	DiscoveryDurationSeconds    float64 `json:"discovery_duration_seconds"`
	DiscoveryEntriesVisited     int     `json:"discovery_entries_visited"`
	DiscoveryDirectoriesVisited int     `json:"discovery_directories_visited"`
}

type Report struct {
	// Operational timing is projected explicitly by reporting surfaces. The
	// core evaluation JSON remains deterministic for selector equivalence and
	// evidence consumers; timing is never part of selector or plan identity.
	EvaluationMetrics `json:"-"`
	emitMetrics       bool
	excludedEntries   int
	sizeIncomplete    bool

	// ObservedBytes uses only measurements already made by candidate evaluation.
	ObservedBytes        int64 `json:"-"`
	ObservedSizeComplete bool  `json:"-"`
	ObservedCandidates   int   `json:"-"`

	judgment             *judgment.Probe
	Name                 string            `json:"name"`
	State                string            `json:"state"`
	DiscoveredCandidates int               `json:"discovered_candidates"`
	MatchedCandidates    int               `json:"matched_candidates"`
	AdmissionRejections  map[string]int    `json:"admission_rejections,omitempty"`
	EligibleCandidates   int               `json:"eligible_candidates"`
	PlannedCandidates    int               `json:"planned_candidates"`
	PlannedActions       int               `json:"planned_actions"`
	VanishedCandidates   int               `json:"vanished_candidates"`
	Truncated            bool              `json:"truncated"`
	Roots                []RootReport      `json:"roots"`
	SelectorDigest       string            `json:"selector_digest"`
	Assertions           []Assertion       `json:"assertions"`
	EvidenceSample       []Evidence        `json:"evidence_sample"`
	ActiveClaim          *ClaimProbeReport `json:"active_claim,omitempty"`
	Pressure             *PressureEvidence `json:"pressure,omitempty"`
	AgeSelection         *AgeSelection     `json:"age_selection,omitempty"`
	Candidates           []Candidate       `json:"-"`
	// Retained is a planning input, not a report: plan walks it to prune
	// destroyable descendants of candidates it is keeping, and review issues
	// acknowledgement sheets from it. Everything in it has therefore either
	// passed the safety gates or been withheld by a gate whose verdict plan
	// knows how to reason about. A candidate a hard gate refused does not
	// belong here — running a sub-action inside it would be acting within a
	// target the gate just said not to touch.
	Retained []Candidate `json:"-"`
	// Withheld is the report: every matched candidate that will not be
	// planned, whatever the reason, each with the reason. It is the superset
	// Retained is not, and it exists because the two questions genuinely
	// differ — "what may plan still act inside" versus "why is this class
	// matching thirty-three candidates and planning none".
	Withheld           []Candidate `json:"-"`
	MatchedPaths       []string    `json:"-"` // compared by doctor; serialising would be unbounded
	vanishedPaths      map[string]struct{}
	encounteredGitDirs map[string]struct{}
	// candidateWorktrees lets artifact classes share the one tracked-state
	// probe for every candidate discovered inside the same worktree. Running
	// `git status` once per generated directory made large dependency classes
	// spend their whole evaluation deadline on duplicate subprocesses.
	candidateWorktrees map[string]string
	trackedStates      map[string]vcs.TrackedState
	// registry shares one `git worktree list` enumeration per repository
	// across discovery and candidate gates. Classes whose roots hold hundreds
	// of linked worktrees share one administrative repository; enumerating it
	// per directory spent the class deadline before any gate could run.
	registry *vcs.RegistryCache
	// delivered answers merged-work containment for the sync gate, from live
	// prescribed-remote evidence, without fetching. Nil unless the class
	// prescribes vcs_synced.merged_work.
	delivered *deliveredProbe
}

type evaluatedCandidate struct {
	candidate Candidate
	safe      bool
	pinned    bool
}

type candidateResult struct {
	admissionCode string
	candidate     evaluatedCandidate
	err           error
	report        Report
}

// TrackedStateCache shares the immutable tracked-content result for a
// worktree across storage classes in one planning pass. Artifact classes often
// inspect the same worktree; repeating `git status` once per class made an
// unattended run spend most of its budget in duplicate subprocesses. The
// cache is per invocation, so a later run always rechecks live state. Probes
// for different worktrees remain concurrent; a same-key probe is coalesced.
// A cancelled or deadline-exhausted probe is not stored: that result is a
// property of the caller, not of the worktree.
type TrackedStateCache struct {
	mu      sync.Mutex
	states  map[string]vcs.TrackedState
	pending map[string]*trackedStateProbe
}

type trackedStateProbe struct {
	done chan struct{}
}

func NewTrackedStateCache() *TrackedStateCache {
	return &TrackedStateCache{states: map[string]vcs.TrackedState{}, pending: map[string]*trackedStateProbe{}}
}

func (c *TrackedStateCache) inspect(ctx context.Context, path string) vcs.TrackedState {
	if c == nil {
		return vcs.InspectTrackedContext(ctx, path)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		c.mu.Lock()
		if state, ok := c.states[path]; ok {
			c.mu.Unlock()
			return state
		}
		if probe, ok := c.pending[path]; ok {
			c.mu.Unlock()
			select {
			case <-probe.done:
				if ctx.Err() != nil {
					return vcs.InspectTrackedContext(ctx, path)
				}
				continue
			case <-ctx.Done():
				return vcs.InspectTrackedContext(ctx, path)
			}
		}
		probe := &trackedStateProbe{done: make(chan struct{})}
		c.pending[path] = probe
		c.mu.Unlock()
		state := vcs.InspectTrackedContext(ctx, path)
		c.mu.Lock()
		delete(c.pending, path)
		if ctx.Err() == nil {
			c.states[path] = state
		}
		close(probe.done)
		c.mu.Unlock()
		return state
	}
}

func Evaluate(name string, class config.Class, now time.Time) Report {
	return EvaluateContext(context.Background(), name, class, now, nil)
}

// EvaluateContext evaluates one class under a class-wide deadline. Individual
// authority calls and filesystem walks retain their own shorter bounds, so a
// caller cannot accidentally reset the class deadline for every candidate.
func EvaluateContext(parent context.Context, name string, class config.Class, now time.Time, pressures ...*PressureEvidence) Report {
	var pressure *PressureEvidence
	if len(pressures) > 0 {
		pressure = pressures[0]
	}
	return EvaluateContextWithCache(parent, name, class, now, pressure, nil)
}

// EvaluateContextWithCache is EvaluateContext with an invocation-scoped cache
// for tracked-state probes shared by concurrently evaluated classes.
type GeneratedFixtureGate func(context.Context, string, []config.GeneratedFixtureProof) (bool, string)

// WorktreeIgnoredContentGate inspects ignored bytes and any prescribed primary
// copies afresh. It is not cached by judgment's local state digest.
type WorktreeIgnoredContentGate func(context.Context, string, bool) (bool, string)

// WorktreeActivityGate observes process cwd and open handles.
type WorktreeActivityGate func(context.Context, string) (bool, string)

func EvaluateContextWithCache(parent context.Context, name string, class config.Class, now time.Time, pressure *PressureEvidence, trackedCache *TrackedStateCache, fixtureGates ...GeneratedFixtureGate) Report {
	var fixtureGate GeneratedFixtureGate
	if len(fixtureGates) > 0 {
		fixtureGate = fixtureGates[0]
	}
	return evaluateContextWithGates(parent, name, class, now, pressure, trackedCache, fixtureGate, nil, nil, false)
}

// EvaluateContextWithAdmissionGates adds native read assurances used by CLI
// evaluation. A missing ignored-content reader visibly withholds registered
// whole-worktree admissions, so blocked large roots cannot spend plan quotas.
func EvaluateContextWithAdmissionGates(parent context.Context, name string, class config.Class, now time.Time, pressure *PressureEvidence, trackedCache *TrackedStateCache, fixtureGate GeneratedFixtureGate, ignoredGate WorktreeIgnoredContentGate, activityGates ...WorktreeActivityGate) Report {
	var activityGate WorktreeActivityGate
	if len(activityGates) != 0 {
		activityGate = activityGates[0]
	}
	return evaluateContextWithGates(parent, name, class, now, pressure, trackedCache, fixtureGate, ignoredGate, activityGate, true)
}

func evaluateContextWithGates(parent context.Context, name string, class config.Class, now time.Time, pressure *PressureEvidence, trackedCache *TrackedStateCache, fixtureGate GeneratedFixtureGate, ignoredGate WorktreeIgnoredContentGate, activityGate WorktreeActivityGate, nativeAdmission bool) (report Report) {
	started := time.Now()
	timingStarted := started
	defer func() {
		report.EvaluationStartedAt = timingStarted.UTC().Format(time.RFC3339Nano)
		report.EvaluationEndedAt = time.Now().UTC().Format(time.RFC3339Nano)
		report.EvaluationDurationSeconds = time.Since(timingStarted).Seconds()
	}()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(withGitGarbageCache(parent), evaluationTimeout(class))
	defer cancel()
	report = Report{Name: name, State: "healthy", EvidenceSample: []Evidence{}, Candidates: []Candidate{}, Retained: []Candidate{}, vanishedPaths: map[string]struct{}{}, encounteredGitDirs: map[string]struct{}{}, candidateWorktrees: map[string]string{}, trackedStates: map[string]vcs.TrackedState{}}
	if class.Handler == "worktree_reclaim" {
		report.registry = vcs.NewRegistryCache()
		if !class.EphemeralReclaim() && class.VcsSynced != nil && class.VcsSynced.MergedWork != nil {
			report.delivered = newDeliveredProbe(class.VcsSynced.Remote, judgment.CompletionOptions{
				PatchEquivalence: class.VcsSynced.MergedWork.PatchEquivalence,
				GitHubPulls:      class.VcsSynced.MergedWork.GitHubPulls,
			})
		}
	}
	ageSelection := SelectAge(class, pressure)
	if pressure != nil {
		report.Pressure = pressure
		report.AgeSelection = &ageSelection
	}
	report.SelectorDigest = selectorDigest(class)
	if err := validateGlobs(class); err != nil {
		report.State = "drift"
		report.Assertions = append(report.Assertions, Assertion{"selector_evaluable", true, err.Error(), "failed"})
		return report
	}
	report.Assertions = append(report.Assertions, Assertion{"selector_evaluable", true, true, "passed"})

	var matched []string
	seen := map[string]bool{}
	for _, root := range class.Roots {
		shared, sharing := sharedDiscoveryFrom(parent, name, root)
		if err := ctx.Err(); err != nil && !sharing {
			markContextFailure(&report, err)
			// Later roots may carry a prepared shared failure which every
			// participating class must report, even after the parent expired.
			continue
		}
		rr := RootReport{Path: root.Path, Status: "present", ExclusionCoverage: "not_observed"}
		if sharing {
			if shared.started.Before(timingStarted) {
				timingStarted = shared.started
			}
			report.DiscoveryDurationSeconds += shared.duration.Seconds()
			report.DiscoveryEntriesVisited += shared.entries
			report.DiscoveryDirectoriesVisited += shared.directories
			rr.DiscoveryDirectoriesProcessed = &shared.processed
			if shared.pendingKnown {
				rr.DiscoveryPendingDirectories = &shared.pending
			}
			rr.DiscoveryGroupID = shared.group
			rr.DiscoveryBudgetSeconds = shared.budget.Seconds()
			rr.DiscoveryReaders = shared.readers
		}
		excludedBefore := report.excludedEntries
		info, err := os.Stat(root.Path)
		if err != nil {
			rr.Error = err.Error()
			if os.IsNotExist(err) && (root.Optional || class.Coverage.AllowNoMatches != nil) {
				rr.Status = "absent_allowed"
				rr.DiscoveryComplete = true
				addEvidence(&report, root.Path, rr.Status, rr.Error)
			} else if errors.Is(err, fs.ErrNotExist) {
				rr.Status, report.State = "missing", "drift"
			} else {
				rr.Status, report.State = "indeterminate", "indeterminate"
			}
			report.Roots = append(report.Roots, rr)
			continue
		}
		if !info.IsDir() {
			rr.Status, rr.Error, report.State = "invalid", "root is not a directory", "drift"
			report.Roots = append(report.Roots, rr)
			continue
		}
		if sharing && shared.err != nil {
			rr.Status, report.State = "indeterminate", "indeterminate"
			rr.Error = explainBoundError("discovery", shared.err).Error()
			rr.ExclusionCoverage = "visited_entries_only"
			report.Roots = append(report.Roots, rr)
			continue
		}
		discoveryStarted := time.Now()
		var found []string
		if sharing {
			found, err = shared.copyTo(&report)
		} else if schedule := scheduleFrom(parent); schedule != nil {
			rr.DiscoveryBudgetSeconds = discoveryBudget(class).Seconds()
			discoveryCtx, stop := context.WithTimeout(ctx, discoveryBudget(class))
			found, err = schedule.discover(discoveryCtx, root, class, &report)
			stop()
		} else if class.HandlerParameters.Discovery.Mode == "staged_worktrees" {
			found, err = discoverStaged(ctx, root, class, &report)
		} else if class.HandlerParameters.Discovery.Mode == "linked_worktrees" {
			found, err = discoverLinked(ctx, root, class, &report)
		} else {
			found, err = discoverBounded(ctx, root, class, &report)
		}
		if !sharing {
			report.DiscoveryDurationSeconds += time.Since(discoveryStarted).Seconds()
		}
		if err != nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
			if schedule := scheduleFrom(parent); schedule != nil {
				schedule.MarkDiscoveryLimited()
			}
		}
		rr.DiscoveryComplete = err == nil
		rr.ExcludedEntries = report.excludedEntries - excludedBefore
		rr.ExclusionCoverage = "visited_entries_only"
		if err != nil {
			var limit *boundedfs.LimitError
			entriesOverflow := false
			if errors.As(err, &limit) {
				rr.Budget = &TraversalEvidence{Phase: "discovery", LimitError: limit}
				entriesOverflow = boundedfs.EntryLimit(err)
			}
			err = explainBoundError("discovery", err)
			rr.Error = err.Error()
			if entriesOverflow {
				// Entry overflow is landfill scale (boundedfs.EntryLimit),
				// not a loop or a malformed layout. Keep the walked prefix
				// and report the root truncated; refusing the class let one
				// huge root hide every healthy sibling on every run. Depth
				// overflow still refuses the class, and judged evaluation
				// still stops on report.Truncated.
				report.Truncated = true
				// Auto reports presence separately from discovery coverage.
				// Its root schema carries the limit in Budget and DiscoveryComplete.
				if scheduleFrom(parent) == nil {
					rr.Status = "truncated"
				}
			} else {
				rr.Status, report.State = "indeterminate", "indeterminate"
			}
		}
		report.Roots = append(report.Roots, rr)
		for _, path := range found {
			if !seen[path] {
				seen[path] = true
				matched = append(matched, path)
			}
		}
	}
	if class.HandlerParameters.Discovery.Mode == "linked_worktrees" && scheduleFrom(parent) == nil {
		reportOutsideScope(ctx, class, &report)
	}
	sort.Strings(matched)
	selectable := make([]string, 0, len(matched))
	for _, path := range matched {
		if err := ctx.Err(); err != nil {
			markContextFailure(&report, err)
			break
		}
		if reason := unselectableReason(path, class); reason != "" {
			addEvidence(&report, path, "unselectable", reason)
			continue
		}
		if class.MinSizeBytes > 0 {
			size, err := candidateSizeContext(ctx, path, &report)
			if err != nil {
				report.sizeIncomplete = true
				if recordVanished(&report, path, err) {
					continue
				}
				addEvidence(&report, path, "indeterminate", err.Error())
				continue
			}
			if size < class.MinSizeBytes {
				continue
			}
		}
		if len(class.EntryTypes) > 0 {
			ok, err := matchesEntryType(path, class.EntryTypes)
			if err != nil {
				report.sizeIncomplete = true
				if recordVanished(&report, path, err) {
					continue
				}
				addEvidence(&report, path, "indeterminate", err.Error())
				continue
			}
			if !ok {
				continue
			}
		}
		selectable = append(selectable, path)
	}
	report.MatchedCandidates = len(selectable)
	report.MatchedPaths = selectable

	if schedule := scheduleFrom(parent); schedule != nil && class.Retention == nil && len(class.HandlerParameters.SubActions) == 0 {
		selectable = schedule.Select(name, selectable)
		selected := make(map[string]bool, len(selectable))
		for _, path := range selectable {
			selected[path] = true
		}
		for _, path := range report.MatchedPaths {
			if !selected[path] {
				retain(&report, Candidate{Path: path, Identifier: filepath.Base(path), Reason: "evaluation_deferred: resumable candidate window"})
			}
		}
	}

	// One document per class evaluation, not one per candidate: gating is
	// candidate-atomic, so the run must not be able to see the authority change
	// its mind between the first candidate and the last.
	var probe *claims.Probe
	if err := ctx.Err(); err != nil {
		markContextFailure(&report, err)
	} else {
		probe = askClaimAuthority(class, ObservationTime(parent, now.Add(time.Since(started))), &report)
	}

	// Artifact candidates in one staged worktree share their tracked-state
	// result. Resolve those probes before the worker pool starts so the map is
	// immutable while candidates are evaluated concurrently. Linked worktrees
	// that are not destroy-scoped use the same cache and must be populated here
	// too: evaluateCandidate never writes the shared map.
	if class.Judgment != nil && !class.EphemeralReclaim() {
		p := JudgmentProbe(class, now)
		report.judgment = &p
	}
	if schedule := scheduleFrom(parent); schedule != nil {
		prefetchCtx, stopPrefetch := context.WithTimeout(ctx, evaluationTimeout(class)/3)
		prefetchTrackedStates(prefetchCtx, class, selectable, &report, trackedCache)
		prefetchErr := prefetchCtx.Err()
		stopPrefetch()
		if prefetchErr != nil {
			report.Truncated = true
			schedule.MarkLimited()
		}
	} else {
		prefetchTrackedStates(ctx, class, selectable, &report, trackedCache)
	}

	// Candidate gates are independent after the one class-wide claim probe. A
	// bounded worker pool keeps large generated-directory classes from spending
	// their entire deadline on sequential recursive size walks. Results are
	// merged in selectable order below, so evidence and plan ordering stay
	// deterministic.
	results := make([]candidateResult, len(selectable))
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	if workers > 8 {
		workers = 8
	}
	if workers > len(selectable) {
		workers = len(selectable)
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	for n := 0; n < workers; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				path := selectable[index]
				if ctx.Err() == nil {
					if schedule := scheduleFrom(parent); schedule != nil {
						schedule.Started(name, path)
					}
				}
				// candidateWorktrees and trackedStates are read-only after
				// prefetch; vanishedPaths and ActiveClaim outcomes stay worker-local.
				local := Report{judgment: report.judgment, ActiveClaim: cloneClaimProbeReport(report.ActiveClaim), candidateWorktrees: report.candidateWorktrees, trackedStates: report.trackedStates, vanishedPaths: map[string]struct{}{}, registry: report.registry, delivered: report.delivered}
				candidate, safe, pinned, err := evaluateCandidate(ctx, path, class, probe, &local)
				admissionCode := ""
				if err == nil && safe && len(class.GeneratedFixtureProofs) != 0 {
					if fixtureGate == nil {
						safe, candidate.Reason = false, "indeterminate:apply_safety_probe_unavailable: adapter cannot verify generated_fixture_proofs"
					} else {
						safe, candidate.Reason = fixtureGate(ctx, path, class.GeneratedFixtureProofs)
					}
					if !safe {
						admissionCode = admissionRejectionCode(candidate.Reason)
					}
				}
				admissionAge := ageSelection.SelectedMinAgeHours
				if class.Retention != nil && candidate.SizeBytes < int64(class.Retention.SizeFloorMiB*(1<<20)) {
					admissionAge = class.Retention.BelowFloorMinAgeHours
				}
				if err == nil && safe && !pinned && oldEnough(candidate.AgeTime, now, admissionAge) && nativeAdmission && class.EphemeralReclaim() {
					if activityGate == nil {
						safe, candidate.Reason = false, "indeterminate:apply_safety_probe_unavailable: adapter cannot inspect worktree process activity"
					} else {
						safe, candidate.Reason = activityGate(ctx, path)
					}
					if !safe {
						admissionCode = admissionRejectionCode(candidate.Reason)
					}
				}
				if err == nil && safe && !pinned && oldEnough(candidate.AgeTime, now, admissionAge) && nativeAdmission && !class.EphemeralReclaim() && class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree" {
					// A known leftover has no registered Git ignored-file authority.
					// Its separate final leftover safety path remains unchanged.
					leftover, leftoverErr := report.registry.LeftoverContext(ctx, path)
					switch {
					case leftoverErr != nil:
						safe, candidate.Reason = false, "indeterminate:worktree_registration_indeterminate:"+leftoverErr.Error()
						admissionCode = "worktree_registration_indeterminate"
					case leftover:
					case ignoredGate == nil:
						safe, candidate.Reason = false, "indeterminate:worktree_apply_probe_unavailable: adapter cannot inspect ignored worktree content before planning"
						admissionCode = "worktree_apply_probe_unavailable"
					default:
						if passed, reason := ignoredGate(model.WithIgnoredSalvage(ctx, model.IgnoredSalvagePolicy{DiscardDisposable: class.Destroy.IgnoredDisposal == "credentials_and_symlinks", Enabled: class.Destroy.SalvageIgnored, MaxBytes: class.Destroy.SalvageIgnoredMaxBytes}), path, class.Destroy.IgnoredCopiesOf == "primary_worktree"); !passed {
							safe, candidate.Reason = false, reason
							admissionCode = admissionRejectionCode(reason)
						}
					}
				}
				if err == nil && safe && !pinned && oldEnough(candidate.AgeTime, now, admissionAge) {
					if passed, reason, _ := checkJudgedSalvageContent(ctx, path, class); !passed {
						safe, candidate.Reason = false, reason
						admissionCode = admissionRejectionCode(reason)
					}
				}
				results[index] = candidateResult{admissionCode: admissionCode, candidate: evaluatedCandidate{candidate, safe, pinned}, err: err, report: local}
			}
		}()
	}
	for index := range selectable {
		jobs <- index
	}
	close(jobs)
	wg.Wait()

	items := make([]evaluatedCandidate, 0, len(selectable))
	for index, path := range selectable {
		if code := results[index].admissionCode; code != "" {
			if report.AdmissionRejections == nil {
				report.AdmissionRejections = map[string]int{}
			}
			report.AdmissionRejections[code]++
		}
		item, keep := absorbEvaluatedCandidate(&report, path, results[index])
		if keep {
			items = append(items, item)
		}
	}
	if ctx.Err() != nil {
		report.Truncated = true
		if schedule := scheduleFrom(parent); schedule != nil {
			schedule.MarkLimited()
		}
	}
	if err := ctx.Err(); err != nil && !anyCandidateEvaluated(results) {
		// A deadline after nothing finished is "did not look". A deadline
		// after some candidates finished retains only the unfinished ones;
		// refusing the class would discard a completed evaluation.
		markContextFailure(&report, err)
	}

	if class.Retention == nil {
		for _, item := range items {
			if item.safe && !item.pinned && oldEnough(item.candidate.AgeTime, now, ageSelection.SelectedMinAgeHours) {
				admitCandidate(class, item, &report)
			} else if item.safe {
				item.candidate.Reason = firstReason(item.pinned, "exact_pin", "age_below_minimum")
				retain(&report, item.candidate)
			}
		}
	} else {
		applyRetention(class, now, items, &report, ageSelection.SelectedMinAgeHours)
	}
	sort.Slice(report.Candidates, func(i, j int) bool {
		if report.Candidates[i].AgeTime.Equal(report.Candidates[j].AgeTime) {
			return report.Candidates[i].Path < report.Candidates[j].Path
		}
		return report.Candidates[i].AgeTime.Before(report.Candidates[j].AgeTime)
	})
	accountObservedSizes(&report, results)
	report.EligibleCandidates = len(report.Candidates)
	if report.State == "healthy" && report.EligibleCandidates == 0 && withheldOnlyUnevaluable(&report) {
		report.State = "indeterminate"
	}
	coverageAssertions(class, now, &report)
	return report
}

// A measured parent already includes its descendants, even when a scheduled
// cursor evaluates those descendants first. Partial walks and unevaluated
// candidates cannot establish a whole-class total.
func accountObservedSizes(report *Report, results []candidateResult) {
	complete := !report.Truncated && !report.sizeIncomplete && len(results) == report.MatchedCandidates
	measured := make(map[string]struct{})
	for _, result := range results {
		c := result.candidate.candidate
		if !c.AgeTime.IsZero() && c.SizeBytes >= 0 {
			measured[c.Path] = struct{}{}
		}
	}
	for _, result := range results {
		c := result.candidate.candidate
		if hasMeasuredAncestor(c.Path, measured) {
			continue
		}
		if _, ok := measured[c.Path]; !ok || c.SizeBytes > math.MaxInt64-report.ObservedBytes {
			complete = false
			continue
		}
		report.ObservedCandidates++
		complete = complete && c.sizeComplete
		report.ObservedBytes += c.SizeBytes
	}
	report.ObservedSizeComplete = complete
}

func hasMeasuredAncestor(path string, measured map[string]struct{}) bool {
	for dir := filepath.Dir(path); dir != "/" && dir != "."; dir = filepath.Dir(dir) {
		if _, ok := measured[dir]; ok {
			return true
		}
	}
	return false
}

// withheldOnlyUnevaluable is SPEC §11.1 saturation: every matched candidate
// was unevaluable. A sibling that was ineligible, retained, or eligible means
// the class was evaluated and stays healthy.
func withheldOnlyUnevaluable(report *Report) bool {
	if report.MatchedCandidates == 0 || len(report.Withheld) == 0 {
		return false
	}
	for _, candidate := range report.Withheld {
		if !strings.HasPrefix(candidate.Reason, "indeterminate:") {
			return false
		}
	}
	return true
}

func explainBoundError(operation string, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, boundedfs.ErrLimit):
		return fmt.Errorf("%s: traversal_limit_exceeded: %w", operation, err)
	case errors.Is(err, boundedexec.ErrOutputLimit):
		return fmt.Errorf("%s: output_overflow: %w", operation, err)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: deadline_exhausted: %w", operation, err)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s: cancelled: %w", operation, err)
	default:
		return fmt.Errorf("%s: %w", operation, err)
	}
}

func markContextFailure(report *Report, err error) {
	if err == nil {
		return
	}
	for _, assertion := range report.Assertions {
		if assertion.Name == "evaluation_complete" && assertion.Status == "failed" {
			return
		}
	}
	reason := explainBoundError("evaluation", err)
	report.State = "indeterminate"
	report.Assertions = append(report.Assertions, Assertion{"evaluation_complete", true, false, "failed"})
	addEvidence(report, report.Name, "indeterminate", reason.Error())
}

// excludedByRoot applies the same scope exclusions before every discovery mode
// inspects a candidate or traverses its descendants.
func excludedByRoot(root config.Root, path string, entry fs.DirEntry, report *Report) (excluded bool, err error) {
	defer func() {
		if excluded && err == nil && report != nil {
			report.excludedEntries++
		}
	}()

	if contains(root.ExcludeNames, entry.Name()) {
		return true, nil
	}
	matched, err := matchesAnyGlob(root.ExcludeGlobs, entry.Name())
	if err != nil || matched {
		return matched, err
	}
	if entry.IsDir() {
		return containsAnyMarker(path, root.ExcludeMarkers)
	}
	return false, nil
}

func discoverBounded(ctx context.Context, root config.Root, class config.Class, report *Report) ([]string, error) {
	var matches []string
	err := boundedfs.Walk(ctx, root.Path, maxTraversalEntries, root.MaxDepth, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path != root.Path && recordVanished(report, path, walkErr) {
				return nil
			}
			return walkErr
		}
		recordDiscoveryVisit(report, entry)
		if path == root.Path {
			return nil
		}
		rel, err := filepath.Rel(root.Path, path)
		if err != nil {
			return err
		}
		depth := pathDepth(rel)
		if excluded, err := excludedByRoot(root, path, entry, report); err != nil || excluded {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if depth > root.MaxDepth {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		report.DiscoveredCandidates++
		reportProgress(ctx, "discovered", path)
		matched, err := selectorMatches(path, entry.Name(), entry.IsDir(), depth == 1 && root.AllChildren, class)
		if err != nil {
			return err
		}
		if matched {
			matches = append(matches, path)
			if class.HandlerParameters.Discovery.PruneAtMatch && entry.IsDir() {
				return filepath.SkipDir
			}
		}
		return nil
	})
	return matches, err
}

func discoverStaged(ctx context.Context, root config.Root, class config.Class, report *Report) ([]string, error) {
	d := class.HandlerParameters.Discovery
	if d.WorktreeMarker == "" || len(d.ArtifactNames) == 0 || d.WorktreeMaxDepth < 0 || d.ArtifactMaxDepth < 0 {
		return nil, fmt.Errorf("invalid staged discovery parameters")
	}
	if report.candidateWorktrees == nil {
		report.candidateWorktrees = map[string]string{}
	}
	var worktrees []string
	err := boundedfs.Walk(ctx, root.Path, maxTraversalEntries, d.WorktreeMaxDepth, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path != root.Path && recordVanished(report, path, walkErr) {
				return nil
			}
			return walkErr
		}
		recordDiscoveryVisit(report, entry)
		if path == root.Path {
			return nil
		}
		if excluded, err := excludedByRoot(root, path, entry, report); err != nil || excluded {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root.Path, path)
		depth := pathDepth(rel)
		if depth > d.WorktreeMaxDepth {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			_, submodule, err := vcs.WorktreeGitFileContext(ctx, path)
			if err != nil {
				return err
			}
			if submodule {
				return filepath.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(path, d.WorktreeMarker)); err == nil {
				worktrees = append(worktrees, path)
				reportProgress(ctx, "discovery_worktree", path)
				return filepath.SkipDir
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(worktrees)
	type worktreeResult struct {
		matches []string
		report  Report
		err     error
	}
	results := make([]worktreeResult, len(worktrees))
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	if workers > 8 {
		workers = 8
	}
	if workers > len(worktrees) {
		workers = len(worktrees)
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	for n := 0; n < workers; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				worktree := worktrees[index]
				// Worker-private maps: candidateWorktrees and vanishedPaths are
				// merged in worktree order after Wait, never shared across workers.
				local := Report{candidateWorktrees: map[string]string{}, vanishedPaths: map[string]struct{}{}}
				var matches []string
				err := boundedfs.Walk(ctx, worktree, maxTraversalEntries, d.ArtifactMaxDepth, func(path string, entry fs.DirEntry, walkErr error) error {
					if walkErr != nil {
						if path != worktree && recordVanished(&local, path, walkErr) {
							return nil
						}
						return walkErr
					}
					recordDiscoveryVisit(&local, entry)
					if path == worktree {
						return nil
					}
					if excluded, err := excludedByRoot(root, path, entry, &local); err != nil || excluded {
						if err != nil {
							return err
						}
						if entry.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					if entry.IsDir() {
						if seedingArtifactName(entry.Name(), d.ArtifactNames) {
							return filepath.SkipDir
						}
						linked, submodule, err := vcs.WorktreeGitFileContext(ctx, path)
						if err != nil {
							return err
						}
						if linked || submodule {
							return filepath.SkipDir
						}
					}
					rel, _ := filepath.Rel(worktree, path)
					if rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
						if entry.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					depth := pathDepth(rel)
					if depth > d.ArtifactMaxDepth {
						if entry.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					if entry.IsDir() && contains(d.ArtifactNames, entry.Name()) {
						local.DiscoveredCandidates++
						reportProgress(ctx, "discovered", path)
						matches = append(matches, path)
						local.candidateWorktrees[path] = worktree
						if d.PruneAtArtifactMatch {
							return filepath.SkipDir
						}
					}
					return nil
				})
				results[index] = worktreeResult{matches: matches, report: local, err: err}
			}
		}()
	}
	for index := range worktrees {
		jobs <- index
	}
	close(jobs)
	wg.Wait()
	var matches []string
	for _, result := range results {
		report.DiscoveryEntriesVisited += result.report.DiscoveryEntriesVisited
		report.DiscoveryDirectoriesVisited += result.report.DiscoveryDirectoriesVisited
		if result.err != nil {
			return nil, result.err
		}
		matches = append(matches, result.matches...)
		report.DiscoveredCandidates += result.report.DiscoveredCandidates
		report.excludedEntries += result.report.excludedEntries
		for path, worktree := range result.report.candidateWorktrees {
			report.candidateWorktrees[path] = worktree
		}
		for path := range result.report.vanishedPaths {
			recordVanished(report, path, fs.ErrNotExist)
		}
	}
	return matches, nil
}

// ephemeralDiscoveryScope rechecks the bounded traversal that selected a
// directory before a plan can use native force-removal or orphan removal.
func ephemeralDiscoveryScope(ctx context.Context, path string, class config.Class) (bool, error) {
	if unselectableReason(path, class) != "" {
		return false, nil
	}
	for _, root := range class.Roots {
		base := filepath.Clean(root.Path)
		rel, err := filepath.Rel(base, path)
		if err != nil || rel == "." || !filepath.IsLocal(rel) || pathDepth(rel) > class.HandlerParameters.Discovery.WorktreeMaxDepth {
			continue
		}
		allowed := true
		for dir := filepath.Clean(path); dir != base; dir = filepath.Dir(dir) {
			info, err := os.Lstat(dir)
			if err != nil {
				return false, err
			}
			excluded, err := excludedByRoot(root, dir, fs.FileInfoToDirEntry(info), nil)
			if err != nil {
				return false, err
			}
			if !info.IsDir() || excluded {
				allowed = false
				break
			}
			if dir != path {
				linked, submodule, err := vcs.WorktreeGitFileContext(ctx, dir)
				if err != nil {
					return false, err
				}
				if linked || submodule {
					allowed = false
					break
				}
			}
		}
		if allowed {
			return true, nil
		}
	}
	return false, nil
}

func discoverLinked(ctx context.Context, root config.Root, class config.Class, report *Report) ([]string, error) {
	maxDepth := class.HandlerParameters.Discovery.WorktreeMaxDepth
	var matched []string
	err := boundedfs.Walk(ctx, root.Path, maxTraversalEntries, maxDepth, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path != root.Path && recordVanished(report, path, walkErr) {
				return nil
			}
			return walkErr
		}
		recordDiscoveryVisit(report, entry)
		if path == root.Path {
			return nil
		}
		if excluded, err := excludedByRoot(root, path, entry, report); err != nil || excluded {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root.Path, path)
		if pathDepth(rel) > maxDepth {
			return filepath.SkipDir
		}
		linked, submodule, err := vcs.WorktreeGitFileContext(ctx, path)
		if err != nil {
			// A deadline on this path is not a class failure. Retain it and
			// keep discovering siblings; an unseen tree is not deleted.
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				addEvidence(report, path, "worktree_indeterminate", err.Error())
				return filepath.SkipDir
			}
			return err
		}
		if submodule {
			return filepath.SkipDir
		}
		if !linked {
			return nil
		}
		report.DiscoveredCandidates++
		reportProgress(ctx, "discovered", path)
		if class.EphemeralReclaim() {
			matched = append(matched, path)
			return filepath.SkipDir
		}
		registered, err := report.registry.ContainsContext(ctx, path)
		if err != nil {
			// One unreadable registry must not refuse every sibling. The path
			// is not matched, so it cannot be planned.
			addEvidence(report, path, "worktree_indeterminate", err.Error())
			return filepath.SkipDir
		}
		if !registered {
			addEvidence(report, path, "worktree_unregistered", "registry does not claim this path")
			matched = append(matched, path)
			return filepath.SkipDir
		}
		// Only a confirmed candidate supplies a repository for scope observation.
		// A stale .git pointer is already classified as unregistered above.
		if gitDir, err := vcs.AdminDirContext(ctx, path); err == nil {
			if common, err := vcs.CommonGitDirContext(ctx, gitDir); err == nil {
				report.encounteredGitDirs[common] = struct{}{}
			} else {
				report.encounteredGitDirs[gitDir] = struct{}{}
			}
		}
		matched = append(matched, path)
		return filepath.SkipDir
	})
	return matched, err
}

func reportOutsideScope(ctx context.Context, class config.Class, report *Report) {
	roots := make([]string, 0, len(class.Roots))
	for _, root := range class.Roots {
		roots = append(roots, root.Path)
	}
	seen := map[string]bool{}
	gitDirs := make([]string, 0, len(report.encounteredGitDirs))
	for gitDir := range report.encounteredGitDirs {
		gitDirs = append(gitDirs, gitDir)
	}
	sort.Strings(gitDirs)
	for _, gitDir := range gitDirs {
		if err := ctx.Err(); err != nil {
			markContextFailure(report, err)
			return
		}
		listed, err := vcs.ListRegisteredContext(ctx, gitDir)
		if err != nil {
			report.State = "indeterminate"
			addEvidence(report, gitDir, "worktree_indeterminate", err.Error())
			continue
		}
		for _, path := range listed {
			if seen[path] {
				continue
			}
			seen[path] = true
			if vcs.UnderAnyRoot(path, roots) {
				continue
			}
			addEvidence(report, path, "worktree_outside_scope", "registry names a worktree under no configured root")
		}
	}
}

// seedingArtifactName reports an in-progress copy of a named artifact:
// `.<artifact>.seeding` or `.<artifact>.seeding.<id>`. Matching nested
// artifact names inside that tree is a false discovery, not a class-level
// evaluation failure.
func seedingArtifactName(name string, artifactNames []string) bool {
	for _, artifact := range artifactNames {
		if artifact == "" {
			continue
		}
		prefix := "." + artifact + ".seeding"
		if name == prefix || strings.HasPrefix(name, prefix+".") {
			return true
		}
	}
	return false
}

func selectorMatches(path, name string, isDir, allChildren bool, class config.Class) (bool, error) {
	matched := allChildren
	ok, err := matchesAnyGlob(class.NameGlobs, name)
	if err != nil {
		return false, err
	}
	matched = matched || ok
	if isDir {
		present, err := containsAnyMarker(path, class.DisposableMarkers)
		if err != nil {
			return false, err
		}
		matched = matched || present
	}
	return matched, nil
}

// askClaimAuthority reads the class's prescribed claims document once. A class
// that declares no authority gets a nil probe and asks nothing; a class that
// declares one always gets a probe, because "the authority is not answering" is
// a fact this class must carry into doctor whether or not any candidate got
// far enough to ask it.
func askClaimAuthority(class config.Class, now time.Time, report *Report) *claims.Probe {
	if class.ActiveClaim == nil || class.ActiveClaim.Document == "" {
		return nil
	}
	probe := claims.Ask(class.ActiveClaim.Document, class.ActiveClaim.AuthorityID, now)
	projection := &ClaimProbeReport{
		AuthorityID: class.ActiveClaim.AuthorityID,
		Document:    class.ActiveClaim.Document,
		Protocol:    claims.Protocol,
		Answering:   probe.Answering,
		Reason:      probe.Reason,
		Code:        probe.Code,
		Details:     probe.Details,
		Outcomes:    map[string]int{"passed": 0, "claimed": 0, "indeterminate": 0},
	}
	if probe.Answering {
		projection.GeneratedAt = probe.GeneratedAt.Format(time.RFC3339)
		projection.ExpiresAt = probe.ExpiresAt.Format(time.RFC3339)
		projection.FreshForSecs = int64(probe.FreshFor.Seconds())
		projection.CoverageRoots = probe.Document.CoverageRoots
	}
	report.ActiveClaim = projection
	return &probe
}

func cloneClaimProbeReport(in *ClaimProbeReport) *ClaimProbeReport {
	if in == nil {
		return nil
	}
	out := *in
	out.Outcomes = make(map[string]int, len(in.Outcomes))
	for key, value := range in.Outcomes {
		out.Outcomes[key] = value
	}
	return &out
}

func anyCandidateEvaluated(results []candidateResult) bool {
	for _, result := range results {
		if result.err == nil {
			return true
		}
	}
	return false
}

func mergeCandidateProbe(dst, src *Report) {
	if dst == nil || src == nil {
		return
	}
	if dst.ActiveClaim != nil && src.ActiveClaim != nil {
		for verdict, count := range src.ActiveClaim.Outcomes {
			dst.ActiveClaim.Outcomes[verdict] += count
		}
	}
	for path := range src.vanishedPaths {
		recordVanished(dst, path, fs.ErrNotExist)
	}
}

// absorbEvaluatedCandidate merges one worker's result in selectable order.
// A direct Lstat disappearance is vanished even when the worker's local map
// never recorded the path: evaluateCandidate returns the ENOENT before any
// nested walk can call recordVanished.
func absorbEvaluatedCandidate(report *Report, path string, result candidateResult) (evaluatedCandidate, bool) {
	mergeCandidateProbe(report, &result.report)
	candidate, safe, pinned, err := result.candidate.candidate, result.candidate.safe, result.candidate.pinned, result.err
	if err != nil {
		if recordVanished(report, path, err) {
			return evaluatedCandidate{}, false
		}
		candidate.Reason = "indeterminate:" + err.Error()
		addEvidence(report, path, "indeterminate", err.Error())
		report.Withheld = append(report.Withheld, candidate)
		return evaluatedCandidate{}, false
	}
	item := evaluatedCandidate{candidate, safe, pinned}
	if !safe {
		addEvidence(report, path, "ineligible", candidate.Reason)
		report.Withheld = append(report.Withheld, candidate)
		if strings.HasPrefix(candidate.Reason, "vcs_clean:") || strings.HasPrefix(candidate.Reason, "vcs_synced:") || strings.HasPrefix(candidate.Reason, "active_claim:") || strings.HasPrefix(candidate.Reason, "needs_judgment:") || strings.HasPrefix(candidate.Reason, "judgment_state_changed:") {
			report.Retained = append(report.Retained, candidate)
			addEvidence(report, path, "retained", candidate.Reason)
		}
	}
	return item, true
}

func prefetchTrackedStates(ctx context.Context, class config.Class, selectable []string, report *Report, cache *TrackedStateCache) {
	if !usesTrackedStateCache(class) {
		return
	}
	if report.trackedStates == nil {
		report.trackedStates = map[string]vcs.TrackedState{}
	}
	seen := map[string]struct{}{}
	for _, path := range selectable {
		if ctx.Err() != nil {
			break
		}
		probePath := trackedProbePath(path, report)
		if _, ok := seen[probePath]; ok {
			continue
		}
		seen[probePath] = struct{}{}
		if _, ok := report.trackedStates[probePath]; !ok {
			if schedule := scheduleFrom(ctx); schedule != nil {
				schedule.Started(report.Name, path)
			}
			report.trackedStates[probePath] = cache.inspect(ctx, probePath)
		}
	}
}

func usesTrackedStateCache(class config.Class) bool {
	mode := class.HandlerParameters.Discovery.Mode
	if mode != "staged_worktrees" && mode != "linked_worktrees" {
		return false
	}
	return class.Destroy == nil || class.Destroy.Scope != "worktree"
}

func trackedProbePath(path string, report *Report) string {
	if report != nil && report.candidateWorktrees != nil {
		if worktree := report.candidateWorktrees[path]; worktree != "" {
			return worktree
		}
	}
	return path
}

func cachedTrackedState(ctx context.Context, probePath string, report *Report) vcs.TrackedState {
	if report != nil && report.trackedStates != nil {
		if state, ok := report.trackedStates[probePath]; ok {
			return state
		}
	}
	return vcs.InspectTrackedContext(ctx, probePath)
}

func evaluateCandidate(ctx context.Context, path string, class config.Class, probe *claims.Probe, report *Report) (Candidate, bool, bool, error) {
	candidateCtx, cancel := context.WithTimeout(ctx, candidateEvaluationTimeout)
	defer cancel()
	ctx = candidateCtx
	c := Candidate{Path: path, Identifier: filepath.Base(path)}
	if err := ctx.Err(); err != nil {
		return c, false, false, explainBoundError("candidate evaluation", err)
	}
	pathInfo, err := os.Lstat(path)
	if err != nil {
		if report != nil {
			recordVanished(report, path, err)
		}
		return c, false, false, err
	}
	// The protect marker is the operator's explicit pin: it is judged first so
	// its reason is never masked by derived state, and so a pinned candidate
	// never costs a subprocess or a remote query.
	if pathInfo.IsDir() {
		marker, err := CandidateProtectionMarker(ctx, path, class)
		if err != nil {
			return c, false, false, err
		}
		if marker != "" {
			c.Reason = "protect_marker:" + marker
			return c, false, false, nil
		}
	}
	if class.EphemeralReclaim() {
		for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
			present, err := markerPresent(dir, "DISK_SPACE_KEEP")
			if err != nil {
				return c, false, false, err
			}
			if present {
				c.Reason = "protect_marker:DISK_SPACE_KEEP"
				return c, false, false, nil
			}
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	// Liveness is asked before the version-control gates and after the operator's
	// pin. Two reasons: "an agent is working in it right now" is the answer an
	// operator most needs to read, and it would otherwise be masked by whatever
	// a live worktree happens to look like to git; and running status and
	// remote-containment probes inside a worktree an agent is actively writing
	// to is contention this class has no reason to cause.
	if probe != nil {
		answer := probe.Evaluate(path)
		report.ActiveClaim.Outcomes[string(answer.Verdict)]++
		if answer.Verdict != claims.Passed {
			c.Reason = "active_claim:" + string(answer.Verdict) + ":"
			if answer.Code != "" {
				c.Reason += answer.Code + ":"
			}
			c.Reason += answer.Reason
			return c, false, false, nil
		}
	}
	potentialAdmission := class.Judgment == nil
	if class.EphemeralReclaim() {
		goto afterVersionControl
	}
	if class.Judgment != nil && contains(class.ExactPins, c.Identifier) {
		c.Reason = "exact_pin"
		return c, false, false, nil
	}
	if discoveryOnly(ctx) && class.Judgment != nil {
		c.AgeTime = pathInfo.ModTime()
		c.Reason = "needs_judgment: host evidence refresh"
		if report.judgment != nil && report.judgment.Evaluate(path).Decision == "reclaim" {
			if ok, reason := judgmentGate(ctx, path, *report.judgment); ok {
				c.Reason = "eligible"
			} else {
				c.Reason = reason
			}
		}
		return c, false, false, nil
	}
	// Preservation probes cannot admit a tree whose judgment already withholds
	// it. Defer their tracked-attribute/status work until a current reclaim
	// verdict could be consumed; every potential admission and final remover
	// still performs the full guard. This avoids probing an entire large class
	// before judge's bounded evidence window can even start.
	if class.Judgment != nil && report != nil && report.judgment != nil {
		potentialAdmission = report.judgment.Evaluate(path).Decision == "reclaim"
	}
	if potentialAdmission && class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree" {
		registered, err := report.registry.ContainsContext(ctx, path)
		if err != nil {
			c.Reason = "worktree_registration_indeterminate:" + err.Error()
			return c, false, false, nil
		}
		// Preserve the native leftover path. Registered trees must satisfy the
		// exact same preservation guard as their final remover before judgment
		// or clean-status admission can hide unsupported local state.
		if registered {
			if err := vcs.CheckPatchPreservabilityContext(ctx, path); err != nil {
				c.Reason = "worktree_patch_not_preservable:" + err.Error()
				return c, false, false, nil
			}
		}
	}
	if class.HandlerParameters.Discovery.Mode == "staged_worktrees" || class.HandlerParameters.Discovery.Mode == "linked_worktrees" {
		if class.Judgment != nil {
			// Judgment requires self age, so the directory mtime already read
			// is the age. Carrying it on a withheld candidate lets the judge
			// skip trees no verdict could outlive; admission still re-derives
			// age below and output is unchanged (AgeTime is not serialised).
			c.AgeTime = pathInfo.ModTime()
			if report == nil || report.judgment == nil {
				c.Reason = "needs_judgment:document not inspected"
				return c, false, false, nil
			}
			if ok, reason := judgmentGate(ctx, path, *report.judgment); !ok {
				c.Reason = reason
				return c, false, false, nil
			}
			goto afterVersionControl
		}
		leftover, leftoverErr := report.registry.LeftoverContext(ctx, path)
		if leftoverErr != nil {
			return c, false, false, leftoverErr
		}
		if leftover {
			// Unregistered leftovers cannot be origin-synced or git-removed.
			// Claims, age, and apply-time handle probes still apply.
			goto afterVersionControl
		}

		var clean bool
		var reason string
		var untracked bool
		if class.Destroy != nil && class.Destroy.Scope == "worktree" {
			state := vcs.InspectContext(ctx, path)
			clean, reason, untracked = state.Clean, state.Reason, state.Untracked
		} else {
			// All generated candidates beneath one staged worktree share the
			// same tracked VCS state. Cache that result by worktree so a class
			// with hundreds of dependency directories does not launch one Git
			// subprocess per candidate.
			probePath := trackedProbePath(path, report)
			state := cachedTrackedState(ctx, probePath, report)
			clean, reason = state.Clean, state.Reason
		}
		// Generated-directory classes prove the candidate itself is ignored and
		// contains no tracked paths. A tracked edit elsewhere in the parent
		// worktree is therefore irrelevant to removing this generated tree; the
		// old blanket clean-worktree gate made artifact reclaim permanently
		// ineffective on active branches. Keep blocking operation-in-progress and
		// indeterminate VCS states, and require both candidate-local sentinels
		// before allowing this narrower exception.
		if !clean && !(generatedCandidateMayIgnoreDirtyWorktree(class) && reason == "tracked_modifications") {
			c.Reason = "vcs_clean:" + reason
			return c, false, false, nil
		}
		if class.Destroy != nil && class.Destroy.Scope == "worktree" {
			// Destroying the worktree destroys what git never recorded, so
			// untracked files block here even though artifact reclaim
			// rightly ignores them — unless every untracked path is a
			// configured known artifact (an agent brief, a marker file),
			// which is not unique work and must not keep the tree forever.
			if untracked {
				matcher := vcs.CompileUntrackedMatcher(class.Destroy.IgnorableUntracked)
				if matcher.Empty() {
					c.Reason = "vcs_clean:untracked_present"
					return c, false, false, nil
				}
				paths, untrackedErr := vcs.UntrackedPathsContext(ctx, path)
				if untrackedErr != nil {
					c.Reason = "vcs_clean:untracked_indeterminate:" + untrackedErr.Error()
					return c, false, false, nil
				}
				if !matcher.AllIgnorable(paths) {
					c.Reason = "vcs_clean:untracked_present"
					return c, false, false, nil
				}
				c.gateEvidence = append(c.gateEvidence, fmt.Sprintf("ignorable untracked: %d path(s) matched the configured allowlist", len(paths)))
			}
			remote := ""
			if class.VcsSynced != nil {
				remote = class.VcsSynced.Remote
			}
			verdict := vcs.SyncedContext(ctx, path, remote)
			if verdict.Status != vcs.SyncPassed {
				// A squash or rebase merge delivers the branch's changes to the
				// default branch without preserving its commits, so containment
				// alone keeps such a tree forever. When the class prescribes
				// merged-work detection, a failed containment may still pass on
				// live delivered-work proof; an indeterminate probe never does.
				if verdict.Status != vcs.SyncFailed || report.delivered == nil {
					c.Reason = "vcs_synced:" + string(verdict.Status) + ":" + verdict.Reason
					return c, false, false, nil
				}
				delivered := report.delivered.check(ctx, path)
				if !delivered.ok {
					c.Reason = "vcs_synced:" + string(verdict.Status) + ":" + verdict.Reason + "; merged-work checked: not delivered" + delivered.detail
					return c, false, false, nil
				}
				c.gateEvidence = append(c.gateEvidence, "delivered work: "+delivered.citation)
			}
		}
	}
afterVersionControl:
	for _, name := range class.RequireSentinels {
		ok, detail, err := evaluateSentinel(ctx, path, class, class.Sentinels[name])
		if err != nil {
			return c, false, false, fmt.Errorf("sentinel %s: %w", name, err)
		}
		if !ok {
			c.Reason = "sentinel_failed:" + name + ":" + detail
			return c, false, false, nil
		}
		if detail != "" && (class.Sentinels[name].Type == "enclosing_container_has_file" || class.Sentinels[name].Type == "parent_has_dir" || class.Sentinels[name].Type == "git_object_garbage") {
			c.gateEvidence = append(c.gateEvidence, detail)
		}
	}
	var ageAt time.Time
	var size int64
	if class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree" && class.Age.Source == "self" {
		// A whole-worktree age gate reads only its own directory mtime. Do not
		// turn size estimation into a recursive admission probe. This inode's
		// apparent size is a lower bound; plan/apply retain bounded accounting.
		ageAt, size = pathInfo.ModTime(), pathInfo.Size()
	} else {
		var walked bool
		ageAt, size, walked, err = measureAgeAndSize(ctx, path, class.Age, report)
		if err != nil {
			return c, false, false, err
		}
		if !walked && class.Age.Source != "self" {
			// An age read from part of a tree is not evidence that the tree
			// is idle: the newest change may lie in the part never read. A
			// self age comes from the directory alone, so there an
			// incomplete walk leaves only the size unknown.
			return c, false, false, fmt.Errorf("age walk: traversal_limit_exceeded: the candidate holds more than %d entries, so the newest change inside it is unknown", maxAgeTraversalEntries)
		}
		c.sizeComplete = !report.sizeIncomplete && len(report.vanishedPaths) == 0
	}
	c.AgeTime, c.AgeAt, c.SizeBytes = ageAt, ageAt.UTC().Format(time.RFC3339Nano), size
	pinned := contains(class.ExactPins, c.Identifier)
	return c, true, pinned, nil
}

func generatedCandidateMayIgnoreDirtyWorktree(class config.Class) bool {
	if class.Handler != "worktree_artifacts" {
		return false
	}
	if class.Destroy != nil && class.Destroy.Scope == "worktree" {
		return false
	}
	ignored, trackedEmpty := false, false
	for _, name := range class.RequireSentinels {
		switch class.Sentinels[name].Type {
		case "git_ignored":
			ignored = true
		case "git_tracked_empty":
			trackedEmpty = true
		}
	}
	return ignored && trackedEmpty
}

func unselectableReason(path string, class config.Class) string {
	base := filepath.Base(path)
	for _, name := range class.RequireSentinels {
		sentinel := class.Sentinels[name]
		switch sentinel.Type {
		case "parent_has_dir":
			if _, ok := sentinel.ParentDirsByCandidate[base]; !ok {
				return "sentinel_unmapped:" + name
			}
			continue
		case "parent_has_file", "enclosing_container_has_file":
		default:
			continue
		}
		if _, ok := sentinel.ParentFilesByCandidate[base]; !ok {
			return "sentinel_unmapped:" + name
		}
		if sentinel.Type == "enclosing_container_has_file" {
			if reason := missingRequiredEnclosingContainer(path, class, sentinel, name); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// missingRequiredEnclosingContainer is a lexical negative proof only: a
// required enclosing_container_has_file sentinel can never pass when no
// allowed container basename appears as an ancestor. A hit is not
// eligibility — the original FS walk still decides true, ambiguous,
// symlink, and unknown. Optional sentinels are ignored.
func missingRequiredEnclosingContainer(path string, class config.Class, sentinel config.Sentinel, name string) string {
	if len(sentinel.ContainerNames) == 0 || filepath.Clean(path) != path {
		return ""
	}
	named := make(map[string]struct{}, len(sentinel.ContainerNames))
	for _, container := range sentinel.ContainerNames {
		if container == "" {
			continue
		}
		named[container] = struct{}{}
	}
	if len(named) == 0 {
		return ""
	}
	boundary := lexicalEnclosingBoundary(path, class)
	current := path
	for hops := 0; hops < boundedfs.MaxDepth; hops++ {
		parent := filepath.Dir(current)
		if parent == current {
			return "sentinel_failed:" + name + ":no enclosing container"
		}
		if !literalParentPrefix(parent, current) {
			return ""
		}
		if _, ok := named[filepath.Base(parent)]; ok {
			return ""
		}
		if boundary != "" && !literalParentPrefix(boundary, parent) {
			return "sentinel_failed:" + name + ":no enclosing container"
		}
		current = parent
	}
	// The hop cap keeps the scan finite; a still-unresolved path
	// stays unknown so the original enclosing walk can return true or
	// indeterminate instead of a guessed reject.
	return ""
}

func lexicalEnclosingBoundary(path string, class config.Class) string {
	var boundary string
	for _, root := range class.Roots {
		cleaned := filepath.Clean(root.Path)
		if path != cleaned && !literalParentPrefix(cleaned, path) {
			continue
		}
		if boundary == "" || literalParentPrefix(cleaned, boundary) {
			boundary = cleaned
		}
	}
	return boundary
}

func evaluateSentinel(ctx context.Context, path string, class config.Class, sentinel config.Sentinel) (bool, string, error) {
	switch sentinel.Type {
	case "git_ignored":
		out, code, err := gitContext(ctx, path, "check-ignore", "--quiet", "--", filepath.Base(path))
		_ = out
		if err != nil && code != 1 {
			return false, "", err
		}
		return code == 0, "not ignored", nil
	case "git_tracked_empty":
		out, code, err := gitContext(ctx, path, "ls-files", "--", filepath.Base(path))
		if err != nil || code != 0 {
			return false, "", err
		}
		return len(strings.TrimSpace(string(out))) == 0, "tracked paths present", nil
	case "parent_has_file":
		return evaluateParentHasFile(path, sentinel)
	case "parent_has_dir":
		return evaluateParentHasDir(ctx, path, class, sentinel)
	case "enclosing_container_has_file":
		return evaluateEnclosingContainerHasFile(ctx, path, class, sentinel)
	case "git_object_garbage":
		return evaluateGitObjectGarbage(ctx, path)
	default:
		return false, "", fmt.Errorf("unknown sentinel type %q", sentinel.Type)
	}
}

func evaluateParentHasFile(path string, sentinel config.Sentinel) (bool, string, error) {
	requirements, ok := sentinel.ParentFilesByCandidate[filepath.Base(path)]
	if !ok {
		return false, "candidate has no parent-file rule", nil
	}
	parent := filepath.Dir(path)
	for _, name := range requirements.AllOf {
		present, err := regularFile(filepath.Join(parent, name))
		if err != nil {
			return false, "", err
		}
		if !present {
			return false, "missing " + name, nil
		}
	}
	if len(requirements.AnyOf) > 0 {
		one := false
		for _, name := range requirements.AnyOf {
			present, err := regularFile(filepath.Join(parent, name))
			if err != nil {
				return false, "", err
			}
			one = one || present
		}
		if !one {
			return false, "none of any_of exists", nil
		}
	}
	return true, "parent files present", nil
}

// ponytail: tests lower this to prove a parent over the cap stops at limit+1
// instead of reading the rest. Raise it if a real project parent exceeds it.
// Exceeding the cap is indeterminate, not a pass.
var parentDirListLimit = 4096

func evaluateParentHasDir(ctx context.Context, path string, class config.Class, sentinel config.Sentinel) (bool, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	if filepath.Clean(path) != path {
		return false, "candidate path is not canonical", nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return false, "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, "candidate is a symlink", nil
	}
	if !info.IsDir() {
		return false, "candidate is not a directory", nil
	}
	if !underDeclaredRoots(path, class) {
		return false, "candidate is outside declared roots", nil
	}
	rules, ok := sentinel.ParentDirsByCandidate[filepath.Base(path)]
	if !ok {
		return false, "candidate has no parent-dir rule", nil
	}
	if reason, err := parentDirInsideWorktree(ctx, path, class); err != nil || reason != "" {
		return false, reason, err
	}
	parent := filepath.Dir(path)
	if !literalParentPrefix(parent, path) || !underDeclaredRoots(parent, class) {
		return false, "candidate is outside the worktree", nil
	}
	parentInfo, err := os.Lstat(parent)
	if err != nil {
		return false, "", err
	}
	if parentInfo.Mode()&os.ModeSymlink != 0 {
		return false, "parent is a symlink", nil
	}
	if !parentInfo.IsDir() {
		return false, "parent is not a directory", nil
	}
	entries, err := readParentEntries(ctx, parent, parentDirListLimit)
	if err != nil {
		return false, "", err
	}
	candidateNames := make(map[string]struct{}, len(sentinel.ParentDirsByCandidate))
	for name := range sentinel.ParentDirsByCandidate {
		candidateNames[name] = struct{}{}
	}
	var proved []string
	for _, pattern := range rules.AllOf {
		if err := ctx.Err(); err != nil {
			return false, "", err
		}
		name, reason, err := projectDirForPattern(ctx, parent, path, info, candidateNames, entries, pattern)
		if err != nil || name == "" {
			if err == nil && reason == "" {
				reason = "no project dir"
			}
			return false, reason, err
		}
		proved = append(proved, name)
	}
	if len(rules.AnyOf) > 0 {
		name, reason, err := anyProjectDir(ctx, parent, path, info, candidateNames, entries, rules.AnyOf)
		if err != nil || name == "" {
			return false, reason, err
		}
		proved = append(proved, name)
	}
	return true, fmt.Sprintf("target=%s parent=%s project_dir=%s", path, parent, strings.Join(proved, ",")), nil
}

// readParentEntries reads at most limit+1 names through a directory descriptor
// and returns an error once that bound is crossed, without reading further.
func readParentEntries(ctx context.Context, parent string, limit int) ([]os.DirEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(parent, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), parent)
	defer dir.Close()
	entries := make([]os.DirEntry, 0, 32)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, readErr := dir.ReadDir(128)
		for _, entry := range batch {
			entries = append(entries, entry)
			if len(entries) > limit {
				return nil, fmt.Errorf("parent directory listing exceeded %d entries", limit)
			}
		}
		if readErr == io.EOF || (readErr == nil && len(batch) == 0) {
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
			return entries, nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

func parentDirInsideWorktree(ctx context.Context, path string, class config.Class) (string, error) {
	if class.HandlerParameters.Discovery.Mode != "staged_worktrees" {
		return "parent dir sentinel has no worktree bound", nil
	}
	marker := strings.TrimSpace(class.HandlerParameters.Discovery.WorktreeMarker)
	if marker == "" {
		return "parent dir sentinel has no worktree bound", nil
	}
	maxHops := class.HandlerParameters.Discovery.ArtifactMaxDepth
	if maxHops <= 0 {
		maxHops = boundedfs.MaxDepth
	}
	if maxHops > boundedfs.MaxDepth {
		return "", fmt.Errorf("worktree walk budget %d exceeds boundedfs max depth", maxHops)
	}
	current := path
	for hops := 0; hops < maxHops; hops++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current || !literalParentPrefix(parent, current) || !underDeclaredRoots(parent, class) {
			return "candidate is outside the worktree", nil
		}
		info, err := os.Lstat(parent)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "worktree parent is a symlink", nil
		}
		if !info.IsDir() {
			return "worktree parent is not a directory", nil
		}
		_, err = os.Lstat(filepath.Join(parent, marker))
		if err == nil {
			return "", nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		current = parent
	}
	return "", fmt.Errorf("worktree walk budget exceeded")
}

func anyProjectDir(ctx context.Context, parent, candidatePath string, candidateInfo os.FileInfo, candidateNames map[string]struct{}, entries []os.DirEntry, patterns []string) (string, string, error) {
	fail := "no project dir"
	for _, pattern := range patterns {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		name, reason, err := projectDirForPattern(ctx, parent, candidatePath, candidateInfo, candidateNames, entries, pattern)
		if err != nil {
			return "", "", err
		}
		if name != "" {
			return name, "", nil
		}
		if reason == "project dir is a symlink" || (reason == "project dir is not a directory" && fail != "project dir is a symlink") {
			fail = reason
		} else if reason == "project dir is the candidate" && fail == "no project dir" {
			fail = reason
		} else if reason == "project dir is a sibling candidate" && (fail == "no project dir" || fail == "project dir is the candidate") {
			fail = reason
		}
	}
	return "", fail, nil
}

func projectDirForPattern(ctx context.Context, parent, candidatePath string, candidateInfo os.FileInfo, candidateNames map[string]struct{}, entries []os.DirEntry, pattern string) (string, string, error) {
	sawSymlink := false
	sawFile := false
	sawSelf := false
	sawSibling := false
	candidateBase := filepath.Base(candidatePath)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		name := entry.Name()
		if name == "" || name == "." || name == ".." || name != filepath.Base(name) {
			continue
		}
		matched, err := filepath.Match(pattern, name)
		if err != nil {
			return "", "", err
		}
		if !matched {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return "", "", err
		}
		full := filepath.Join(parent, name)
		if name == candidateBase || full == candidatePath || os.SameFile(info, candidateInfo) {
			sawSelf = true
			continue
		}
		if _, ok := candidateNames[name]; ok {
			sawSibling = true
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			sawSymlink = true
			continue
		}
		if !info.IsDir() {
			sawFile = true
			continue
		}
		if !literalParentPrefix(parent, full) {
			continue
		}
		return name, "", nil
	}
	if sawSymlink {
		return "", "project dir is a symlink", nil
	}
	if sawFile {
		return "", "project dir is not a directory", nil
	}
	if sawSibling {
		return "", "project dir is a sibling candidate", nil
	}
	if sawSelf {
		return "", "project dir is the candidate", nil
	}
	return "", "no project dir", nil
}

func evaluateEnclosingContainerHasFile(ctx context.Context, path string, class config.Class, sentinel config.Sentinel) (bool, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	requirements, ok := sentinel.ParentFilesByCandidate[filepath.Base(path)]
	if !ok {
		return false, "candidate has no enclosing-container rule", nil
	}
	if len(sentinel.ContainerNames) == 0 {
		return false, "sentinel has no container names", nil
	}
	if filepath.Clean(path) != path {
		return false, "candidate path is not canonical", nil
	}
	if !underDeclaredRoots(path, class) {
		return false, "candidate is outside declared roots", nil
	}
	named := make(map[string]struct{}, len(sentinel.ContainerNames))
	for _, name := range sentinel.ContainerNames {
		named[name] = struct{}{}
	}
	maxHops := class.HandlerParameters.Discovery.ArtifactMaxDepth
	if maxHops <= 0 {
		maxHops = boundedfs.MaxDepth
	}
	if maxHops > boundedfs.MaxDepth {
		return false, "", fmt.Errorf("enclosing walk budget %d exceeds boundedfs max depth", maxHops)
	}
	marker := strings.TrimSpace(class.HandlerParameters.Discovery.WorktreeMarker)
	if class.HandlerParameters.Discovery.Mode == "staged_worktrees" && marker == "" {
		return false, "enclosing walk has no worktree bound", nil
	}
	var matches []string
	current := path
	stopped := false
	sawMarker := false
	for hops := 0; hops < maxHops; hops++ {
		if err := ctx.Err(); err != nil {
			return false, "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			stopped = true
			break
		}
		if !literalParentPrefix(parent, current) {
			return false, "enclosing walk escaped the candidate path", nil
		}
		if !underDeclaredRoots(parent, class) {
			return false, "enclosing walk escaped declared roots", nil
		}
		info, err := os.Lstat(parent)
		if err != nil {
			return false, "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, "enclosing parent is a symlink", nil
		}
		if !info.IsDir() {
			return false, "enclosing parent is not a directory", nil
		}
		if _, ok := named[filepath.Base(parent)]; ok {
			matches = append(matches, parent)
		}
		if marker != "" {
			_, err := os.Lstat(filepath.Join(parent, marker))
			if err == nil {
				sawMarker = true
				stopped = true
				break
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return false, "", err
			}
		}
		current = parent
	}
	if !stopped {
		next := filepath.Dir(current)
		if next != current && literalParentPrefix(next, current) {
			return false, "", fmt.Errorf("enclosing walk budget exceeded")
		}
	}
	if marker != "" && !sawMarker {
		return false, "enclosing walk did not reach a worktree marker", nil
	}
	if len(matches) == 0 {
		return false, "no enclosing container", nil
	}
	if len(matches) > 1 {
		return false, "ambiguous enclosing container", nil
	}
	container := matches[0]
	owner := filepath.Dir(container)
	if !literalParentPrefix(owner, container) {
		return false, "enclosing walk escaped the candidate path", nil
	}
	if !underDeclaredRoots(owner, class) {
		return false, "enclosing walk escaped declared roots", nil
	}
	ownerInfo, err := os.Lstat(owner)
	if err != nil {
		return false, "", err
	}
	if ownerInfo.Mode()&os.ModeSymlink != 0 {
		return false, "container parent is a symlink", nil
	}
	if !ownerInfo.IsDir() {
		return false, "container parent is not a directory", nil
	}
	var presentFiles []string
	for _, name := range requirements.AllOf {
		present, err := regularFileLiteral(filepath.Join(owner, name))
		if err != nil {
			return false, "", err
		}
		if !present {
			return false, "missing " + name + " beside enclosing container", nil
		}
		presentFiles = append(presentFiles, name)
	}
	if len(requirements.AnyOf) > 0 {
		one := false
		for _, name := range requirements.AnyOf {
			present, err := regularFileLiteral(filepath.Join(owner, name))
			if err != nil {
				return false, "", err
			}
			if present {
				one = true
				presentFiles = append(presentFiles, name)
			}
		}
		if !one {
			return false, "none of any_of exists beside enclosing container", nil
		}
	}
	return true, fmt.Sprintf("target=%s enclosing_container=%s owner_package=%s sibling_manifest=%s", path, container, owner, strings.Join(presentFiles, ",")), nil
}

func literalParentPrefix(parent, child string) bool {
	if parent == string(filepath.Separator) {
		return filepath.IsAbs(child) && child != parent
	}
	return strings.HasPrefix(child, parent+string(filepath.Separator))
}

func underDeclaredRoots(path string, class config.Class) bool {
	if len(class.Roots) == 0 {
		return true
	}
	for _, root := range class.Roots {
		cleaned := filepath.Clean(root.Path)
		if path == cleaned || literalParentPrefix(cleaned, path) {
			return true
		}
	}
	return false
}

func regularFileLiteral(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return false, nil
		}
		return info.Mode().IsRegular(), nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func gitContext(ctx context.Context, path string, args ...string) ([]byte, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	base := append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-C", filepath.Dir(path)}, args...)
	out, err := boundedexec.Run(ctx, "", append(os.Environ(), "GIT_OPTIONAL_LOCKS=0"), 3*time.Second, gittool.Path, base...)
	if err == nil {
		return out, 0, nil
	}
	var commandErr interface{ ExitCode() int }
	if errors.As(err, &commandErr) {
		return out, commandErr.ExitCode(), err
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, boundedexec.ErrOutputLimit) {
		return out, -1, explainBoundError("git probe", err)
	}
	return out, -1, err
}

// measureAgeAndSize also reports whether the walk reached every entry. A walk
// that reads only size stops at maxTraversalEntries. A walk that reads an age
// from the contents continues to maxAgeTraversalEntries: an age taken from a
// prefix of the tree can be older than the newest change in it. Past that
// bound the age is the newest change among the entries reached.
func measureAgeAndSize(ctx context.Context, path string, policy config.AgePolicy, report *Report) (time.Time, int64, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return time.Time{}, 0, false, err
	}
	newest := info.ModTime()
	if policy.Source == "self" && !info.IsDir() {
		if changed := changestamp.ChangeTime(info); changed.After(newest) {
			newest = changed
		}
		return newest, info.Size(), true, nil
	}
	selfAge := newest
	if changed := changestamp.ChangeTime(info); changed.After(selfAge) {
		selfAge = changed
	}
	var size int64
	// An age exclusion that names a directory excludes the directory's whole
	// subtree, not just its own entry. Matching per-entry alone reads as
	// working while doing nothing: the files that actually carry the recent
	// timestamps sit inside the excluded directory under names the pattern was
	// never written to match. Dogfooded on m4-air, where two 8 GB SwiftPM
	// trees were held permanently young by `.git/modules/...` timestamps in their
	// vendored dependency checkouts — Git's own housekeeping, not a sign the
	// build tree is in use. Exclusions never affect the measured size; the
	// bytes are still there to reclaim.
	var excludedTrees []string
	limit := maxTraversalEntries
	if policy.Source != "self" {
		limit = maxAgeTraversalEntries
	}
	err = boundedfs.Walk(ctx, path, limit, boundedfs.MaxDepth, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if current != path && recordVanished(report, current, walkErr) {
				return nil
			}
			return walkErr
		}
		rel, _ := filepath.Rel(path, current)
		entryInfo, err := entry.Info()
		if err != nil {
			if current != path && recordVanished(report, current, err) {
				return nil
			}
			return err
		}
		size += entryInfo.Size()
		excludedFromAge := current != path && policy.Source == "recursive_excluding" &&
			(matchesAny(policy.ExcludeGlobs, rel, entry.Name()) || withinExcludedTree(rel, excludedTrees))
		if excludedFromAge && entry.IsDir() {
			// WalkDir visits a directory before its children, so recording the
			// prefix here covers everything below it.
			excludedTrees = append(excludedTrees, rel)
		}
		if !excludedFromAge && entryInfo.ModTime().After(newest) {
			newest = entryInfo.ModTime()
		}
		return nil
	})
	if policy.Source == "self" {
		newest = selfAge
	}
	if boundedfs.EntryLimit(err) {
		report.sizeIncomplete = true
		return newest, size, false, nil
	}
	return newest, size, err == nil, err
}

// withinExcludedTree reports whether a walked path sits under a directory an
// age exclusion already matched.
func withinExcludedTree(rel string, excluded []string) bool {
	for _, tree := range excluded {
		if strings.HasPrefix(rel, tree+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func applyRetention(class config.Class, now time.Time, items []evaluatedCandidate, report *Report, minAgeHours float64) {
	retention := class.Retention
	floor := int64(retention.SizeFloorMiB * (1 << 20))
	var above []int
	for i, item := range items {
		if item.safe && !item.pinned && item.candidate.SizeBytes >= floor {
			above = append(above, i)
		}
	}
	sort.Slice(above, func(i, j int) bool {
		a, b := items[above[i]].candidate, items[above[j]].candidate
		if a.AgeTime.Equal(b.AgeTime) {
			return a.Path < b.Path
		}
		return a.AgeTime.After(b.AgeTime)
	})
	keptByRank := map[int]bool{}
	for i := 0; i < len(above) && i < retention.KeepMostRecent; i++ {
		keptByRank[above[i]] = true
	}
	for i, item := range items {
		if !item.safe {
			continue
		}
		reason := ""
		eligible := false
		switch {
		case item.pinned:
			reason = "exact_pin"
		case keptByRank[i]:
			reason = "retained_by_rank"
		case item.candidate.SizeBytes < floor:
			eligible = oldEnough(item.candidate.AgeTime, now, retention.BelowFloorMinAgeHours)
			reason = "below_floor_age"
		default:
			eligible = oldEnough(item.candidate.AgeTime, now, minAgeHours)
			reason = "age_below_minimum"
		}
		if eligible {
			admitCandidate(class, item, report)
		} else {
			item.candidate.Reason = reason
			retain(report, item.candidate)
		}
	}
}

// retain records a candidate this class is keeping for a reason plan can act
// on, and reports it as withheld. Every caller of this is a candidate that
// passed the safety gates; the gate-refused ones join Withheld alone.
func retain(report *Report, candidate Candidate) {
	report.Retained = append(report.Retained, candidate)
	report.Withheld = append(report.Withheld, candidate)
	addEvidence(report, candidate.Path, "retained", candidate.Reason)
}

func admitCandidate(class config.Class, item evaluatedCandidate, report *Report) {
	if class.Eligibility == "review" {
		item.candidate.Reason = "eligibility_review"
		retain(report, item.candidate)
		return
	}
	item.candidate.Reason = "eligible"
	report.Candidates = append(report.Candidates, item.candidate)
	addEvidence(report, item.candidate.Path, "eligible", candidateEvidence(item.candidate, class)...)
}

func coverageAssertions(class config.Class, now time.Time, report *Report) {
	addAssertion(report, "all_roots_present", true, rootsHealthy(report.Roots))
	addAssertion(report, "min_discovered_items", class.Coverage.MinDiscoveredItems, report.DiscoveredCandidates)
	if class.Coverage.AllowNoMatches != nil {
		expires, _ := time.Parse(time.RFC3339, class.Coverage.AllowNoMatches.ExpiresAt)
		valid := now.Before(expires)
		addAssertion(report, "allow_no_matches_not_expired", true, valid)
		report.Assertions = append(report.Assertions, Assertion{"allow_no_matches_exception", map[string]any{"reason": class.Coverage.AllowNoMatches.Reason, "expires_at": class.Coverage.AllowNoMatches.ExpiresAt}, map[string]any{"matched_candidates": report.MatchedCandidates, "evaluated_at": now.UTC().Format(time.RFC3339)}, map[bool]string{true: "passed", false: "failed"}[valid]})
	} else {
		addAssertion(report, "min_matched_items", class.Coverage.MinMatchedItems, report.MatchedCandidates)
	}
	report.CheckEligibleFloor(class.Coverage.MinEligibleItems)
}

// CheckEligibleFloor replaces the original assertion when plan admission
// narrows the evaluated set. Keep the supplied evaluation's slice unchanged.
func (report *Report) CheckEligibleFloor(minimum int) {
	if minimum <= 0 {
		return
	}
	if i := slices.IndexFunc(report.Assertions, func(a Assertion) bool { return a.Name == "min_eligible_items" }); i >= 0 {
		report.Assertions = slices.Delete(slices.Clone(report.Assertions), i, i+1)
	}
	addAssertion(report, "min_eligible_items", minimum, report.EligibleCandidates)
}

func addAssertion(report *Report, name string, expected, actual any) {
	status := "passed"
	switch e := expected.(type) {
	case int:
		if actual.(int) < e {
			status = "failed"
		}
	case bool:
		if actual.(bool) != e {
			status = "failed"
		}
	}
	report.Assertions = append(report.Assertions, Assertion{name, expected, actual, status})
	if status == "failed" && report.State != "indeterminate" {
		report.State = "drift"
	}
}

func selectorDigest(class config.Class) string {
	value := struct {
		HandlerParameters      config.HandlerParameters       `json:"handler_parameters"`
		Roots                  []config.Root                  `json:"roots"`
		NameGlobs              []string                       `json:"name_globs"`
		MinSizeBytes           int64                          `json:"min_size_bytes,omitempty"`
		EntryTypes             []string                       `json:"entry_types,omitempty"`
		ProtectMarkers         []string                       `json:"protect_markers"`
		DisposableMarkers      []string                       `json:"disposable_markers"`
		Sentinels              map[string]config.Sentinel     `json:"sentinels"`
		RequireSentinels       []string                       `json:"require_sentinels"`
		GeneratedFixtureProofs []config.GeneratedFixtureProof `json:"generated_fixture_proofs,omitempty"`
	}{class.HandlerParameters, class.Roots, class.NameGlobs, class.MinSizeBytes, class.EntryTypes, class.ProtectMarkers, class.DisposableMarkers, class.Sentinels, class.RequireSentinels, class.GeneratedFixtureProofs}
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func validateGlobs(class config.Class) error {
	patterns := append([]string{}, class.NameGlobs...)
	patterns = append(patterns, class.Age.ExcludeGlobs...)
	for _, root := range class.Roots {
		patterns = append(patterns, root.ExcludeGlobs...)
	}
	for _, action := range class.HandlerParameters.SubActions {
		patterns = append(patterns, action.RelativeGlobs...)
	}
	for _, pattern := range patterns {
		if _, err := filepath.Match(pattern, "probe"); err != nil {
			return fmt.Errorf("invalid glob %q: %w", pattern, err)
		}
	}
	return nil
}

func matchesAnyGlob(patterns []string, name string) (bool, error) {
	for _, pattern := range patterns {
		ok, err := filepath.Match(pattern, name)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

func markerPresent(dir, marker string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dir, marker))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// CandidateProtectionMarker checks the candidate's pins. Staged worktree
// artifacts also inherit pins from enclosing directories within the managed
// discovery root. The same boundary is derived at evaluation and at apply.
func CandidateProtectionMarker(ctx context.Context, path string, class config.Class) (string, error) {
	boundary := path
	if class.Handler == "worktree_artifacts" && class.HandlerParameters.Discovery.Mode == "staged_worktrees" {
		if root := lexicalEnclosingBoundary(path, class); root != "" {
			boundary = root
		}
	}
	return ProtectionMarkerWithin(ctx, path, boundary, class)
}

// ProtectionMarkerWithin checks a directory and its enclosing directories
// down from boundary. A configured boundary may be an alias for a directory.
// Below it, symlinked or unreadable components cannot prove a pin absent.
// A symlink at the marker name itself is a pin.
func ProtectionMarkerWithin(ctx context.Context, path, boundary string, class config.Class) (string, error) {
	markers := class.ProtectMarkers
	if class.Judgment != nil || class.EphemeralReclaim() {
		markers = append(append([]string{}, markers...), "DISK_SPACE_KEEP")
	}
	if len(markers) == 0 {
		return "", nil
	}
	if !filepath.IsAbs(boundary) || filepath.Clean(boundary) != boundary || filepath.Clean(path) != path ||
		(path != boundary && !literalParentPrefix(boundary, path)) {
		return "", fmt.Errorf("path %s is outside protection boundary %s", path, boundary)
	}
	dirs := []string{path}
	for dir := path; dir != boundary; {
		if len(dirs) > boundedfs.MaxDepth {
			return "", fmt.Errorf("protection boundary %s exceeds depth limit for %s", boundary, path)
		}
		dir = filepath.Dir(dir)
		dirs = append(dirs, dir)
	}
	slices.Reverse(dirs)
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		stat := os.Lstat
		if dir == boundary && dir != path {
			stat = os.Stat
		}
		info, err := stat(dir)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("protection path %s is not a real directory", dir)
		}
		for _, marker := range markers {
			present, err := markerPresent(dir, marker)
			if err != nil || present {
				return marker, err
			}
		}
	}
	return "", nil
}

func containsAnyMarker(dir string, markers []string) (bool, error) {
	for _, marker := range markers {
		present, err := markerPresent(dir, marker)
		if err != nil {
			return false, err
		}
		if present {
			return true, nil
		}
	}
	return false, nil
}

func candidateSizeContext(ctx context.Context, path string, report *Report) (int64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if info.Mode().IsRegular() {
		return info.Size(), nil
	}
	if !info.IsDir() {
		return 0, nil
	}
	// Directory inode size is a filesystem accident (96 B on APFS, 4096 B on
	// ext4). Selection by min_size_bytes is about reclaimable content.
	var size int64
	err = boundedfs.Walk(ctx, path, maxTraversalEntries, boundedfs.MaxDepth, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if current != path && recordVanished(report, current, walkErr) {
				return nil
			}
			return walkErr
		}
		if entry.Type().IsRegular() {
			entryInfo, err := entry.Info()
			if err != nil {
				if current != path && recordVanished(report, current, err) {
					return nil
				}
				return err
			}
			size += entryInfo.Size()
		}
		return nil
	})
	if boundedfs.EntryLimit(err) {
		// Entry overflow is landfill scale, not a measurement failure. A
		// partial byte count is enough for min_size selection, and refusing
		// here would withhold every huge candidate and saturate the class
		// indeterminate (SPEC §11.1) — the same rule apparentTreeBytesContext
		// already applies when planning the delete.
		return size, nil
	}
	return size, err
}

func matchesEntryType(path string, types []string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	mode := info.Mode()
	if mode&os.ModeSymlink != 0 {
		return false, nil
	}
	if mode.IsDir() {
		return contains(types, "directory"), nil
	}
	if mode.IsRegular() {
		return contains(types, "file"), nil
	}
	return false, nil
}

func regularFile(path string) (bool, error) {
	info, err := os.Stat(path)
	if err == nil {
		return info.Mode().IsRegular(), nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func rootsHealthy(roots []RootReport) bool {
	for _, root := range roots {
		// A truncated root is present; its discovery just hit the entry
		// budget, which is recorded on the root and in report.Truncated.
		if root.Status != "present" && root.Status != "truncated" && root.Status != "absent_allowed" {
			return false
		}
	}
	return true
}

func addEvidence(report *Report, path, outcome string, details ...string) {
	evidence := Evidence{path, outcome, details}
	if len(report.EvidenceSample) < evidenceLimit {
		report.EvidenceSample = append(report.EvidenceSample, evidence)
		return
	}
	// A bounded sample must still explain why evaluation could not finish.
	// Ordinary registry/retention facts must not crowd out failure evidence.
	if outcome != "indeterminate" && outcome != "worktree_indeterminate" {
		return
	}
	for i := len(report.EvidenceSample) - 1; i >= 0; i-- {
		old := report.EvidenceSample[i].Outcome
		if old != "indeterminate" && old != "worktree_indeterminate" {
			report.EvidenceSample[i] = evidence
			return
		}
	}
}

func RecordVanished(report *Report, path string, err error) bool {
	if !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if report.vanishedPaths == nil {
		report.vanishedPaths = map[string]struct{}{}
	}
	if _, exists := report.vanishedPaths[path]; exists {
		return true
	}
	report.vanishedPaths[path] = struct{}{}
	report.VanishedCandidates++
	addEvidence(report, path, "vanished", "entry disappeared during evaluation")
	return true
}

func recordVanished(report *Report, path string, err error) bool {
	return RecordVanished(report, path, err)
}

func matchesAny(patterns []string, rel, name string) bool {
	for _, pattern := range patterns {
		if ok, _ := filepath.Match(pattern, name); ok {
			return true
		}
		if ok, _ := filepath.Match(pattern, rel); ok {
			return true
		}
	}
	return false
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func pathDepth(rel string) int {
	return len(strings.Split(filepath.Clean(rel), string(filepath.Separator)))
}
func oldEnough(t, now time.Time, hours float64) bool {
	return !t.After(now.Add(-time.Duration(hours * float64(time.Hour))))
}
func firstReason(condition bool, whenTrue, whenFalse string) string {
	if condition {
		return whenTrue
	}
	return whenFalse
}

func candidateEvidence(candidate Candidate, class config.Class) []string {
	details := []string{
		"safety_gates=passed",
		"required_sentinels=" + strings.Join(class.RequireSentinels, ","),
		"age_source=" + class.Age.Source,
		"age_at=" + candidate.AgeAt,
		fmt.Sprintf("size_bytes=%d", candidate.SizeBytes),
	}
	return append(details, candidate.gateEvidence...)
}

func admissionRejectionCode(reason string) string {
	return strings.TrimSpace(strings.SplitN(strings.TrimPrefix(reason, "indeterminate:"), ":", 2)[0])
}

func recordDiscoveryVisit(report *Report, entry fs.DirEntry) {
	report.DiscoveryEntriesVisited++
	if entry.IsDir() {
		report.DiscoveryDirectoriesVisited++
	}
}

// WithEvaluationMetrics opts a reporting copy into operational timing output.
// It changes serialization only; callers cannot change any safety verdict.
func (r Report) WithEvaluationMetrics() Report {
	r.emitMetrics = true
	return r
}

func (r Report) MarshalJSON() ([]byte, error) {
	type stableReport Report
	if !r.emitMetrics {
		return json.Marshal(stableReport(r))
	}
	return json.Marshal(struct {
		stableReport
		EvaluationMetrics
	}{stableReport(r), r.EvaluationMetrics})
}
