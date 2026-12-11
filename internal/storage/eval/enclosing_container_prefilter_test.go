package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestUnselectableReasonRejectsMappedPathWithoutContainerAncestor(t *testing.T) {
	root := t.TempDir()
	class := enclosingCompilerClass(root)
	wrong := filepath.Join(root, "anx", "src", "routes", "chat", "artifacts")
	if _, ok := class.Sentinels["enclosing"].ParentFilesByCandidate[filepath.Base(wrong)]; !ok {
		t.Fatal("fixture must be mapped so a mapping-only precheck would return empty")
	}
	got := unselectableReason(wrong, class)
	if got == "" || !strings.Contains(got, "no enclosing container") {
		t.Fatalf("mapped wrong-scope path was selectable: %q", got)
	}

	plausible := filepath.Join(root, "pkg", ".build", "arm64-apple-macosx", "debug")
	if got := unselectableReason(plausible, class); got != "" {
		t.Fatalf("path with a container ancestor was rejected lexically: %q", got)
	}

	dirty := root + string(filepath.Separator) + "." + string(filepath.Separator) + "artifacts"
	if got := unselectableReason(dirty, class); got != "" {
		t.Fatalf("non-canonical path must stay unknown: %q", got)
	}

	deep := root
	for i := 0; i < boundedfs.MaxDepth+2; i++ {
		deep = filepath.Join(deep, "n")
	}
	deep = filepath.Join(deep, "artifacts")
	if got := unselectableReason(deep, class); got != "" {
		t.Fatalf("over-bound path must stay unknown for the full sentinel: %q", got)
	}

	unrequired := enclosingCompilerClass(root)
	unrequired.RequireSentinels = []string{"ignored", "untracked"}
	if got := unselectableReason(wrong, unrequired); got != "" {
		t.Fatalf("unrequired enclosing sentinel must not prefilter: %q", got)
	}

	parentOnly := enclosingCompilerClass(root)
	parentOnly.Sentinels = map[string]config.Sentinel{"manifest": {Type: "parent_has_file", ParentFilesByCandidate: map[string]config.ParentFiles{
		"artifacts": {AllOf: []string{"package.json"}},
		"debug":     {AllOf: []string{"Package.swift"}},
	}}}
	parentOnly.RequireSentinels = []string{"manifest"}
	if got := unselectableReason(wrong, parentOnly); got != "" {
		t.Fatalf("parent_has_file without a required enclosing container must keep old matching: %q", got)
	}
}

func TestRequiredEnclosingContainerPrefilterSkipsWrongScopeBeforeGit(t *testing.T) {
	root := t.TempDir()
	swift := filepath.Join(root, "swift")
	initGitWorktree(t, swift, ".build/\n")
	if err := os.WriteFile(filepath.Join(swift, "Package.swift"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	direct := filepath.Join(swift, ".build", "debug")
	nested := filepath.Join(swift, ".build", "arm64-apple-macosx", "release")
	ambiguous := filepath.Join(swift, ".build", ".build", "index")
	for _, dir := range []string{direct, nested, ambiguous, filepath.Join(swift, ".build", "checkouts", "pkg")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(direct, "a.o"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "b.o"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(swift, ".build", "checkouts", "pkg", ".npmrc"), []byte("fixture-name-only\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	realParent := filepath.Join(swift, ".build", "real")
	if err := os.MkdirAll(filepath.Join(realParent, "debug"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(swift, ".build", "link")); err != nil {
		t.Fatal(err)
	}

	anx := filepath.Join(root, "anx")
	initGitWorktree(t, anx, "artifacts/\n")
	wrong := []string{
		filepath.Join(anx, "src", "routes", "chat", "artifacts"),
		filepath.Join(anx, ".anx-workspace", "artifacts"),
	}
	for i := 0; i < 16; i++ {
		wrong = append(wrong, filepath.Join(anx, "src", "routes", "mod-"+twoDigits(i), "artifacts"))
	}
	wrong = append(wrong,
		filepath.Join(anx, "web", "debug"),
		filepath.Join(anx, "pkg", "release"),
		filepath.Join(anx, "cache", "index"),
	)
	for _, dir := range wrong {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "keep"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	class := enclosingCompilerClass(root)
	class.HandlerParameters.Discovery.WorktreeMaxDepth = 1
	report := Evaluate("compiler-output", class, time.Now().Add(time.Second))

	if report.DiscoveredCandidates < len(wrong)+2 {
		t.Fatalf("discovery truncated: discovered=%d want at least %d; truncated=%v", report.DiscoveredCandidates, len(wrong)+2, report.Truncated)
	}
	if report.Truncated {
		t.Fatal("discovery was truncated")
	}

	matched := map[string]bool{}
	for _, path := range report.MatchedPaths {
		matched[path] = true
		for _, dir := range wrong {
			if path == dir {
				t.Fatalf("wrong-scope path counted as matched: %s", path)
			}
		}
	}
	if !matched[direct] || !matched[nested] {
		t.Fatalf("real inner compiler dirs were not matched: %v", report.MatchedPaths)
	}
	if !matched[ambiguous] {
		t.Fatalf("nested ambiguous container was prefiltered instead of running the full sentinel: matched=%v", report.MatchedPaths)
	}

	foundDirect, foundNested := false, false
	for _, candidate := range report.Candidates {
		if candidate.Path == direct {
			foundDirect = true
		}
		if candidate.Path == nested {
			foundNested = true
		}
		if filepath.Base(candidate.Path) != "debug" && filepath.Base(candidate.Path) != "release" {
			t.Fatalf("eligible candidate is not inner compiler output: %s", candidate.Path)
		}
		if strings.Contains(candidate.Path, "checkouts") || strings.Contains(candidate.Path, "anx") {
			t.Fatalf("wrong-scope or checkout path became eligible: %s", candidate.Path)
		}
	}
	if !foundDirect || !foundNested {
		t.Fatalf("real inner compiler was not selected: eligible=%+v withheld=%+v", report.Candidates, report.Withheld)
	}

	unselectableEvidence := 0
	for _, evidence := range report.EvidenceSample {
		if evidence.Outcome == "unselectable" {
			unselectableEvidence++
			if !strings.Contains(strings.Join(evidence.Details, " "), "no enclosing container") {
				t.Fatalf("unselectable evidence was not the enclosing precheck: %+v", evidence)
			}
		}
	}
	if unselectableEvidence == 0 {
		t.Fatalf("wrong-scope paths were not visible as unselectable: %+v", report.EvidenceSample)
	}

	withheldWrong := 0
	for _, candidate := range report.Withheld {
		for _, dir := range wrong {
			if candidate.Path == dir {
				withheldWrong++
				if !strings.Contains(candidate.Reason, "no enclosing container") {
					t.Fatalf("wrong-scope withheld reason=%q", candidate.Reason)
				}
			}
		}
		if candidate.Path == ambiguous && !strings.Contains(candidate.Reason, "ambiguous enclosing container") {
			t.Fatalf("nested container was not ambiguous: %s", candidate.Reason)
		}
	}
	if withheldWrong != 0 {
		t.Fatalf("unselectable paths must not contaminate matched-candidate withholding: %+v", report.Withheld)
	}
	if len(report.Withheld) != report.MatchedCandidates-report.EligibleCandidates {
		t.Fatalf("withheld accounting mismatch: matched=%d eligible=%d withheld=%d", report.MatchedCandidates, report.EligibleCandidates, len(report.Withheld))
	}

	if _, ok := report.trackedStates[anx]; ok {
		t.Fatalf("wrong-scope worktree was tracked-VCS prefetched: %+v", report.trackedStates)
	}
	if _, ok := report.trackedStates[swift]; !ok {
		t.Fatalf("real compiler worktree was not probed: %+v", report.trackedStates)
	}

	linked := filepath.Join(swift, ".build", "link", "debug")
	class.RequireSentinels = []string{"enclosing"}
	recheck := RecheckCandidate(linked, class, time.Now().Add(time.Second))
	if recheck.Passed || !strings.Contains(recheck.Reason, "symlink") {
		t.Fatalf("symlink parent was not refused: %+v", recheck)
	}
	if _, err := os.Lstat(filepath.Join(swift, ".build", "checkouts", "pkg", ".npmrc")); err != nil {
		t.Fatal(err)
	}
}

func TestUnrequiredEnclosingSentinelKeepsWrongScopeSelectable(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	initGitWorktree(t, worktree, "artifacts/\n")
	wrong := filepath.Join(worktree, "src", "routes", "artifacts")
	if err := os.MkdirAll(wrong, 0o755); err != nil {
		t.Fatal(err)
	}
	class := enclosingCompilerClass(root)
	class.RequireSentinels = []string{"ignored", "untracked"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.MatchedCandidates != 1 || report.MatchedPaths[0] != wrong {
		t.Fatalf("unrequired enclosing must keep old matching: matched=%v", report.MatchedPaths)
	}
	if _, ok := report.trackedStates[worktree]; !ok {
		t.Fatalf("old behavior must still probe the worktree: %+v", report.trackedStates)
	}
}
