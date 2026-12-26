package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestEvaluateContextCancellationReportsIncomplete(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	report := EvaluateContext(ctx, "cancelled", basicClass(t.TempDir()), time.Now())
	if report.State != "indeterminate" {
		t.Fatalf("state=%q report=%+v", report.State, report)
	}
	if assertionStatus(report.Assertions, "evaluation_complete") != "failed" {
		t.Fatalf("assertions=%+v", report.Assertions)
	}
	if len(report.EvidenceSample) == 0 || !strings.Contains(strings.Join(report.EvidenceSample[0].Details, " "), "cancelled") {
		t.Fatalf("evidence=%+v", report.EvidenceSample)
	}
}

func TestDirection2CatchesTwoOfSeventySixLayoutChange(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 76; i++ {
		name := filepath.Join(worktree, "artifact-"+twoDigits(i))
		if err := os.Mkdir(name, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1, ArtifactNames: []string{"artifact-00", "artifact-01"}, ArtifactMaxDepth: 1, PruneAtArtifactMatch: true}
	class.Coverage = config.Coverage{MinDiscoveredItems: 60, MinMatchedItems: 1}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.DiscoveredCandidates != 2 || report.MatchedCandidates != 2 || report.State != "drift" {
		t.Fatalf("report discovered_candidates=%d matched_candidates=%d state=%s", report.DiscoveredCandidates, report.MatchedCandidates, report.State)
	}
	if assertionStatus(report.Assertions, "min_discovered_items") != "failed" || assertionStatus(report.Assertions, "min_matched_items") != "passed" {
		t.Fatalf("coverage assertions=%+v", report.Assertions)
	}
	if report.Roots[0].Status != "present" {
		t.Fatalf("motivating failure must retain an existing root: %+v", report.Roots)
	}
}

func TestVanishedEntryIsReportedWithoutRelaxingOtherErrors(t *testing.T) {
	report := Report{State: "healthy", EvidenceSample: []Evidence{}}
	vanished := &os.PathError{Op: "lstat", Path: "/tmp/vanished", Err: fs.ErrNotExist}
	if !recordVanished(&report, "/tmp/vanished", vanished) {
		t.Fatal("ENOENT was not classified as a vanished-entry race")
	}
	if report.VanishedCandidates != 1 || report.State != "healthy" || len(report.EvidenceSample) != 1 || report.EvidenceSample[0].Outcome != "vanished" {
		t.Fatalf("report=%+v", report)
	}
	if recordVanished(&report, "/tmp/unreadable", &os.PathError{Op: "lstat", Path: "/tmp/unreadable", Err: fs.ErrPermission}) {
		t.Fatal("permission failure was relaxed as a vanished-entry race")
	}
	if !errors.Is(vanished, fs.ErrNotExist) {
		t.Fatal("fixture must wrap ENOENT")
	}
}

func TestReviewEligibilityNeverAutoAdmits(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "retired-one"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Eligibility = "review"
	class.Roots[0].AllChildren = true
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("review", class, time.Now().Add(time.Second))
	if report.State != "healthy" || report.MatchedCandidates != 1 || report.EligibleCandidates != 0 {
		t.Fatalf("review class must match but not admit: %+v", report)
	}
	if len(report.Retained) != 1 || report.Retained[0].Reason != "eligibility_review" {
		t.Fatalf("review retention=%+v", report.Retained)
	}
}

// Every matched candidate a class does not plan is accounted for by name and
// reason, whichever gate withheld it. Dogfooded on m4-air, where a class
// reporting 29 matched and 12 eligible could name only 4 of the 17 it kept:
// the rest were hard-gate refusals, which plan has no use for and which the
// planning-input list therefore never carried. Retained stays the narrower
// list on purpose — plan prunes sub-actions inside those, and doing that
// inside a target a gate just refused is the bug this separation prevents.
func TestWithheldAccountsForEveryMatchedCandidateAGateRefused(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"held", "pinned", "free"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "held", "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Roots[0].AllChildren = true
	class.ProtectMarkers = []string{"DISK_SPACE_KEEP"}
	class.ExactPins = []string{"pinned"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("mixed", class, time.Now().Add(time.Second))

	// Three matched, one planned: the other two are withheld by two gates that
	// differ in whether plan may still act inside them.
	if report.MatchedCandidates != 3 || report.EligibleCandidates != 1 {
		t.Fatalf("fixture did not produce one eligible of three matched: %+v", report)
	}
	if got := len(report.Withheld); got != report.MatchedCandidates-report.EligibleCandidates {
		t.Fatalf("withheld holds %d candidates, want %d — every matched candidate that is not planned is accounted for",
			got, report.MatchedCandidates-report.EligibleCandidates)
	}
	reasons := map[string]string{}
	for _, candidate := range report.Withheld {
		if candidate.Reason == "" {
			t.Fatalf("withheld candidate %s carries no reason", candidate.Path)
		}
		reasons[filepath.Base(candidate.Path)] = candidate.Reason
	}
	if reasons["held"] != "protect_marker:DISK_SPACE_KEEP" || reasons["pinned"] != "exact_pin" {
		t.Fatalf("withheld reasons = %v", reasons)
	}
	// The pinned candidate passed the gates and is somewhere plan may still
	// prune sub-actions; the protect-marked one was refused by a gate and must
	// never be offered to plan as a place it may act.
	planning := map[string]bool{}
	for _, candidate := range report.Retained {
		planning[filepath.Base(candidate.Path)] = true
	}
	if planning["held"] {
		t.Fatal("a protect-marked candidate reached the planning-input list")
	}
	if !planning["pinned"] {
		t.Fatal("a pinned candidate must stay a planning input; sub-action pruning depends on it")
	}
}

// An age exclusion naming a directory has to exclude what is inside it. The
// motivating case is a build tree whose vendored dependency checkouts carry
// `.git` metadata: Git touches those on its own schedule, the timestamps land
// on files named `index` and `HEAD` that no sane exclusion pattern matches,
// and two 8 GB SwiftPM trees on m4-air were therefore permanently too young to
// reclaim. Size is measured over everything regardless — the bytes are real.
func TestAgeExclusionCoversTheExcludedDirectorysSubtree(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "build-output")
	metadata := filepath.Join(tree, "checkouts", "dependency", ".git", "modules", "nested")
	if err := os.MkdirAll(metadata, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(tree, "product.o")
	if err := os.WriteFile(stale, []byte("object code"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The only recent timestamp in the tree is Git's, and it is buried under a
	// name the pattern does not match.
	fresh := filepath.Join(metadata, "index")
	if err := os.WriteFile(fresh, []byte("git index"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Age the build half of the fixture deliberately rather than relying on
	// writing it before the .git half. Creation order only separates the two
	// timestamps on a filesystem whose stamps are finer-grained than the gap
	// between two adjacent writes, which APFS is and the container filesystem
	// the Linux half of CI runs on is not: there both writes landed in one
	// tick and the assertion compared a value against itself.
	aged := time.Now().Add(-72 * time.Hour)
	if err := filepath.WalkDir(tree, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Name() == ".git" {
			return filepath.SkipDir
		}
		return os.Chtimes(current, aged, aged)
	}); err != nil {
		t.Fatal(err)
	}
	report := Report{State: "healthy", EvidenceSample: []Evidence{}, vanishedPaths: map[string]struct{}{}}

	plain, plainSize, _, err := measureAgeAndSize(context.Background(), tree, config.AgePolicy{Source: "recursive", ExcludeGlobs: []string{}}, &report)
	if err != nil {
		t.Fatal(err)
	}
	excluded, excludedSize, _, err := measureAgeAndSize(context.Background(), tree, config.AgePolicy{Source: "recursive_excluding", ExcludeGlobs: []string{".git"}}, &report)
	if err != nil {
		t.Fatal(err)
	}
	if !plain.After(excluded) {
		t.Fatalf("excluding .git did not discount the metadata timestamps: plain=%v excluded=%v", plain, excluded)
	}
	staleInfo, err := os.Lstat(stale)
	if err != nil {
		t.Fatal(err)
	}
	if excluded.Before(staleInfo.ModTime()) {
		t.Fatalf("age %v is older than the build product itself at %v", excluded, staleInfo.ModTime())
	}
	// Excluding a subtree from the age measurement never excludes it from the
	// size: reclaiming this candidate still frees those bytes.
	if plainSize != excludedSize {
		t.Fatalf("size changed with the age exclusion: %d vs %d", plainSize, excludedSize)
	}
}

func TestUnmappedArtifactNamesAreVisibleAndNonCounting(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".build", "build", "Pods"} {
		if err := os.Mkdir(filepath.Join(worktree, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(worktree, "Package.swift"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1, ArtifactNames: []string{".build", "build", "Pods"}, ArtifactMaxDepth: 1, PruneAtArtifactMatch: true}
	class.Sentinels = map[string]config.Sentinel{"manifest": {Type: "parent_has_file", ParentFilesByCandidate: map[string]config.ParentFiles{".build": {AllOf: []string{"Package.swift"}}}}}
	class.RequireSentinels = []string{"manifest"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.DiscoveredCandidates != 3 || report.MatchedCandidates != 1 {
		t.Fatalf("discovered=%d matched=%d want 3/1 (unmapped names must not count)", report.DiscoveredCandidates, report.MatchedCandidates)
	}
	unselectable := 0
	for _, evidence := range report.EvidenceSample {
		if evidence.Outcome == "unselectable" {
			unselectable++
		}
	}
	if unselectable != 2 {
		t.Fatalf("unselectable evidence=%d want 2: %+v", unselectable, report.EvidenceSample)
	}
	if report.State != "healthy" {
		t.Fatalf("mapped remainder should still satisfy a floor of 1: state=%s assertions=%+v", report.State, report.Assertions)
	}
}

// A nested `build` inside an in-progress `.<artifact>.seeding*` tree is not a
// class candidate. Matching it is a false discovery: the tree is a package
// manager's incomplete copy, and its nested build dirs fail the manifest
// sentinel while poisoning sibling evaluation.
func TestStagedDiscoverySkipsIncompleteSeedingTrees(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = worktree
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(worktree, "Package.swift"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(worktree, ".build"), 0o755); err != nil {
		t.Fatal(err)
	}
	seeding := filepath.Join(worktree, ".node_modules.seeding.12345", "gaxios", "build")
	if err := os.MkdirAll(seeding, 0o755); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{
		Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
		ArtifactNames: []string{".build", "build", "node_modules"}, ArtifactMaxDepth: 8, PruneAtArtifactMatch: true,
	}
	class.Sentinels = map[string]config.Sentinel{"manifest": {Type: "parent_has_file", ParentFilesByCandidate: map[string]config.ParentFiles{".build": {AllOf: []string{"Package.swift"}}, "build": {AllOf: []string{"Package.swift"}}}}}
	class.RequireSentinels = []string{"manifest"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.State != "healthy" {
		t.Fatalf("seeding-tree false discovery made the class unevaluable: state=%s evidence=%+v", report.State, report.EvidenceSample)
	}
	if report.MatchedCandidates != 1 || report.EligibleCandidates != 1 {
		t.Fatalf("matched=%d eligible=%d want 1/1; seeding nested build must not be discovered: paths=%v evidence=%+v",
			report.MatchedCandidates, report.EligibleCandidates, report.MatchedPaths, report.EvidenceSample)
	}
	if filepath.Base(report.Candidates[0].Path) != ".build" {
		t.Fatalf("planned candidate was %s, want .build", report.Candidates[0].Path)
	}
	for _, path := range report.MatchedPaths {
		if strings.Contains(path, ".node_modules.seeding") {
			t.Fatalf("seeding tree was discovered: %s", path)
		}
	}
}

// A peer whose git sentinel cannot be evaluated must not flip the class to
// indeterminate or veto a sibling that already passed. Class-level
// indeterminate is an unevaluable class, not one nested candidate.
func TestPeerSentinelErrorDoesNotMakeClassIndeterminate(t *testing.T) {
	root := t.TempDir()
	good := filepath.Join(root, "good")
	if err := os.MkdirAll(filepath.Join(good, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run(good, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(good, ".gitignore"), []byte("build\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "bad", "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Roots[0].MaxDepth = 2
	class.Roots[0].ExcludeNames = []string{".git"}
	class.NameGlobs = []string{"build"}
	class.Sentinels = map[string]config.Sentinel{"ignored": {Type: "git_ignored"}}
	class.RequireSentinels = []string{"ignored"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 2}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.MatchedCandidates != 2 {
		t.Fatalf("matched=%d want 2: paths=%v", report.MatchedCandidates, report.MatchedPaths)
	}
	if report.State != "healthy" {
		t.Fatalf("a peer sentinel error vetoed the class: state=%s evidence=%+v withheld=%+v", report.State, report.EvidenceSample, report.Withheld)
	}
	if report.EligibleCandidates != 1 {
		t.Fatalf("eligible=%d want 1: candidates=%+v withheld=%+v", report.EligibleCandidates, report.Candidates, report.Withheld)
	}
	if filepath.Base(filepath.Dir(report.Candidates[0].Path)) != "good" {
		t.Fatalf("eligible candidate was %s, want good/build", report.Candidates[0].Path)
	}
}

func TestEligibleFloorIsOptionalAndZeroEligibleCanBeHealthy(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "fresh"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Roots[0].AllChildren = true
	class.Age = config.AgePolicy{Source: "self", MinAgeHours: 24}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	now := time.Now().Add(time.Second)
	report := Evaluate("fresh", class, now)
	if report.State != "healthy" || report.MatchedCandidates != 1 || report.EligibleCandidates != 0 {
		t.Fatalf("zero eligible must remain healthy without a floor: %+v", report)
	}
	class.Coverage.MinEligibleItems = 1
	report = Evaluate("fresh", class, now)
	if report.State != "drift" || assertionStatus(report.Assertions, "min_eligible_items") != "failed" {
		t.Fatalf("prescribed eligible floor was not enforced: state=%s assertions=%+v", report.State, report.Assertions)
	}
}

func TestMarkerPolarityExactPinsRankAndRecursiveExclusion(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"com.omi.omi-beta", "com.omi.omi-beta156-deadzone", "recent", "protected"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "protected", "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour)
	for _, name := range []string{"com.omi.omi-beta", "com.omi.omi-beta156-deadzone"} {
		if err := os.Chtimes(filepath.Join(root, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	contaminated := filepath.Join(root, "com.omi.omi-beta156-deadzone", "state.db-shm")
	if err := os.WriteFile(contaminated, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Dir(contaminated), old, old); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Roots[0].AllChildren = true
	class.ProtectMarkers = []string{"DISK_SPACE_KEEP"}
	class.Age = config.AgePolicy{Source: "recursive_excluding", MinAgeHours: 24, ExcludeGlobs: []string{"*.db-shm"}}
	class.Retention = &config.RetentionPolicy{KeepMostRecent: 1, SizeFloorMiB: 0, BelowFloorMinAgeHours: 1440}
	class.ExactPins = []string{"com.omi.omi-beta"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 4, MinMatchedItems: 4}
	report := Evaluate("identities", class, time.Now().Add(time.Second))
	if report.State != "healthy" {
		t.Fatalf("report=%+v", report)
	}
	eligible := map[string]bool{}
	for _, candidate := range report.Candidates {
		eligible[candidate.Identifier] = true
	}
	if !eligible["com.omi.omi-beta156-deadzone"] {
		t.Fatalf("exact beta pin behaved as substring/glob: %+v", report.Candidates)
	}
	if eligible["com.omi.omi-beta"] || eligible["protected"] {
		t.Fatalf("pin or protect marker failed: %+v", report.Candidates)
	}
	ranked := 0
	for _, retained := range report.Retained {
		if retained.Reason == "retained_by_rank" {
			ranked++
		}
	}
	if ranked != 1 {
		t.Fatalf("rank retention kept %d candidates want 1: %+v", ranked, report.Retained)
	}
}

func TestDirection2FailureModesAndAgeSources(t *testing.T) {
	now := time.Now().Add(time.Second)
	missing := basicClass(filepath.Join(t.TempDir(), "missing"))
	missing.Coverage = config.Coverage{MinDiscoveredItems: 0, MinMatchedItems: 1}
	if report := Evaluate("missing", missing, now); report.State != "drift" {
		t.Fatalf("missing root state=%s", report.State)
	}
	emptyRoot := t.TempDir()
	expired := basicClass(emptyRoot)
	expired.Coverage = config.Coverage{MinDiscoveredItems: 0, AllowNoMatches: &config.NoMatchesException{Reason: "temporary", ExpiresAt: now.Add(-time.Hour).Format(time.RFC3339)}}
	if report := Evaluate("expired", expired, now); report.State != "drift" {
		t.Fatalf("expired exception state=%s", report.State)
	}
	invalid := basicClass(emptyRoot)
	invalid.NameGlobs = []string{"["}
	invalid.Coverage = config.Coverage{MinDiscoveredItems: 0, MinMatchedItems: 1}
	if report := Evaluate("invalid", invalid, now); report.State != "drift" {
		t.Fatalf("invalid selector state=%s", report.State)
	}
	nonRepo := t.TempDir()
	if err := os.Mkdir(filepath.Join(nonRepo, "artifact"), 0o755); err != nil {
		t.Fatal(err)
	}
	indeterminate := basicClass(nonRepo)
	indeterminate.Roots[0].AllChildren = true
	indeterminate.Sentinels = map[string]config.Sentinel{"ignored": {Type: "git_ignored"}}
	indeterminate.RequireSentinels = []string{"ignored"}
	indeterminate.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	if report := Evaluate("git", indeterminate, now); report.State != "indeterminate" {
		t.Fatalf("probe error state=%s evidence=%+v", report.State, report.EvidenceSample)
	}

	ageRoot := t.TempDir()
	candidate := filepath.Join(ageRoot, "identity")
	if err := os.Mkdir(candidate, 0o755); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-72 * time.Hour)
	oldFile := filepath.Join(candidate, "old")
	if err := os.WriteFile(oldFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	contaminated := filepath.Join(candidate, "state.db-shm")
	if err := os.WriteFile(contaminated, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldFile, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(candidate, old, old); err != nil {
		t.Fatal(err)
	}
	base := basicClass(ageRoot)
	base.Roots[0].AllChildren = true
	base.Age = config.AgePolicy{Source: "recursive", MinAgeHours: 24, ExcludeGlobs: []string{}}
	base.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	if report := Evaluate("recursive", base, now); report.EligibleCandidates != 0 {
		t.Fatalf("recursive age ignored newest contaminated file: %+v", report)
	}
	base.Age = config.AgePolicy{Source: "recursive_excluding", MinAgeHours: 24, ExcludeGlobs: []string{"*.db-shm"}}
	if report := Evaluate("excluding", base, now); report.EligibleCandidates != 1 {
		t.Fatalf("recursive exclusion did not restore real age: %+v", report)
	}
}

func basicClass(root string) config.Class {
	return config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Description: "fixture"}
}

func TestExcludeGlobsOmitFromDiscoveryAndCounts(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"keep", "drop-suffix", "other-suffix"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "drop-suffix", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	unlabelled := basicClass(root)
	unlabelled.Roots[0].AllChildren = true
	unlabelled.Roots[0].ExcludeGlobs = []string{"*-suffix"}
	unlabelled.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	now := time.Now().Add(time.Second)
	report := Evaluate("unlabelled", unlabelled, now)
	if report.DiscoveredCandidates != 1 || report.MatchedCandidates != 1 {
		t.Fatalf("unlabelled discovered=%d matched=%d want 1/1 (excluded names must not count)", report.DiscoveredCandidates, report.MatchedCandidates)
	}
	if got := candidatePaths(report); len(got) != 1 || filepath.Base(got[0]) != "keep" {
		t.Fatalf("unlabelled candidates=%v", got)
	}

	labelled := basicClass(root)
	labelled.NameGlobs = []string{"*-suffix"}
	labelled.Coverage = config.Coverage{MinDiscoveredItems: 2, MinMatchedItems: 2}
	labelledReport := Evaluate("labelled", labelled, now)
	if labelledReport.DiscoveredCandidates != 3 || labelledReport.MatchedCandidates != 2 {
		t.Fatalf("labelled discovered=%d matched=%d want 3/2", labelledReport.DiscoveredCandidates, labelledReport.MatchedCandidates)
	}
	got := map[string]bool{}
	for _, path := range labelledReport.MatchedPaths {
		got[filepath.Base(path)] = true
	}
	if !got["drop-suffix"] || !got["other-suffix"] || got["keep"] {
		t.Fatalf("labelled matched=%v", labelledReport.MatchedPaths)
	}
}

func TestExcludeNamesPruneBeforeDescendantTraversal(t *testing.T) {
	root := t.TempDir()
	protected := filepath.Join(root, "TemporaryItems")
	if err := os.MkdirAll(filepath.Join(protected, "omi-hidden"), 0o755); err != nil {
		t.Fatal(err)
	}
	visible := filepath.Join(root, "omi-visible")
	if err := os.Mkdir(visible, 0o755); err != nil {
		t.Fatal(err)
	}

	class := basicClass(root)
	class.Roots[0].MaxDepth = 2
	class.Roots[0].ExcludeNames = []string{"TemporaryItems"}
	class.NameGlobs = []string{"omi-*"}
	class.HandlerParameters.Discovery.PruneAtMatch = true
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("os-temp", class, time.Now().Add(time.Second))
	if report.State != "healthy" || report.DiscoveredCandidates != 1 || report.MatchedCandidates != 1 {
		t.Fatalf("excluded subtree affected evaluation: %+v", report)
	}
	if got := report.MatchedPaths; len(got) != 1 || got[0] != visible {
		t.Fatalf("matched paths=%v want only %s", got, visible)
	}

	without := class
	without.Roots = append([]config.Root(nil), class.Roots...)
	without.Roots[0].ExcludeNames = []string{}
	without.Coverage = config.Coverage{MinDiscoveredItems: 3, MinMatchedItems: 2}
	withoutReport := Evaluate("os-temp", without, time.Now().Add(time.Second))
	if withoutReport.MatchedCandidates != 2 {
		t.Fatalf("control did not traverse the unexcluded subtree: %+v", withoutReport)
	}
	if report.SelectorDigest == withoutReport.SelectorDigest {
		t.Fatal("exclude_names did not move the selector digest")
	}
}

func TestOmitExcludeGlobsIsByteIdenticalToEmpty(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"keep", "drop-suffix"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	base := basicClass(root)
	base.Roots[0].AllChildren = true
	base.Coverage = config.Coverage{MinDiscoveredItems: 2, MinMatchedItems: 2}
	now := time.Now().Add(time.Second)
	without := Evaluate("scratch", base, now)
	base.Roots[0].ExcludeGlobs = []string{}
	empty := Evaluate("scratch", base, now)
	withoutJSON, err := json.Marshal(without)
	if err != nil {
		t.Fatal(err)
	}
	emptyJSON, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(withoutJSON, emptyJSON) {
		t.Fatalf("omitted exclude_globs changed results\n  without=%s\n  empty=%s", withoutJSON, emptyJSON)
	}
	if without.SelectorDigest != empty.SelectorDigest {
		t.Fatalf("selector digest moved when exclude_globs was an empty list: %s vs %s", without.SelectorDigest, empty.SelectorDigest)
	}
	base.Roots[0].ExcludeGlobs = []string{"*-suffix"}
	with := Evaluate("scratch", base, now)
	if with.SelectorDigest == without.SelectorDigest {
		t.Fatal("selector digest did not incorporate exclude_globs")
	}
	if with.DiscoveredCandidates != 1 {
		t.Fatalf("exclude_globs discovered=%d want 1", with.DiscoveredCandidates)
	}
}

func TestExcludeMarkersOmitFromDiscoveryAndCounts(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep")
	marked := filepath.Join(root, "marked")
	labelled := filepath.Join(root, "drop-suffix")
	both := filepath.Join(root, "both-suffix")
	for _, dir := range []string{keep, marked, labelled, both} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(marked, ".trash"), []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(both, ".trash"), []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(marked, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}

	unlabelled := basicClass(root)
	unlabelled.Roots[0].AllChildren = true
	unlabelled.Roots[0].ExcludeGlobs = []string{"*-suffix"}
	unlabelled.Roots[0].ExcludeMarkers = []string{".trash"}
	unlabelled.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	now := time.Now().Add(time.Second)
	report := Evaluate("unlabelled", unlabelled, now)
	if report.DiscoveredCandidates != 1 || report.MatchedCandidates != 1 {
		t.Fatalf("unlabelled discovered=%d matched=%d want 1/1 (excluded markers must not count)", report.DiscoveredCandidates, report.MatchedCandidates)
	}
	if got := candidatePaths(report); len(got) != 1 || filepath.Base(got[0]) != "keep" {
		t.Fatalf("unlabelled candidates=%v", got)
	}

	auto := basicClass(root)
	auto.NameGlobs = []string{"*-suffix"}
	auto.DisposableMarkers = []string{".trash"}
	auto.Coverage = config.Coverage{MinDiscoveredItems: 4, MinMatchedItems: 3}
	autoReport := Evaluate("labelled", auto, now)
	if autoReport.DiscoveredCandidates != 4 || autoReport.MatchedCandidates != 3 {
		t.Fatalf("labelled discovered=%d matched=%d want 4/3", autoReport.DiscoveredCandidates, autoReport.MatchedCandidates)
	}
	got := map[string]bool{}
	for _, path := range autoReport.MatchedPaths {
		got[filepath.Base(path)] = true
	}
	if !got["drop-suffix"] || !got["both-suffix"] || !got["marked"] || got["keep"] {
		t.Fatalf("labelled matched=%v", autoReport.MatchedPaths)
	}
	unlabelledNames := map[string]bool{}
	for _, path := range candidatePaths(report) {
		unlabelledNames[filepath.Base(path)] = true
	}
	for name := range got {
		if unlabelledNames[name] {
			t.Fatalf("classes both claimed %s: labelled=%v unlabelled=%v", name, autoReport.MatchedPaths, candidatePaths(report))
		}
	}
}

func TestMinSizeBytesOmitsFromMatchedCounts(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "small.log"), bytes.Repeat([]byte("a"), 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "large.log"), bytes.Repeat([]byte("b"), 5000), 0o644); err != nil {
		t.Fatal(err)
	}
	tiny := filepath.Join(root, "tiny")
	huge := filepath.Join(root, "huge")
	if err := os.Mkdir(tiny, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(huge, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(huge, "blob"), bytes.Repeat([]byte("x"), 5000), 0o644); err != nil {
		t.Fatal(err)
	}

	class := basicClass(root)
	class.Roots[0].AllChildren = true
	class.MinSizeBytes = 1000
	class.Coverage = config.Coverage{MinDiscoveredItems: 4, MinMatchedItems: 2}
	now := time.Now().Add(time.Second)
	report := Evaluate("logs", class, now)
	if report.DiscoveredCandidates != 4 {
		t.Fatalf("discovered=%d want 4 (size filter is selection, not discovery)", report.DiscoveredCandidates)
	}
	if report.MatchedCandidates != 2 {
		t.Fatalf("matched=%d want 2", report.MatchedCandidates)
	}
	got := map[string]bool{}
	for _, path := range report.MatchedPaths {
		got[filepath.Base(path)] = true
	}
	if !got["large.log"] || !got["huge"] || got["small.log"] || got["tiny"] {
		t.Fatalf("matched=%v", report.MatchedPaths)
	}
}

func TestOmitNewSelectorMembersIsByteIdentical(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep")
	if err := os.Mkdir(keep, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keep, "file"), bytes.Repeat([]byte("k"), 2000), 0o644); err != nil {
		t.Fatal(err)
	}
	marked := filepath.Join(root, "marked")
	if err := os.Mkdir(marked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(marked, ".trash"), []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}

	base := basicClass(root)
	base.Roots[0].AllChildren = true
	base.Coverage = config.Coverage{MinDiscoveredItems: 2, MinMatchedItems: 2}
	now := time.Now().Add(time.Second)
	without := Evaluate("scratch", base, now)
	base.Roots[0].ExcludeMarkers = []string{}
	base.MinSizeBytes = 0
	empty := Evaluate("scratch", base, now)
	withoutJSON, err := json.Marshal(without)
	if err != nil {
		t.Fatal(err)
	}
	emptyJSON, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(withoutJSON, emptyJSON) {
		t.Fatalf("omitting both members changed results\n  without=%s\n  empty=%s", withoutJSON, emptyJSON)
	}
	if without.SelectorDigest != empty.SelectorDigest {
		t.Fatalf("selector digest moved when both members were empty: %s vs %s", without.SelectorDigest, empty.SelectorDigest)
	}

	base.Roots[0].ExcludeMarkers = []string{".trash"}
	withMarkers := Evaluate("scratch", base, now)
	if withMarkers.SelectorDigest == without.SelectorDigest {
		t.Fatal("selector digest did not incorporate exclude_markers")
	}
	if withMarkers.DiscoveredCandidates != 1 || withMarkers.MatchedCandidates != 1 {
		t.Fatalf("exclude_markers discovered=%d matched=%d want 1/1", withMarkers.DiscoveredCandidates, withMarkers.MatchedCandidates)
	}

	base.Roots[0].ExcludeMarkers = nil
	base.MinSizeBytes = 1000
	withSize := Evaluate("scratch", base, now)
	if withSize.SelectorDigest == without.SelectorDigest {
		t.Fatal("selector digest did not incorporate min_size_bytes")
	}
	if withSize.SelectorDigest == withMarkers.SelectorDigest {
		t.Fatal("exclude_markers and min_size_bytes produced the same selector digest")
	}
}

func TestEntryTypesOmitFromMatchedCandidates(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "keepdir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "keepfile")
	if err := os.WriteFile(file, []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "keeplink")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}

	now := time.Now().Add(time.Second)
	base := basicClass(root)
	base.Roots[0].AllChildren = true
	base.Coverage = config.Coverage{MinDiscoveredItems: 3, MinMatchedItems: 1}

	dirs := base
	dirs.EntryTypes = []string{"directory"}
	dirReport := Evaluate("dirs", dirs, now)
	if dirReport.DiscoveredCandidates != 3 {
		t.Fatalf("directory filter discovered=%d want 3 (entry_types is selection, not discovery)", dirReport.DiscoveredCandidates)
	}
	if dirReport.MatchedCandidates != 1 {
		t.Fatalf("directory filter matched=%d want 1", dirReport.MatchedCandidates)
	}
	if got := matchedNames(dirReport); !got["keepdir"] || got["keepfile"] || got["keeplink"] {
		t.Fatalf("directory filter matched=%v", dirReport.MatchedPaths)
	}

	files := base
	files.EntryTypes = []string{"file"}
	fileReport := Evaluate("files", files, now)
	if fileReport.MatchedCandidates != 1 {
		t.Fatalf("file filter matched=%d want 1", fileReport.MatchedCandidates)
	}
	if got := matchedNames(fileReport); !got["keepfile"] || got["keepdir"] || got["keeplink"] {
		t.Fatalf("file filter matched=%v", fileReport.MatchedPaths)
	}
}

func TestPruneAtMatchOmitsNestedCandidates(t *testing.T) {
	root := t.TempDir()
	outer := filepath.Join(root, "outer")
	inner := filepath.Join(outer, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Now().Add(time.Second)
	base := basicClass(root)
	base.Roots[0].MaxDepth = 2
	base.NameGlobs = []string{"*"}
	base.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}

	without := Evaluate("nested", base, now)
	if without.MatchedCandidates != 2 {
		t.Fatalf("prune false matched=%d want 2 (outer and inner)", without.MatchedCandidates)
	}
	if got := matchedNames(without); !got["outer"] || !got["inner"] {
		t.Fatalf("prune false matched=%v", without.MatchedPaths)
	}

	base.HandlerParameters.Discovery.PruneAtMatch = true
	with := Evaluate("nested", base, now)
	if with.MatchedCandidates != 1 {
		t.Fatalf("prune true matched=%d want 1", with.MatchedCandidates)
	}
	if got := matchedNames(with); !got["outer"] || got["inner"] {
		t.Fatalf("prune true matched=%v", with.MatchedPaths)
	}
	if with.DiscoveredCandidates != 1 {
		t.Fatalf("prune true discovered=%d want 1 (inner must not be walked)", with.DiscoveredCandidates)
	}
}

func TestOmitEntryTypesAndPruneAtMatchIsByteIdentical(t *testing.T) {
	root := t.TempDir()
	outer := filepath.Join(root, "outer")
	if err := os.MkdirAll(filepath.Join(outer, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "keepfile"), []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}

	base := basicClass(root)
	base.Roots[0].MaxDepth = 2
	base.Roots[0].AllChildren = true
	base.NameGlobs = []string{"*"}
	base.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	now := time.Now().Add(time.Second)
	without := Evaluate("scratch", base, now)
	base.EntryTypes = []string{}
	base.HandlerParameters.Discovery.PruneAtMatch = false
	empty := Evaluate("scratch", base, now)
	withoutJSON, err := json.Marshal(without)
	if err != nil {
		t.Fatal(err)
	}
	emptyJSON, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(withoutJSON, emptyJSON) {
		t.Fatalf("omitting both members changed results\n  without=%s\n  empty=%s", withoutJSON, emptyJSON)
	}
	if without.SelectorDigest != empty.SelectorDigest {
		t.Fatalf("selector digest moved when both members were empty: %s vs %s", without.SelectorDigest, empty.SelectorDigest)
	}

	base.EntryTypes = []string{"directory"}
	base.HandlerParameters.Discovery.PruneAtMatch = false
	withTypes := Evaluate("scratch", base, now)
	if withTypes.SelectorDigest == without.SelectorDigest {
		t.Fatal("selector digest did not incorporate entry_types")
	}

	base.EntryTypes = nil
	base.HandlerParameters.Discovery.PruneAtMatch = true
	withPrune := Evaluate("scratch", base, now)
	if withPrune.SelectorDigest == without.SelectorDigest {
		t.Fatal("selector digest did not incorporate prune_at_match")
	}
	if withPrune.SelectorDigest == withTypes.SelectorDigest {
		t.Fatal("entry_types and prune_at_match produced the same selector digest")
	}
}

func matchedNames(report Report) map[string]bool {
	got := map[string]bool{}
	for _, path := range report.MatchedPaths {
		got[filepath.Base(path)] = true
	}
	return got
}

func candidatePaths(report Report) []string {
	paths := make([]string, 0, len(report.Candidates)+len(report.MatchedPaths))
	if len(report.MatchedPaths) > 0 {
		return append([]string{}, report.MatchedPaths...)
	}
	for _, candidate := range report.Candidates {
		paths = append(paths, candidate.Path)
	}
	return paths
}

func testGitBinary() string {
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		return "/usr/bin/git"
	}
	return "git"
}

func twoDigits(value int) string { return string(rune('0'+value/10)) + string(rune('0'+value%10)) }

func TestMidRebaseEmptyStatusIsRetained(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = worktree
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.Mkdir(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	run("init", "-q")
	run("commit", "--allow-empty", "-qm", "one")
	if err := os.MkdirAll(filepath.Join(worktree, ".git", "rebase-merge"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(worktree, ".build"), 0o755); err != nil {
		t.Fatal(err)
	}
	status, err := exec.Command(testGitBinary(), "-C", worktree, "status", "--porcelain").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if string(status) != "" {
		t.Fatalf("wanted empty status, got %q", status)
	}
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1, ArtifactNames: []string{".build"}, ArtifactMaxDepth: 1, PruneAtArtifactMatch: true}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 {
		t.Fatalf("mid-rebase candidate was eligible: %+v", report.Candidates)
	}
	if len(report.Retained) != 1 || !strings.Contains(report.Retained[0].Reason, "operation_in_progress:rebase-merge") {
		t.Fatalf("mid-rebase empty status was not retained: %+v", report.Retained)
	}
}

// Artifact reclaim is candidate-local: a tracked edit elsewhere in the
// worktree must not make an ignored, tracked-empty generated directory
// unevaluable. The old blanket clean-worktree gate left these trees behind on
// every active branch even though their own sentinels proved they were safe.
func TestGeneratedArtifactSurvivesParentTrackedModification(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	if err := os.Mkdir(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = worktree
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(worktree, ".gitignore"), []byte("build/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "Package.swift"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", ".gitignore", "Package.swift", "README.md")
	run("commit", "-qm", "one")
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(worktree, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "build", "output.o"), []byte("generated\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1, ArtifactNames: []string{"build"}, ArtifactMaxDepth: 1, PruneAtArtifactMatch: true}
	class.Sentinels = map[string]config.Sentinel{
		"ignored":   {Type: "git_ignored"},
		"untracked": {Type: "git_tracked_empty"},
		"manifest":  {Type: "parent_has_file", ParentFilesByCandidate: map[string]config.ParentFiles{"build": {AnyOf: []string{"Package.swift"}}}},
	}
	class.RequireSentinels = []string{"ignored", "untracked", "manifest"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.State != "healthy" || report.EligibleCandidates != 1 {
		t.Fatalf("tracked parent edit blocked a proven generated candidate: state=%s eligible=%d withheld=%+v evidence=%+v", report.State, report.EligibleCandidates, report.Withheld, report.EvidenceSample)
	}
	class.ProtectMarkers = []string{"DISK_SPACE_KEEP"}
	if err := os.WriteFile(filepath.Join(worktree, "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	report = Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 || len(report.Withheld) != 1 || report.Withheld[0].Reason != "protect_marker:DISK_SPACE_KEEP" {
		t.Fatalf("protected checkout's artifact was not retained: %+v", report)
	}
	gate := RecheckCandidate(filepath.Join(worktree, "build"), class, time.Now().Add(time.Second))
	if gate.Passed || gate.Reason != "protect_marker:DISK_SPACE_KEEP" {
		t.Fatalf("protected checkout's artifact passed apply recheck: %+v", gate)
	}

	// A declared root that is itself a symlink is an alias, not an unreadable
	// component: the class keeps working and the inherited pin still holds.
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	aliased := class
	aliased.Roots = []config.Root{{Path: alias, MaxDepth: 1}}
	aliasedBuild := filepath.Join(alias, "wt", "build")
	if marker, err := CandidateProtectionMarker(context.Background(), aliasedBuild, aliased); marker != "DISK_SPACE_KEEP" || err != nil {
		t.Fatalf("symlinked root: marker=%q err=%v", marker, err)
	}
	if gate := RecheckCandidate(aliasedBuild, aliased, time.Now().Add(time.Second)); gate.Passed || gate.Reason != "protect_marker:DISK_SPACE_KEEP" {
		t.Fatalf("symlinked root lost the inherited pin: %+v", gate)
	}
	// An unclean declared root names the same boundary.
	slashed := aliased
	slashed.Roots = []config.Root{{Path: alias + "/", MaxDepth: 1}}
	if marker, err := CandidateProtectionMarker(context.Background(), aliasedBuild, slashed); marker != "DISK_SPACE_KEEP" || err != nil {
		t.Fatalf("trailing-slash root: marker=%q err=%v", marker, err)
	}
	if err := os.Remove(filepath.Join(worktree, "DISK_SPACE_KEEP")); err != nil {
		t.Fatal(err)
	}
	if marker, err := CandidateProtectionMarker(context.Background(), aliasedBuild, aliased); marker != "" || err != nil {
		t.Fatalf("symlinked root turned an unpinned candidate into a refusal: marker=%q err=%v", marker, err)
	}
}

func TestGeneratedArtifactExceptionRequiresSentinelsToPass(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	if err := os.Mkdir(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = worktree
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-qm", "one")
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(worktree, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "build", "output.o"), []byte("generated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{
		Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
		ArtifactNames: []string{"build"}, ArtifactMaxDepth: 1, PruneAtArtifactMatch: true,
	}
	class.Sentinels = map[string]config.Sentinel{
		"ignored":   {Type: "git_ignored"},
		"untracked": {Type: "git_tracked_empty"},
	}
	class.RequireSentinels = []string{"ignored", "untracked"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 {
		t.Fatalf("unignored generated tree became eligible under the dirty exception: %+v", report.Candidates)
	}
	if len(report.Withheld) != 1 || !strings.Contains(report.Withheld[0].Reason, "sentinel_failed:ignored") {
		t.Fatalf("required git_ignored sentinel did not withhold: withheld=%+v", report.Withheld)
	}
}

func TestGeneratedArtifactExceptionDoesNotBypassRebase(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	if err := os.Mkdir(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = worktree
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(worktree, ".gitignore"), []byte("build/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", ".gitignore")
	run("commit", "-qm", "one")
	if err := os.MkdirAll(filepath.Join(worktree, ".git", "rebase-merge"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(worktree, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{
		Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
		ArtifactNames: []string{"build"}, ArtifactMaxDepth: 1, PruneAtArtifactMatch: true,
	}
	class.Sentinels = map[string]config.Sentinel{
		"ignored":   {Type: "git_ignored"},
		"untracked": {Type: "git_tracked_empty"},
	}
	class.RequireSentinels = []string{"ignored", "untracked"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 {
		t.Fatalf("mid-rebase generated candidate was eligible: %+v", report.Candidates)
	}
	if len(report.Retained) != 1 || !strings.Contains(report.Retained[0].Reason, "operation_in_progress:rebase-merge") {
		t.Fatalf("dirty exception weakened the rebase gate: withheld=%+v retained=%+v", report.Withheld, report.Retained)
	}
}

func TestNonGeneratedDirtyWorktreeStillBlocked(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	if err := os.Mkdir(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = worktree
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-qm", "one")
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(worktree, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{
		Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
		ArtifactNames: []string{"build"}, ArtifactMaxDepth: 1, PruneAtArtifactMatch: true,
	}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 {
		t.Fatalf("dirty parent without required sentinels became eligible: %+v", report.Candidates)
	}
	if len(report.Retained) != 1 || !strings.Contains(report.Retained[0].Reason, "vcs_clean:tracked_modifications") {
		t.Fatalf("non-generated dirty worktree was not retained: withheld=%+v retained=%+v", report.Withheld, report.Retained)
	}
}

func TestDestroyScopeDirtyWorktreeIsNotExcepted(t *testing.T) {
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	main := filepath.Join(root, "main")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run(root, "init", "-q", "--bare", "-b", "main", origin)
	run(root, "clone", "-q", origin, main)
	run(main, "commit", "--allow-empty", "-qm", "one")
	run(main, "push", "-q", "origin", "main")
	trees := filepath.Join(root, "trees")
	if err := os.Mkdir(trees, 0o755); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(trees, "dirty")
	run(main, "worktree", "add", "-q", "-b", "wt-dirty", linked)
	run(linked, "push", "-q", "-u", "origin", "wt-dirty")
	if err := os.WriteFile(filepath.Join(linked, "tracked.txt"), []byte("local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(linked, "add", "tracked.txt")
	class := basicClass(trees)
	class.Handler = "worktree_reclaim"
	class.Destroy = &config.Destroy{Scope: "worktree"}
	class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}
	class.Sentinels = map[string]config.Sentinel{
		"ignored":   {Type: "git_ignored"},
		"untracked": {Type: "git_tracked_empty"},
	}
	class.RequireSentinels = []string{"ignored", "untracked"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("trees", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 {
		t.Fatalf("destroy-scope dirty worktree became eligible: %+v", report.Candidates)
	}
	if len(report.Retained) != 1 || !strings.Contains(report.Retained[0].Reason, "vcs_clean:tracked_modifications") {
		t.Fatalf("destroy-scope dirty exception leaked: withheld=%+v retained=%+v", report.Withheld, report.Retained)
	}
}

func TestLinkedWorktreeUnregisteredIsNotMatched(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	linked := filepath.Join(root, "linked")
	fake := filepath.Join(root, "fake")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	run(main, "init", "-q")
	run(main, "commit", "--allow-empty", "-qm", "one")
	run(main, "worktree", "add", "-q", linked)
	if err := os.Mkdir(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, ".git"), []byte("gitdir: "+filepath.Join(root, "missing-admin")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Handler = "worktree_reclaim"
	class.Destroy = &config.Destroy{Scope: "worktree"}
	class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("trees", class, time.Now().Add(time.Second))
	if report.State != "healthy" {
		t.Fatalf("unregistered non-candidate poisoned confirmed sibling evaluation: state=%s evidence=%+v", report.State, report.EvidenceSample)
	}
	if report.DiscoveredCandidates != 2 {
		t.Fatalf("discovered=%d want 2 (linked + fake): state=%s evidence=%+v", report.DiscoveredCandidates, report.State, report.EvidenceSample)
	}
	if report.MatchedCandidates != 2 {
		t.Fatalf("matched=%v want linked leftover and registered linked", report.MatchedPaths)
	}
	got := map[string]bool{}
	for _, path := range report.MatchedPaths {
		got[path] = true
	}
	if !got[linked] || !got[fake] {
		t.Fatalf("matched=%v want %s and leftover %s", report.MatchedPaths, linked, fake)
	}
	unregistered := 0
	for _, ev := range report.EvidenceSample {
		if ev.Outcome == "worktree_unregistered" && ev.Path == fake {
			unregistered++
		}
	}
	if unregistered != 1 {
		t.Fatalf("unregistered finding missing: %+v", report.EvidenceSample)
	}
	leftoverEligible := false
	for _, candidate := range report.Candidates {
		if candidate.Path == fake {
			leftoverEligible = true
		}
	}
	if !leftoverEligible {
		t.Fatalf("unregistered leftover was not eligible: candidates=%+v withheld=%+v", report.Candidates, report.Withheld)
	}
}

func TestLinkedWorktreeProtectMarkerIsRetained(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	linked := filepath.Join(root, "protected")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\\n%s", args, err, out)
		}
	}
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	run(main, "init", "-q")
	run(main, "commit", "--allow-empty", "-qm", "one")
	run(main, "worktree", "add", "-q", linked)
	if err := os.WriteFile(filepath.Join(linked, "DISK_SPACE_KEEP"), []byte("owner=human\\nreason=preserve active WIP\\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	class := basicClass(root)
	class.Handler = "worktree_reclaim"
	class.Destroy = &config.Destroy{Scope: "worktree"}
	class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}
	class.ProtectMarkers = []string{"DISK_SPACE_KEEP"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("trees", class, time.Now().Add(time.Second))
	if report.MatchedCandidates != 1 || len(report.MatchedPaths) != 1 || report.MatchedPaths[0] != linked {
		t.Fatalf("matched=%v want protected linked worktree", report.MatchedPaths)
	}
	if report.EligibleCandidates != 0 {
		t.Fatalf("protect-marked linked worktree became eligible: %+v", report.Candidates)
	}
	protected := 0
	for _, evidence := range report.EvidenceSample {
		if evidence.Path == linked && evidence.Outcome == "ineligible" && len(evidence.Details) == 1 && evidence.Details[0] == "protect_marker:DISK_SPACE_KEEP" {
			protected++
		}
	}
	if protected != 1 {
		t.Fatalf("protect marker was not reported as ineligible: %+v", report.EvidenceSample)
	}
}

func TestLinkedWorktreeOutsideScopeIsFindingNotCandidate(t *testing.T) {
	root := t.TempDir()
	scoped := filepath.Join(root, "scoped")
	outside := filepath.Join(root, "outside")
	main := filepath.Join(scoped, "main")
	keep := filepath.Join(scoped, "keep")
	gone := filepath.Join(outside, "gone")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for _, dir := range []string{scoped, outside, main} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run(main, "init", "-q")
	run(main, "commit", "--allow-empty", "-qm", "one")
	run(main, "worktree", "add", "-q", keep)
	run(main, "worktree", "add", "-q", gone)
	class := basicClass(scoped)
	class.Handler = "worktree_reclaim"
	class.Destroy = &config.Destroy{Scope: "worktree"}
	class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 2}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("trees", class, time.Now().Add(time.Second))
	if report.MatchedCandidates != 1 || len(report.MatchedPaths) != 1 || report.MatchedPaths[0] != keep {
		t.Fatalf("matched=%v want only %s", report.MatchedPaths, keep)
	}
	found := 0
	goneResolved, _ := filepath.EvalSymlinks(gone)
	for _, ev := range report.EvidenceSample {
		if ev.Outcome != "worktree_outside_scope" {
			continue
		}
		got, _ := filepath.EvalSymlinks(ev.Path)
		if ev.Path == gone || got == goneResolved {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("outside-scope finding missing: %+v", report.EvidenceSample)
	}
	for _, path := range report.MatchedPaths {
		if path == gone {
			t.Fatal("outside-scope worktree became a candidate")
		}
	}
}

func assertionStatus(assertions []Assertion, name string) string {
	for _, assertion := range assertions {
		if assertion.Name == name {
			return assertion.Status
		}
	}
	return "missing"
}

// Destroy-scope worktree reclaim must prove remote recoverability, not just a
// clean status: an untracked file is state git never recorded, and an
// unpushed commit is state only this disk records. Either one retains the
// candidate; a clean, pushed worktree is eligible.
func TestDestroyScopeRequiresCleanUntrackedFreeAndSyncedWorktrees(t *testing.T) {
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	main := filepath.Join(root, "main")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run(root, "init", "-q", "--bare", "-b", "main", origin)
	run(root, "clone", "-q", origin, main)
	run(main, "commit", "--allow-empty", "-qm", "one")
	run(main, "push", "-q", "origin", "main")

	trees := filepath.Join(root, "trees")
	if err := os.Mkdir(trees, 0o755); err != nil {
		t.Fatal(err)
	}
	synced := filepath.Join(trees, "synced")
	unpushed := filepath.Join(trees, "unpushed")
	untracked := filepath.Join(trees, "untracked")
	run(main, "worktree", "add", "-q", "-b", "wt-synced", synced)
	run(synced, "push", "-q", "-u", "origin", "wt-synced")
	run(main, "worktree", "add", "-q", "-b", "wt-unpushed", unpushed)
	run(unpushed, "commit", "--allow-empty", "-qm", "local-only")
	run(main, "worktree", "add", "-q", "-b", "wt-untracked", untracked)
	run(untracked, "push", "-q", "-u", "origin", "wt-untracked")
	if err := os.WriteFile(filepath.Join(untracked, "notes.txt"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}

	class := basicClass(trees)
	class.Handler = "worktree_reclaim"
	class.Destroy = &config.Destroy{Scope: "worktree"}
	class.VcsSynced = &config.VcsSynced{Remote: "origin"}
	class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}
	class.Coverage = config.Coverage{MinDiscoveredItems: 3, MinMatchedItems: 3}
	report := Evaluate("trees", class, time.Now().Add(time.Second))
	if report.MatchedCandidates != 3 {
		t.Fatalf("matched=%d want 3: %+v", report.MatchedCandidates, report.EvidenceSample)
	}
	if report.EligibleCandidates != 1 || len(report.Candidates) != 1 || report.Candidates[0].Path != synced {
		t.Fatalf("eligible=%d candidates=%+v want only %s", report.EligibleCandidates, report.Candidates, synced)
	}
	reasons := map[string]string{}
	for _, retained := range report.Retained {
		reasons[retained.Path] = retained.Reason
	}
	if !strings.HasPrefix(reasons[unpushed], "vcs_synced:failed") {
		t.Fatalf("unpushed worktree retained for the wrong reason: %q", reasons[unpushed])
	}
	if reasons[untracked] != "vcs_clean:untracked_present" {
		t.Fatalf("untracked worktree retained for the wrong reason: %q", reasons[untracked])
	}
}

// The claims gate is the difference between "nothing depends on this" and
// "nobody told us either way". Every row here is a way the second can be
// mistaken for the first, and none of them may produce an eligible candidate.
func TestActiveClaimGateFailsClosed(t *testing.T) {
	tests := []struct {
		name string
		// document is the claims-v1 body; empty means publish no document.
		document      string
		authorityID   string
		wantEligible  int
		wantAnswering bool
		wantCode      string
		wantOutcome   string
		wantSaturated bool
	}{
		{
			name:          "no authority publishes anything",
			authorityID:   "supervisor",
			wantOutcome:   "indeterminate",
			wantCode:      "active_claim_document_absent",
			wantSaturated: true,
		},
		{
			name:          "a stale document is not an answer",
			document:      `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"2020-01-01T00:00:00Z","ttl_seconds":60,"coverage_roots":["%ROOT%"],"claims":[]}`,
			authorityID:   "supervisor",
			wantOutcome:   "indeterminate",
			wantCode:      "active_claim_document_stale",
			wantSaturated: true,
		},
		{
			name:          "a document from another authority is not an answer",
			document:      `{"protocol":"claims-v1","authority_id":"impostor","generated_at":"%NOW%","ttl_seconds":600,"coverage_roots":["%ROOT%"],"claims":[]}`,
			authorityID:   "supervisor",
			wantOutcome:   "indeterminate",
			wantCode:      "active_claim_authority_mismatch",
			wantSaturated: true,
		},
		{
			name:          "an authority that covers somewhere else is not an answer",
			document:      `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"%NOW%","ttl_seconds":600,"coverage_roots":["/nowhere/at/all"],"claims":[]}`,
			authorityID:   "supervisor",
			wantAnswering: true,
			wantOutcome:   "indeterminate",
			wantSaturated: true,
		},
		{
			name:          "a claim on the candidate blocks it definitely",
			document:      `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"%NOW%","ttl_seconds":600,"coverage_roots":["%ROOT%"],"claims":[{"path":"%ROOT%/held","holder":"exec-1","state":"running"}]}`,
			authorityID:   "supervisor",
			wantAnswering: true,
			wantOutcome:   "claimed",
		},
		{
			name:          "a fresh, covering, empty document releases the candidate",
			document:      `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"%NOW%","ttl_seconds":600,"coverage_roots":["%ROOT%"],"claims":[]}`,
			authorityID:   "supervisor",
			wantAnswering: true,
			wantEligible:  1,
			wantOutcome:   "passed",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "held"), 0o755); err != nil {
				t.Fatal(err)
			}
			now := time.Now().Add(time.Second)
			documentPath := filepath.Join(t.TempDir(), "claims.json")
			if test.document != "" {
				body := strings.NewReplacer("%ROOT%", root, "%NOW%", now.UTC().Format(time.RFC3339)).Replace(test.document)
				if err := os.WriteFile(documentPath, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			class := basicClass(root)
			class.Roots[0].AllChildren = true
			class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
			class.ActiveClaim = &config.ActiveClaim{AuthorityID: test.authorityID, Document: documentPath}

			report := Evaluate("claimed", class, now)
			if report.MatchedCandidates != 1 {
				t.Fatalf("matched = %d, want 1", report.MatchedCandidates)
			}
			if report.EligibleCandidates != test.wantEligible {
				t.Fatalf("eligible = %d, want %d (retained %+v)", report.EligibleCandidates, test.wantEligible, report.Retained)
			}
			probe := report.ActiveClaim
			if probe == nil {
				t.Fatal("a class declaring active_claim reported no probe")
			}
			if probe.Answering != test.wantAnswering {
				t.Fatalf("answering = %v, want %v (%s)", probe.Answering, test.wantAnswering, probe.Reason)
			}
			if probe.Code != test.wantCode {
				t.Fatalf("probe code = %q, want %q", probe.Code, test.wantCode)
			}
			if probe.Outcomes[test.wantOutcome] != 1 {
				t.Fatalf("outcome %q = %d, want 1 (outcomes %v)", test.wantOutcome, probe.Outcomes[test.wantOutcome], probe.Outcomes)
			}
			if probe.Saturated() != test.wantSaturated {
				t.Fatalf("saturated = %v, want %v (outcomes %v)", probe.Saturated(), test.wantSaturated, probe.Outcomes)
			}
			if test.wantEligible == 0 && (len(report.Retained) != 1 || !strings.HasPrefix(report.Retained[0].Reason, "active_claim:")) {
				t.Fatalf("retention did not name the claim gate: %+v", report.Retained)
			}
		})
	}
}

// A candidate blocked before the gate never asked the authority anything.
// Counting it as an indeterminate answer would make a perfectly healthy
// authority look saturated, and vice versa.
func TestActiveClaimCountsOnlyCandidatesThatReachedTheGate(t *testing.T) {
	root := t.TempDir()
	held := filepath.Join(root, "pinned")
	if err := os.Mkdir(held, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(held, "KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	document := filepath.Join(t.TempDir(), "claims.json")
	body := `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"` + now.UTC().Format(time.RFC3339) + `","ttl_seconds":600,"coverage_roots":["` + root + `"],"claims":[]}`
	if err := os.WriteFile(document, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Roots[0].AllChildren = true
	class.ProtectMarkers = []string{"KEEP"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	class.ActiveClaim = &config.ActiveClaim{AuthorityID: "supervisor", Document: document}

	report := Evaluate("pinned", class, now)
	if report.ActiveClaim == nil {
		t.Fatal("no probe was reported")
	}
	total := 0
	for _, count := range report.ActiveClaim.Outcomes {
		total += count
	}
	if total != 0 {
		t.Fatalf("a protect-marker retention asked the authority: %v", report.ActiveClaim.Outcomes)
	}
	if report.ActiveClaim.Saturated() {
		t.Fatal("a class that asked nothing was reported as saturated")
	}
	if report.EligibleCandidates != 0 {
		t.Fatalf("a protect-marked candidate was eligible: %+v", report.Candidates)
	}
	blocked := false
	for _, evidence := range report.EvidenceSample {
		if evidence.Path == held && len(evidence.Details) == 1 && evidence.Details[0] == "protect_marker:KEEP" {
			blocked = true
		}
	}
	if !blocked {
		t.Fatalf("the protect marker did not name itself: %+v", report.EvidenceSample)
	}
}

func TestAgeAndSizeEntryLimitIsIncompleteNotError(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	previous := maxTraversalEntries
	maxTraversalEntries = 1
	t.Cleanup(func() { maxTraversalEntries = previous })
	newest, size, _, err := measureAgeAndSize(context.Background(), root, config.AgePolicy{Source: "self", MinAgeHours: 0}, &Report{})
	if err != nil {
		t.Fatalf("entry limit must not withhold measurement: %v", err)
	}
	if newest.IsZero() || size < 0 {
		t.Fatalf("newest=%v size=%d", newest, size)
	}
}

// An age read from a candidate's contents covers every entry, including those
// past the bound that limits a size-only walk. A candidate too large to walk
// completely is withheld in planning and refused at the apply recheck.
func TestRecursiveAgeReadsPastTheSizeBound(t *testing.T) {
	root := t.TempDir()
	unit := filepath.Join(root, "node_modules")
	if err := os.Mkdir(unit, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour)
	for i := 0; i < 24; i++ {
		name := filepath.Join(unit, fmt.Sprintf("file-%02d", i))
		if err := os.WriteFile(name, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(name, old, old); err != nil {
			t.Fatal(err)
		}
	}
	// The walk visits names in order, so this file lies past a bound of 8.
	last := filepath.Join(unit, "zz-last")
	if err := os.WriteFile(last, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setTimes := func(lastChanged time.Time) {
		t.Helper()
		if err := os.Chtimes(last, lastChanged, lastChanged); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(unit, old, old); err != nil {
			t.Fatal(err)
		}
	}
	class := basicClass(root)
	class.Roots[0].AllChildren = true
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	class.Age = config.AgePolicy{Source: "recursive", MinAgeHours: 24, ExcludeGlobs: []string{}}
	previous := maxTraversalEntries
	maxTraversalEntries = 8
	t.Cleanup(func() { maxTraversalEntries = previous })
	now := time.Now()

	setTimes(now.Add(-time.Hour))
	if report := Evaluate("fixture", class, now); report.MatchedCandidates != 1 || report.EligibleCandidates != 0 {
		t.Fatalf("a unit changed an hour ago past the size bound: matched=%d eligible=%d", report.MatchedCandidates, report.EligibleCandidates)
	}
	if gate := RecheckCandidate(unit, class, now); gate.Passed {
		t.Fatalf("a unit changed an hour ago past the size bound passed the recheck: %+v", gate)
	}

	setTimes(old)
	report := Evaluate("fixture", class, now)
	if report.EligibleCandidates != 1 {
		t.Fatalf("an idle unit was not eligible: withheld=%+v", report.Withheld)
	}
	if gate := RecheckCandidate(unit, class, now); !gate.Passed {
		t.Fatalf("an idle unit failed the recheck: %+v", gate)
	}

	previousAge := maxAgeTraversalEntries
	maxAgeTraversalEntries = 8
	t.Cleanup(func() { maxAgeTraversalEntries = previousAge })
	report = Evaluate("fixture", class, now)
	if report.MatchedCandidates != 1 || report.EligibleCandidates != 0 {
		t.Fatalf("an incompletely walked unit: matched=%d eligible=%d", report.MatchedCandidates, report.EligibleCandidates)
	}
	if len(report.Withheld) != 1 || !strings.HasPrefix(report.Withheld[0].Reason, "indeterminate:age walk: traversal_limit_exceeded") {
		t.Fatalf("withheld=%+v", report.Withheld)
	}
	gate := RecheckCandidate(unit, class, now)
	if gate.Passed || gate.Err == nil || !strings.HasPrefix(gate.Reason, "candidate_gate_indeterminate:age walk: traversal_limit_exceeded") {
		t.Fatalf("recheck=%+v", gate)
	}

	// A self age comes from the directory alone, so the same incomplete walk
	// leaves the unit a candidate with an incomplete size. The directory's
	// change time is the moment setTimes ran, hence the later clock.
	class.Age = config.AgePolicy{Source: "self", MinAgeHours: 24, ExcludeGlobs: []string{}}
	if report := Evaluate("fixture", class, now.Add(48*time.Hour)); report.EligibleCandidates != 1 {
		t.Fatalf("a self-aged unit past the size bound was not eligible: withheld=%+v", report.Withheld)
	}
}

// A whole worktree aged by its contents follows the same rule.
func TestWholeWorktreeRecursiveAgeRefusesAnIncompleteWalk(t *testing.T) {
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	main := filepath.Join(root, "main")
	gitRun(t, root, "init", "-q", "--bare", "-b", "main", origin)
	gitRun(t, root, "clone", "-q", origin, main)
	gitRun(t, main, "commit", "--allow-empty", "-qm", "one")
	gitRun(t, main, "push", "-q", "origin", "main")
	trees := filepath.Join(root, "trees")
	if err := os.Mkdir(trees, 0o755); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(trees, "wide")
	gitRun(t, main, "worktree", "add", "-q", "-b", "wt-wide", linked)
	for i := 0; i < 24; i++ {
		if err := os.WriteFile(filepath.Join(linked, fmt.Sprintf("file-%02d.txt", i)), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, linked, "add", ".")
	gitRun(t, linked, "commit", "-qm", "files")
	gitRun(t, linked, "push", "-q", "-u", "origin", "wt-wide")

	class := worktreeClass(t, trees, 1)
	class.Age = config.AgePolicy{Source: "recursive", MinAgeHours: 24, ExcludeGlobs: []string{}}
	later := time.Now().Add(48 * time.Hour)

	if report := Evaluate("trees", class, later); report.EligibleCandidates != 1 {
		t.Fatalf("a fully walked idle worktree was not eligible: withheld=%+v retained=%+v", report.Withheld, report.Retained)
	}
	if gate := RecheckCandidate(linked, class, later); !gate.Passed {
		t.Fatalf("a fully walked idle worktree failed the recheck: %+v", gate)
	}
	if report := Evaluate("trees", class, time.Now().Add(time.Hour)); report.EligibleCandidates != 0 {
		t.Fatalf("a worktree written an hour ago was eligible: %+v", report.Candidates)
	}

	// The size-only bound does not limit a walk that reads an age.
	previous := maxTraversalEntries
	maxTraversalEntries = 8
	t.Cleanup(func() { maxTraversalEntries = previous })
	if report := Evaluate("trees", class, later); report.EligibleCandidates != 1 {
		t.Fatalf("the size bound cut an age walk short: withheld=%+v", report.Withheld)
	}

	previousAge := maxAgeTraversalEntries
	maxAgeTraversalEntries = 8
	t.Cleanup(func() { maxAgeTraversalEntries = previousAge })

	report := Evaluate("trees", class, later)
	if report.EligibleCandidates != 0 {
		t.Fatalf("an incompletely walked worktree was eligible: %+v", report.Candidates)
	}
	if len(report.Withheld) != 1 || !strings.HasPrefix(report.Withheld[0].Reason, "indeterminate:age walk: traversal_limit_exceeded") {
		t.Fatalf("withheld=%+v", report.Withheld)
	}
	gate := RecheckCandidate(linked, class, later)
	if gate.Passed || gate.Err == nil || !strings.HasPrefix(gate.Reason, "candidate_gate_indeterminate:age walk: traversal_limit_exceeded") {
		t.Fatalf("recheck=%+v", gate)
	}
}

func TestWorktreeSelfAgeDoesNotInspectDescendants(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: "+filepath.Join(t.TempDir(), "missing")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// A self-age check must not hit even the hard recursive depth limit.
	deep := root
	for i := 0; i < 130; i++ {
		deep = filepath.Join(deep, "g")
	}
	if err := os.MkdirAll(deep, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	if err := os.Chtimes(root, old, old); err != nil {
		t.Fatal(err)
	}
	class := basicClass(filepath.Dir(root))
	class.Handler = "worktree_reclaim"
	class.Destroy = &config.Destroy{Scope: "worktree"}
	class.VcsSynced = &config.VcsSynced{Remote: "origin"}
	class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}
	class.Age = config.AgePolicy{Source: "self", MinAgeHours: 24}
	if gate := RecheckCandidate(root, class, now); !gate.Passed {
		t.Fatalf("self age walked descendants or used ctime: %+v", gate)
	}
}

func TestDiscoveryBudgetAndExclusionCoverage(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "excluded", "hidden"), 0700); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Roots[0].ExcludeNames = []string{"excluded"}
	report := Evaluate("coverage", class, time.Now())
	rr := report.Roots[0]
	if !rr.DiscoveryComplete || rr.ExcludedEntries != 1 || rr.ExclusionCoverage != "visited_entries_only" {
		t.Fatalf("%+v", rr)
	}
	old := maxTraversalEntries
	maxTraversalEntries = 1
	t.Cleanup(func() { maxTraversalEntries = old })
	if err := os.WriteFile(filepath.Join(root, "other"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	report = Evaluate("bounded", class, time.Now())
	rr = report.Roots[0]
	// An entries overflow truncates the root rather than refusing the class;
	// the budget evidence and incomplete-discovery marking stay.
	if rr.DiscoveryComplete || rr.Status != "truncated" || rr.Budget == nil || rr.Budget.Phase != "discovery" || rr.Budget.TraversalUnit != root || rr.Budget.Limit != 1 || rr.Budget.Consumed != 2 {
		t.Fatalf("%+v", rr)
	}
}

// An entry-limit overflow is landfill scale, not a malformed layout
// (boundedfs.EntryLimit). Discovery keeps the walked prefix and marks the
// root truncated instead of poisoning the class: os-temp style classes have
// one huge root and healthy siblings, and one truncated root currently
// refuses the whole class on every run. Depth overflows, deadlines, and any
// other discovery error still mark the class indeterminate.
func TestDiscoveryEntryLimitTruncatesRootKeepsMatches(t *testing.T) {
	root := t.TempDir()
	class := basicClass(root)
	class.Roots[0].AllChildren = true
	class.NameGlobs = []string{"keep-*"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1}
	for _, name := range []string{"keep-a", "keep-b"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	previous := maxTraversalEntries
	maxTraversalEntries = 1
	t.Cleanup(func() { maxTraversalEntries = previous })

	report := Evaluate("truncated-root", class, time.Now())
	rr := report.Roots[0]
	if rr.Status != "truncated" || rr.DiscoveryComplete {
		t.Fatalf("root = %+v, want status truncated with incomplete discovery", rr)
	}
	if rr.Budget == nil || rr.Budget.Phase != "discovery" {
		t.Fatalf("root budget = %+v, want discovery LimitError evidence", rr.Budget)
	}
	if !report.Truncated {
		t.Fatal("report.Truncated must be set so judged classes still refuse")
	}
	if report.State != "healthy" {
		t.Fatalf("state = %q, want healthy on a truncated root", report.State)
	}
	// The walked prefix survives: with an entry budget of 1, exactly one
	// candidate is visited before the limit trips. boundedfs.Walk does not
	// sort entries, so the visited name follows the filesystem's directory
	// order. Only the count is asserted here.
	if got := candidatePaths(report); len(got) != 1 {
		t.Fatalf("matched = %v, want exactly one walked candidate", got)
	}
	if report.MatchedCandidates != 1 {
		t.Fatalf("matched = %d, want 1", report.MatchedCandidates)
	}
	if status := assertionStatus(report.Assertions, "all_roots_present"); status != "passed" {
		t.Fatalf("all_roots_present = %q, want passed: a truncated root is present", status)
	}
}

// A truncated root must refuse judged evaluation: judgment needs a complete
// discovery pass to bound its verdicts (app/judgment.go refuses on
// report.Truncated). The report stays healthy for planning, but the judged
// wrapper sees Truncated and stops, so only the auto path relaxes.
func TestJudgedEvaluationStillRefusesOnTruncatedRoot(t *testing.T) {
	root := t.TempDir()
	class := basicClass(root)
	class.Judgment = &config.Judgment{PolicyRoot: t.TempDir(), Policy: "absent.md"}
	if _, err := os.Stat(filepath.Join(class.Judgment.PolicyRoot, "absent.md")); err == nil {
		t.Fatal("policy must be absent")
	}
	for _, name := range []string{"one", "two"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	previous := maxTraversalEntries
	maxTraversalEntries = 1
	t.Cleanup(func() { maxTraversalEntries = previous })

	report := Evaluate("judged", class, time.Now())
	if !report.Truncated {
		t.Fatalf("truncated = %+v", report.Truncated)
	}
	if len(report.Roots) == 0 || report.Roots[0].Status != "truncated" {
		t.Fatalf("roots = %+v", report.Roots)
	}
}

// Depth overflow is a loop or a malformed layout, not landfill: it keeps
// poisoning the class (boundedfs.EntryLimit separates the two kinds).
// MaxDepth is a const, so the fixture is a real tree deep enough to cross it.
func TestDiscoveryDepthLimitStillIndeterminate(t *testing.T) {
	root := t.TempDir()
	deep := root
	for i := 0; i < boundedfs.MaxDepth; i++ {
		deep = filepath.Join(deep, fmt.Sprintf("d%03d", i))
	}
	if err := os.MkdirAll(filepath.Join(deep, "leaf"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Roots[0].MaxDepth = boundedfs.MaxDepth

	report := Evaluate("deep", class, time.Now())
	if report.State != "indeterminate" {
		t.Fatalf("state = %q, want indeterminate on depth overflow", report.State)
	}
	rr := report.Roots[0]
	if rr.Status != "indeterminate" || rr.DiscoveryComplete {
		t.Fatalf("root = %+v", rr)
	}
	if rr.Budget == nil || rr.Budget.Kind != "depth" {
		t.Fatalf("budget = %+v, want a depth LimitError", rr.Budget)
	}
}

func TestProtectionMarkerFollowsOnlyDeclaredBoundaryAlias(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	target := filepath.Join(root, "checkout", "build")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "checkout", "KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(parent, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	class := config.Class{ProtectMarkers: []string{"KEEP"}}
	ctx := context.Background()
	if marker, err := ProtectionMarkerWithin(ctx, filepath.Join(alias, "checkout", "build"), alias, class); marker != "KEEP" || err != nil {
		t.Fatalf("boundary alias: marker=%q err=%v", marker, err)
	}
	if marker, err := ProtectionMarkerWithin(ctx, filepath.Join(alias, "checkout", "build"), parent, class); marker != "" || err == nil {
		t.Fatalf("symlink below boundary: marker=%q err=%v", marker, err)
	}
}

func TestProtectionMarkerWithinEdgeCases(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "root")
	target := filepath.Join(root, "checkout", "build")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	class := config.Class{ProtectMarkers: []string{"KEEP"}}
	ctx := context.Background()
	check := func(name, path, boundary, want string, wantErr bool) {
		t.Helper()
		marker, err := ProtectionMarkerWithin(ctx, path, boundary, class)
		if marker != want || (err != nil) != wantErr {
			t.Fatalf("%s: marker=%q err=%v, want marker=%q err=%v", name, marker, err, want, wantErr)
		}
	}
	check("unmarked", target, root, "", false)
	check("boundary is the candidate", target, target, "", false)
	check("candidate outside boundary", base, root, "", true)
	check("sibling sharing a name prefix", filepath.Join(base, "root-other"), root, "", true)
	check("unclean candidate", target+"/", root, "", true)
	check("unclean boundary", target, root+"/", "", true)
	check("relative boundary", target, "root", "", true)

	// A marker counts whatever its type: file, directory, or dangling symlink.
	for _, place := range []func(string) error{
		func(p string) error { return os.WriteFile(p, nil, 0o600) },
		func(p string) error { return os.Mkdir(p, 0o700) },
		func(p string) error { return os.Symlink(filepath.Join(base, "missing"), p) },
	} {
		marker := filepath.Join(root, "KEEP")
		if err := place(marker); err != nil {
			t.Fatal(err)
		}
		check("marker at the boundary", target, root, "KEEP", false)
		if err := os.RemoveAll(marker); err != nil {
			t.Fatal(err)
		}
	}

	// A symlink below the boundary cannot route the walk around a pin: it
	// is refused even when the directory it names carries no marker.
	elsewhere := filepath.Join(base, "elsewhere")
	if err := os.MkdirAll(filepath.Join(elsewhere, "build"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check("pinned boundary reached through a lower symlink", filepath.Join(root, "link", "build"), root, "KEEP", false)
	if err := os.Remove(filepath.Join(root, "KEEP")); err != nil {
		t.Fatal(err)
	}
	check("unpinned walk through a lower symlink", filepath.Join(root, "link", "build"), root, "", true)
}
