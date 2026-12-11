package eval

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestCompilerOutputDiscoverySelectsInnerDirectories(t *testing.T) {
	root, worktree := compilerOutputTree(t, compilerOutputOptions{})
	class := enclosingCompilerClass(root)
	report := Evaluate("compiler-output", class, time.Now().Add(time.Second))
	if report.DiscoveredCandidates != 2 {
		t.Fatalf("discovered=%d want 2 (debug and architecture/debug): paths=%v evidence=%+v", report.DiscoveredCandidates, report.MatchedPaths, report.EvidenceSample)
	}
	got := map[string]bool{}
	for _, path := range report.MatchedPaths {
		got[path] = true
		if filepath.Base(path) != "debug" {
			t.Fatalf("discovered non-compiler path %s", path)
		}
		if strings.Contains(path, "checkouts") || strings.Contains(path, "repositories") || filepath.Base(path) == ".build" {
			t.Fatalf("store or container was selected: %s", path)
		}
	}
	direct := filepath.Join(worktree, ".build", "debug")
	nested := filepath.Join(worktree, ".build", "arm64-apple-macosx", "debug")
	if !got[direct] || !got[nested] {
		t.Fatalf("matched=%v want %s and %s", report.MatchedPaths, direct, nested)
	}
	if report.EligibleCandidates != 2 {
		t.Fatalf("eligible=%d want 2; withheld=%+v evidence=%+v", report.EligibleCandidates, report.Withheld, report.EvidenceSample)
	}
	for _, candidate := range report.Candidates {
		if candidate.Path != candidate.Identifier && filepath.Base(candidate.Path) != "debug" {
			t.Fatalf("candidate %s is not an inner debug directory", candidate.Path)
		}
		joined := strings.Join(evidenceDetails(report, candidate.Path), " ")
		if !strings.Contains(joined, "enclosing_container="+filepath.Join(worktree, ".build")) {
			t.Fatalf("eligible evidence did not name the enclosing container: %v", report.EvidenceSample)
		}
		if !strings.Contains(joined, "owner_package="+worktree) || !strings.Contains(joined, "Package.swift") {
			t.Fatalf("eligible evidence did not name the owner package: %v", report.EvidenceSample)
		}
	}
}

func TestCompilerOutputSurvivesParentTrackedModification(t *testing.T) {
	root, worktree := compilerOutputTree(t, compilerOutputOptions{})
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, worktree, "add", "README.md")
	class := enclosingCompilerClass(root)
	report := Evaluate("compiler-output", class, time.Now().Add(time.Second))
	if report.State != "healthy" || report.EligibleCandidates != 2 {
		t.Fatalf("parent tracked edit blocked compiler output: state=%s eligible=%d withheld=%+v evidence=%+v", report.State, report.EligibleCandidates, report.Withheld, report.EvidenceSample)
	}
}

func TestEnclosingSentinelRejectsBareDebugAndMissingManifest(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	initGitWorktree(t, worktree, ".build/\n")
	if err := os.WriteFile(filepath.Join(worktree, "Package.swift"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(worktree, "debug")
	if err := os.Mkdir(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bare, "a.o"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	orphanBuild := filepath.Join(worktree, "other", ".build", "debug")
	if err := os.MkdirAll(orphanBuild, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphanBuild, "b.o"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	class := enclosingCompilerClass(root)
	report := Evaluate("compiler-output", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 {
		t.Fatalf("bare or unproven debug became eligible: %+v", report.Candidates)
	}
	reasons := withheldReasons(report)
	if !hasReasonContaining(reasons, "no enclosing container") && !hasReasonContaining(reasons, "missing Package.swift beside enclosing container") {
		t.Fatalf("bare or unproven debug must fail enclosing sentinel: %v", reasons)
	}
}

func TestEnclosingSentinelRefusesUnknownMissingAndAmbiguousAncestors(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	initGitWorktree(t, worktree, ".build/\nbuild/\n")
	if err := os.WriteFile(filepath.Join(worktree, "Package.swift"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	unknown := filepath.Join(worktree, "build", "debug")
	if err := os.MkdirAll(unknown, 0o755); err != nil {
		t.Fatal(err)
	}
	ambiguous := filepath.Join(worktree, ".build", ".build", "debug")
	if err := os.MkdirAll(ambiguous, 0o755); err != nil {
		t.Fatal(err)
	}
	class := enclosingCompilerClass(root)
	report := Evaluate("compiler-output", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 {
		t.Fatalf("unknown or ambiguous ancestor became eligible: %+v", report.Candidates)
	}
	reasons := withheldReasons(report)
	foundUnselectable := false
	for _, evidence := range report.EvidenceSample {
		if evidence.Path == unknown && evidence.Outcome == "unselectable" {
			foundUnselectable = true
		}
	}
	if !foundUnselectable {
		t.Fatalf("outside-container path was not reported as unselectable: %+v", report.EvidenceSample)
	}
	recheck := RecheckCandidate(unknown, class, time.Now().Add(time.Second))
	if recheck.Passed || !strings.Contains(recheck.Reason, "no enclosing container") {
		t.Fatalf("full recheck must still refuse the outside-container path: %+v", recheck)
	}
	if !hasReasonContaining(reasons, "ambiguous enclosing container") {
		t.Fatalf("nested container was not ambiguous: %v", reasons)
	}
}

func TestEnclosingSentinelRefusesSymlinkAndNonCanonicalParents(t *testing.T) {
	root, worktree := compilerOutputTree(t, compilerOutputOptions{})
	realParent := filepath.Join(worktree, ".build", "real")
	if err := os.MkdirAll(filepath.Join(realParent, "debug"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realParent, "debug", "a.o"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(worktree, ".build", "link")); err != nil {
		t.Fatal(err)
	}
	class := enclosingCompilerClass(root)
	class.RequireSentinels = []string{"enclosing"}
	linkedDebug := filepath.Join(worktree, ".build", "link", "debug")
	recheck := RecheckCandidate(linkedDebug, class, time.Now().Add(time.Second))
	if recheck.Passed || !strings.Contains(recheck.Reason, "symlink") {
		t.Fatalf("symlink parent was not refused: %+v", recheck)
	}

	nonCanonical := worktree + string(filepath.Separator) + "." + string(filepath.Separator) + ".build" + string(filepath.Separator) + "debug"
	recheck = RecheckCandidate(nonCanonical, class, time.Now().Add(time.Second))
	if recheck.Passed {
		t.Fatalf("non-canonical candidate path was accepted: %+v", recheck)
	}
}

func TestEnclosingWalkBudgetIsIndeterminate(t *testing.T) {
	root, worktree := compilerOutputTree(t, compilerOutputOptions{})
	class := enclosingCompilerClass(root)
	class.RequireSentinels = []string{"enclosing"}
	class.HandlerParameters.Discovery.ArtifactMaxDepth = 1
	nested := filepath.Join(worktree, ".build", "arm64-apple-macosx", "debug")
	recheck := RecheckCandidate(nested, class, time.Now().Add(time.Second))
	if recheck.Passed || !strings.Contains(recheck.Reason, "walk budget exceeded") {
		t.Fatalf("deep enclosing walk was not indeterminate: %+v", recheck)
	}
}

func TestParentHasFileStillRequiresImmediateParent(t *testing.T) {
	root, worktree := compilerOutputTree(t, compilerOutputOptions{})
	class := enclosingCompilerClass(root)
	class.Sentinels = map[string]config.Sentinel{"manifest": {Type: "parent_has_file", ParentFilesByCandidate: map[string]config.ParentFiles{
		".build": {AllOf: []string{"Package.swift"}},
		"debug":  {AllOf: []string{"Package.swift"}},
	}}}
	class.RequireSentinels = []string{"manifest"}
	class.HandlerParameters.Discovery.ArtifactNames = []string{".build", "debug"}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 1 || filepath.Base(report.Candidates[0].Path) != ".build" {
		t.Fatalf("legacy parent_has_file must still admit only the immediate .build: candidates=%+v withheld=%+v", report.Candidates, report.Withheld)
	}
	for _, candidate := range report.Withheld {
		if filepath.Base(candidate.Path) == "debug" && !strings.Contains(candidate.Reason, "missing Package.swift") && !strings.Contains(candidate.Reason, "candidate has no parent-file rule") {
			t.Fatalf("nested debug must fail immediate-parent proof: %s", candidate.Reason)
		}
	}
	if _, err := os.Lstat(filepath.Join(worktree, ".build", "checkouts")); err != nil {
		t.Fatalf("legacy evaluation must not touch checkouts: %v", err)
	}
}

func TestEnclosingFailedGateKeepsExactInnerTarget(t *testing.T) {
	root, worktree := compilerOutputTree(t, compilerOutputOptions{freshDebug: true})
	class := enclosingCompilerClass(root)
	class.Age.MinAgeHours = 24
	report := Evaluate("compiler-output", class, time.Now().Add(time.Second))
	direct := filepath.Join(worktree, ".build", "debug")
	found := false
	for _, candidate := range report.Withheld {
		if candidate.Path == direct {
			found = true
			if candidate.Path != direct || strings.Contains(candidate.Path, "checkouts") {
				t.Fatalf("failed gate widened the target: %+v", candidate)
			}
		}
	}
	if !found {
		t.Fatalf("fresh inner debug was not withheld on its exact path: %+v", report.Withheld)
	}
	if _, err := os.Lstat(filepath.Join(worktree, ".build", "checkouts", "pkg", ".npmrc")); err != nil {
		t.Fatal(err)
	}
}

func TestEnclosingAgeIgnoresCheckoutMetadata(t *testing.T) {
	root, worktree := compilerOutputTree(t, compilerOutputOptions{staleDebug: true, freshCheckout: true})
	class := enclosingCompilerClass(root)
	class.Age = config.AgePolicy{Source: "recursive", MinAgeHours: 24, ExcludeGlobs: []string{}}
	report := Evaluate("compiler-output", class, time.Now().Add(time.Second))
	direct := filepath.Join(worktree, ".build", "debug")
	for _, candidate := range report.Candidates {
		if candidate.Path == direct {
			return
		}
	}
	t.Fatalf("fresh checkout metadata retained compiler output: withheld=%+v", report.Withheld)
}

func TestEnclosingTrackedContentBlocksInnerCandidate(t *testing.T) {
	root, worktree := compilerOutputTree(t, compilerOutputOptions{})
	tracked := filepath.Join(worktree, ".build", "debug", "tracked.o")
	if err := os.WriteFile(tracked, []byte("tracked"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, worktree, "add", "-f", ".build/debug/tracked.o")
	runGit(t, worktree, "commit", "-qm", "track compiler output")
	class := enclosingCompilerClass(root)
	report := Evaluate("compiler-output", class, time.Now().Add(time.Second))
	direct := filepath.Join(worktree, ".build", "debug")
	nested := filepath.Join(worktree, ".build", "arm64-apple-macosx", "debug")
	withheldDirect := false
	for _, candidate := range report.Withheld {
		if candidate.Path != direct {
			continue
		}
		withheldDirect = true
		// Force-adding a file under `.build/debug` makes the path not ignored,
		// so the conjunctive git_ignored sentinel fails first. git_tracked_empty
		// would also fail if it ran. Either reason is the tracked inner target
		// being withheld, not a sibling.
		if !strings.Contains(candidate.Reason, "not ignored") && !strings.Contains(candidate.Reason, "tracked") && !strings.Contains(candidate.Reason, "untracked") {
			t.Fatalf("tracked compiler output withhold reason=%q", candidate.Reason)
		}
	}
	if !withheldDirect {
		t.Fatalf("tracked compiler output was not withheld: candidates=%+v withheld=%+v", report.Candidates, report.Withheld)
	}
	for _, candidate := range report.Candidates {
		if candidate.Path == nested {
			return
		}
	}
	t.Fatalf("tracked content poisoned an unrelated sibling candidate: withheld=%+v", report.Withheld)
}

func TestEnclosingWalkRefusesContainerOutsideWorktree(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Package.swift"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, ".build", "debug")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "a.o"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	class := enclosingCompilerClass(root)
	ok, detail, err := evaluateEnclosingContainerHasFile(context.Background(), outside, class, class.Sentinels["enclosing"])
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatalf("container without a worktree marker was accepted: detail=%s", detail)
	}
	if !strings.Contains(detail, "worktree marker") && !strings.Contains(detail, "escaped declared roots") {
		t.Fatalf("outside-worktree refusal was not the enclosing bound: %s", detail)
	}
}

func TestEnclosingWalkHonorsCanceledContext(t *testing.T) {
	root, worktree := compilerOutputTree(t, compilerOutputOptions{})
	class := enclosingCompilerClass(root)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ok, _, err := evaluateEnclosingContainerHasFile(ctx, filepath.Join(worktree, ".build", "debug"), class, class.Sentinels["enclosing"])
	if ok || err == nil {
		t.Fatalf("canceled enclosing walk passed: ok=%v err=%v", ok, err)
	}
}

func TestEnclosingWalkRefusesCandidateOutsideDeclaredRoots(t *testing.T) {
	root, worktree := compilerOutputTree(t, compilerOutputOptions{})
	class := enclosingCompilerClass(root)
	class.RequireSentinels = []string{"enclosing"}
	class.Roots[0].Path = filepath.Join(root, "other-root")
	if err := os.Mkdir(class.Roots[0].Path, 0o755); err != nil {
		t.Fatal(err)
	}
	recheck := RecheckCandidate(filepath.Join(worktree, ".build", "debug"), class, time.Now().Add(time.Second))
	if recheck.Passed || !strings.Contains(recheck.Reason, "outside declared roots") {
		t.Fatalf("candidate outside declared roots was accepted: %+v", recheck)
	}
}

func TestExactPinsPlusSubActionsDoNotProveInnerCompilerDirs(t *testing.T) {
	root, worktree := compilerOutputTree(t, compilerOutputOptions{})
	class := enclosingCompilerClass(root)
	class.RequireSentinels = []string{"enclosing"}
	class.HandlerParameters.Discovery.ArtifactNames = []string{".build"}
	class.ExactPins = []string{".build"}
	class.Sentinels = map[string]config.Sentinel{"manifest": {Type: "parent_has_file", ParentFilesByCandidate: map[string]config.ParentFiles{
		".build": {AllOf: []string{"Package.swift"}},
	}}}
	class.RequireSentinels = []string{"manifest"}
	class.HandlerParameters.SubActions = []config.SubAction{{Type: "prune_matching_descendants", RelativeGlobs: []string{"debug", "*/debug"}}}
	inner := filepath.Join(worktree, ".build", "debug")
	recheck := RecheckCandidate(inner, class, time.Now().Add(time.Second))
	if recheck.Passed {
		t.Fatalf("config-only inner debug applied under parent_has_file: %+v", recheck)
	}
	if !strings.Contains(recheck.Reason, "candidate has no parent-file rule") && !strings.Contains(recheck.Reason, "missing Package.swift") {
		t.Fatalf("inner debug refusal was not the parent sentinel: %+v", recheck)
	}
}

func TestNewCompilerClassDoesNotUseCheckoutGlobs(t *testing.T) {
	root, _ := compilerOutputTree(t, compilerOutputOptions{})
	class := enclosingCompilerClass(root)
	if len(class.HandlerParameters.SubActions) != 0 {
		t.Fatal("compiler-output class must not encode destroyable descendants as sub_actions")
	}
	for _, name := range class.HandlerParameters.Discovery.ArtifactNames {
		if name == "checkouts" || name == "repositories" || name == ".build" {
			t.Fatalf("compiler-output class selected store or container name %q", name)
		}
	}
}

type compilerOutputOptions struct {
	freshDebug    bool
	staleDebug    bool
	freshCheckout bool
}

func compilerOutputTree(t *testing.T, opts compilerOutputOptions) (string, string) {
	t.Helper()
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	initGitWorktree(t, worktree, ".build/\n")
	if err := os.WriteFile(filepath.Join(worktree, "Package.swift"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	debug := filepath.Join(worktree, ".build", "debug")
	nested := filepath.Join(worktree, ".build", "arm64-apple-macosx", "debug")
	checkouts := filepath.Join(worktree, ".build", "checkouts", "pkg")
	repos := filepath.Join(worktree, ".build", "repositories")
	for _, dir := range []string{debug, nested, checkouts, repos} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(debug, "a.o"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "b.o"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkouts, ".npmrc"), []byte("fixture-name-only\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-48 * time.Hour)
	if opts.staleDebug {
		if err := os.Chtimes(debug, stale, stale); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(debug, "a.o"), stale, stale); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(nested, stale, stale); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(nested, "b.o"), stale, stale); err != nil {
			t.Fatal(err)
		}
	}
	if opts.freshDebug {
		now := time.Now()
		if err := os.Chtimes(filepath.Join(debug, "a.o"), now, now); err != nil {
			t.Fatal(err)
		}
	}
	if opts.freshCheckout {
		now := time.Now()
		if err := os.Chtimes(checkouts, now, now); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(checkouts, ".npmrc"), now, now); err != nil {
			t.Fatal(err)
		}
	}
	return root, worktree
}

func enclosingCompilerClass(root string) config.Class {
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{
		Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
		ArtifactNames: []string{"debug", "release", "index", "artifacts"}, ArtifactMaxDepth: 8, PruneAtArtifactMatch: true,
	}
	class.Roots[0].ExcludeNames = []string{"checkouts", "repositories"}
	class.Sentinels = map[string]config.Sentinel{
		"ignored":   {Type: "git_ignored"},
		"untracked": {Type: "git_tracked_empty"},
		"enclosing": {
			Type:           "enclosing_container_has_file",
			ContainerNames: []string{".build"},
			ParentFilesByCandidate: map[string]config.ParentFiles{
				"debug":     {AllOf: []string{"Package.swift"}},
				"release":   {AllOf: []string{"Package.swift"}},
				"index":     {AllOf: []string{"Package.swift"}},
				"artifacts": {AllOf: []string{"Package.swift"}},
			},
		},
	}
	class.RequireSentinels = []string{"ignored", "untracked", "enclosing"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	return class
}

func initGitWorktree(t *testing.T, worktree, ignore string) {
	t.Helper()
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, worktree, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(worktree, ".gitignore"), []byte(ignore), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, worktree, "add", ".gitignore")
	runGit(t, worktree, "commit", "-qm", "ignore generated output")
}

func runGit(t *testing.T, worktree string, args ...string) {
	t.Helper()
	cmd := exec.Command(testGitBinary(), args...)
	cmd.Dir = worktree
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func withheldReasons(report Report) []string {
	var reasons []string
	for _, candidate := range report.Withheld {
		reasons = append(reasons, candidate.Path+":"+candidate.Reason)
	}
	return reasons
}

func hasReasonContaining(reasons []string, fragment string) bool {
	for _, reason := range reasons {
		if strings.Contains(reason, fragment) {
			return true
		}
	}
	return false
}

func evidenceDetails(report Report, path string) []string {
	var details []string
	for _, evidence := range report.EvidenceSample {
		if evidence.Path == path {
			details = append(details, evidence.Details...)
		}
	}
	return details
}
