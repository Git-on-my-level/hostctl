// Package incumbent normalizes an incumbent cleanup tool's dry-run output into
// the comparison.CandidateSet shape, so that the incumbent authority for disk
// cleanup and hostctl can be held against the same yardstick.
//
// Two dialects are registered. The m4-air reaper scripts print one class per
// invocation as text; macctl cleanup plan --json emits one document covering
// every requested class. The incumbents are the authority, not this package:
// their print formats are the interface, and every field below is derived from
// what they actually emit rather than from what hostctl wishes they emitted.
// Where an incumbent simply does not say something -- tier3 stops naming
// entries after 40, macctl's plan lists reclaim candidates rather than a
// discovered-minus-eligible walk -- that gap is recorded as a note or a
// truncation reason, never smoothed over. Every parse failure returns an error
// and a zero CandidateSet is never returned as if it were an observation,
// because "0 eligible" quietly accepted from a tool that actually failed is the
// exact incident this repository exists to prevent.
package incumbent

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"hostctl/internal/comparison"
)

// Parser ids, one per incumbent dialect that participates in a comparison.
// These strings are part of the comparison bundle's schema: a recorded bundle
// names the parser that produced each observation, so renaming one silently
// would orphan every bundle already on disk.
const (
	IDTier1WorktreeArtifacts = "tier1_worktree_artifacts"
	IDTier2Worktrees         = "tier2_worktrees"
	IDTier3ScratchTmp        = "tier3_scratch_tmp"
	IDTier4DevBundles        = "tier4_dev_bundles"
	// IDMacctlCleanupPlan is Host B's config-driven reclaim tool. One stdout
	// capture covers every class named on its argv; Parse selects the class
	// under comparison rather than returning the whole document.
	IDMacctlCleanupPlan = "macctl_cleanup_plan"
)

// pathForm says how a tier prints the identity of an eligible entry, which
// differs per tier and decides whether the root has to be joined back on.
type pathForm int

const (
	// absolutePath is tier1: the printed entry is already a full path.
	absolutePath pathForm = iota
	// baseName is tier3 and tier4: the printed entry is a bare basename that
	// only means something once joined onto the root from the header line.
	baseName
)

// tier describes one reaper's output dialect. The three reapers grew
// separately and their formats differ in ways that matter -- the header's
// trailing fields, the noun in the eligible header, whether entries carry an
// idle column, where the print cap comes from -- so each difference is data
// here rather than a branch in the parsing code.
type tier struct {
	// id is the registered parser id.
	id string
	// class is the storage class the reaper owns.
	class string
	// label is the bracketed tag the reaper opens its header with.
	label string
	// headerTrailers are the key=value fields printed after root= on the
	// header line, in the order they appear. They are trimmed from the right
	// to recover the root, which is the only way to read a root that contains
	// spaces (tier4's "Omi Dev Bundles" does).
	headerTrailers []string
	// eligibleNoun is the word the reaper uses in its "Eligible ...: N" line.
	eligibleNoun string
	// entry matches one printed eligible line, capturing the identity.
	entry *regexp.Regexp
	// more matches the reaper's own truncation marker, capturing the count of
	// entries it declined to name.
	more *regexp.Regexp
	// form says how to turn a captured identity into an absolute path.
	form pathForm
	// printCap is the fixed number of entries the reaper will print, or 0 when
	// the cap is a flag this parser cannot observe (tier1's --limit) or when
	// the reaper prints everything (tier4).
	printCap int
	// statsNamesMirrorsEligible is true when the STATS names field is filled
	// from the eligible list itself and can therefore cross-check the printed
	// list. Tier1 fills it from what it removed, so under a dry run it is
	// always empty and checks nothing.
	statsNamesMirrorsEligible bool
	// truncates is false for a reaper that always names every eligible entry.
	truncates bool
}

// sizeColumn matches the reaper's human() output right-justified to width 10.
// Every tier prints it, and anchoring on it is what makes the identity that
// follows unambiguous even when that identity contains spaces.
const sizeColumn = `^ {2}( *-?[0-9]+\.[0-9] (?:B|KiB|MiB|GiB|TiB))`

var tiers = map[string]tier{
	IDTier1WorktreeArtifacts: {
		id:             IDTier1WorktreeArtifacts,
		class:          "worktree-artifacts",
		label:          "tier1",
		headerTrailers: []string{"min_idle"},
		eligibleNoun:   "artifacts",
		entry:          regexp.MustCompile(sizeColumn + `  idle= *-?[0-9]+\.[0-9]h  (.+)$`),
		more:           regexp.MustCompile(`^ {2}\.\.\. ([0-9]+) more$`),
		form:           absolutePath,
		printCap:       0, // --limit, defaulting to 200, is not echoed anywhere.
		truncates:      true,
	},
	IDTier3ScratchTmp: {
		id:             IDTier3ScratchTmp,
		class:          "scratch-tmp",
		label:          "tier3",
		headerTrailers: []string{"min_idle"},
		eligibleNoun:   "entries",
		entry:          regexp.MustCompile(sizeColumn + `  (.+)$`),
		more:           regexp.MustCompile(`^ {2}\.\.\. and ([0-9]+) more$`),
		form:           baseName,
		// tier3 prints eligible[:limit][:40]: the 40 is a hard cap in the
		// source, so a run with more than 40 eligible entries can never name
		// them all, whatever --limit is set to.
		printCap:                  40,
		statsNamesMirrorsEligible: true,
		truncates:                 true,
	},
	IDTier4DevBundles: {
		id:                        IDTier4DevBundles,
		class:                     "dev-bundles",
		label:                     "tier4",
		headerTrailers:            []string{"keep", "min_idle"},
		eligibleNoun:              "identities",
		entry:                     regexp.MustCompile(sizeColumn + `  idle= *-?[0-9]+\.[0-9]h  (.+)$`),
		more:                      nil,
		form:                      baseName,
		printCap:                  0, // tier4 iterates the whole eligible list.
		statsNamesMirrorsEligible: true,
		truncates:                 false,
	},
}

// Parsers returns every registered parser id, sorted, so a caller can enumerate
// the incumbents without hardcoding the list a second time.
func Parsers() []string {
	ids := make([]string, 0, len(tiers)+2)
	for id := range tiers {
		ids = append(ids, id)
	}
	ids = append(ids, IDMacctlCleanupPlan)
	ids = append(ids, IDTier2Worktrees)
	ids = append(ids, IDGitCountObjectsGarbage)
	sort.Strings(ids)
	return ids
}

var (
	headerPattern   = regexp.MustCompile(`^\[([a-z0-9]+) (DRY RUN|APPLY)\] root=(.*)$`)
	skipPairPattern = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_.-]*)=(0|[1-9][0-9]*)$`)
	backupsPattern  = regexp.MustCompile(`^(?:Would prune|Pruned) ([0-9]+) crash snapshots;`)
)

// statsLine is the reaper's machine-readable trailer, which the shell wrappers
// read through parse_stats(). Its field order is fixed by the scripts:
// STATS, removed, bytes, errors, names, eligible, total.
type statsLine struct {
	removed  int
	bytes    int64
	errors   int
	names    []string
	eligible int
	total    int64
}

const statsFieldCount = 7

// Parse turns one incumbent dry-run's stdout into the normalized observation
// for class.
//
// class is the storage class under comparison. The m4-air reapers already
// belong to one class, so class may be empty and is then taken from the
// parser; a non-empty value that disagrees with the reaper is an error, not a
// silent override. macctl's document covers several classes at once, so class
// is required there and selects the candidates that belong to it.
//
// It fails closed: an unknown id, a missing or unreadable header, a STATS line
// that does not parse, a macctl document that is not JSON, or any count that
// contradicts the enumerated list is an error. The returned CandidateSet is
// only ever meaningful when err is nil.
func Parse(id, class string, stdout []byte) (comparison.CandidateSet, error) {
	if id == IDMacctlCleanupPlan {
		return parseMacctlCleanupPlan(class, stdout)
	}
	if id == IDTier2Worktrees {
		return parseTier2Worktrees(class, stdout)
	}
	if id == IDGitCountObjectsGarbage {
		return parseGitCountObjectsGarbage(class, stdout)
	}
	spec, known := tiers[id]
	if !known {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent: unknown parser id %q; registered ids are %s", id, strings.Join(Parsers(), ", "))
	}
	if class != "" && class != spec.class {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: class %q does not match this parser's class %q", spec.id, class, spec.class)
	}
	return spec.parse(stdout)
}

var (
	tier2HeaderPattern = regexp.MustCompile(`^\[tier2 (DRY RUN|APPLY)\] base=(.+) root=(.+)$`)
	tier2EntryPattern  = regexp.MustCompile(`^  (\S+)  (/.+)$`)
)

// parseTier2Worktrees reads the whole-worktree incumbent. Its dialect differs
// materially from the artifact reapers: the header names both the owning base
// checkout and the managed root, entries carry branch then absolute path, and
// its STATS trailer has six fields. Keeping the parser explicit prevents a
// permissive common parser from accepting the wrong tool's output.
func parseTier2Worktrees(class string, stdout []byte) (comparison.CandidateSet, error) {
	const expectedClass = "worktrees"
	if class != "" && class != expectedClass {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: class %q does not match this parser's class %q", IDTier2Worktrees, class, expectedClass)
	}
	text := strings.TrimSuffix(string(stdout), "\n")
	if strings.TrimSpace(text) == "" {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: empty stdout; zero eligible must be stated by the tool", IDTier2Worktrees)
	}
	var (
		root, base            string
		eligible, enumerated  int
		haveHeader, haveCount bool
		haveSkips, haveStats  bool
		paths                 []string
		skips                 map[string]int
		notes                 []string
	)
	for number, line := range strings.Split(text, "\n") {
		where := fmt.Sprintf("line %d", number+1)
		switch {
		case strings.HasPrefix(line, "[tier2 "):
			if haveHeader {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: a second header line", IDTier2Worktrees, where)
			}
			match := tier2HeaderPattern.FindStringSubmatch(line)
			if match == nil || match[1] != "DRY RUN" {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: want an exact tier2 DRY RUN header", IDTier2Worktrees, where)
			}
			base, root = filepath.Clean(match[2]), filepath.Clean(match[3])
			if !filepath.IsAbs(base) || !filepath.IsAbs(root) {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: base and root must be absolute", IDTier2Worktrees, where)
			}
			haveHeader = true
		case strings.HasPrefix(line, "Eligible worktrees: "):
			if haveCount {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: a second eligible count", IDTier2Worktrees, where)
			}
			count, err := strconv.Atoi(strings.TrimPrefix(line, "Eligible worktrees: "))
			if err != nil || count < 0 {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: unreadable eligible count %q", IDTier2Worktrees, where, line)
			}
			eligible, haveCount = count, true
		case strings.HasPrefix(line, "Skipped: "):
			if haveSkips {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: a second Skipped line", IDTier2Worktrees, where)
			}
			parsed, err := parseSkips(strings.TrimPrefix(line, "Skipped: "))
			if err != nil {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: %w", IDTier2Worktrees, where, err)
			}
			skips, haveSkips = parsed, true
		case strings.HasPrefix(line, "STATS\t"):
			if haveStats {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: a second STATS trailer", IDTier2Worktrees, where)
			}
			fields := strings.Split(line, "\t")
			if len(fields) != 6 {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: STATS trailer has %d tab-separated fields, want 6", IDTier2Worktrees, where, len(fields))
			}
			removed, removedErr := strconv.Atoi(fields[1])
			errorsCount, errorsErr := strconv.Atoi(fields[3])
			statsEligible, eligibleErr := strconv.Atoi(fields[5])
			if removedErr != nil || errorsErr != nil || eligibleErr != nil {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: STATS numeric fields are malformed", IDTier2Worktrees, where)
			}
			if removed != 0 || errorsCount != 0 || fields[4] != "" {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: a dry run must report zero removals, zero errors, and no removed names", IDTier2Worktrees, where)
			}
			if haveCount && statsEligible != eligible {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: STATS reports %d eligible but the header reports %d", IDTier2Worktrees, statsEligible, eligible)
			}
			haveStats = true
		case tier2EntryPattern.MatchString(line):
			match := tier2EntryPattern.FindStringSubmatch(line)
			path := filepath.Clean(match[2])
			if !haveHeader {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: candidate appeared before the root header", IDTier2Worktrees, where)
			}
			if path == root || !strings.HasPrefix(path, root+string(filepath.Separator)) {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: candidate %q lies outside declared root %q", IDTier2Worktrees, where, path, root)
			}
			paths = append(paths, path)
			enumerated++
		}
	}
	if !haveHeader {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: no tier2 DRY RUN header", IDTier2Worktrees)
	}
	if !haveCount {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: no Eligible worktrees line", IDTier2Worktrees)
	}
	if !haveStats {
		notes = append(notes, "no STATS trailer (the run omitted --stats); EligibleCount has no machine-readable cross-check")
	}
	if !haveSkips {
		skips = map[string]int{}
		notes = append(notes, "no Skipped line; tier2 prints one whenever its skip tally is non-empty")
	}
	if count := skips["base-registry-error"]; count > 0 {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: base-registry-error=%d means the registry population was not observable", IDTier2Worktrees, count)
	}
	if count := skips["tick-deadline"]; count > 0 {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: tick-deadline=%d means unvisited registry entries have no count or path denominator", IDTier2Worktrees, count)
	}
	complete := enumerated == eligible
	truncation := ""
	if enumerated > eligible {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: enumerated %d candidates but reports only %d eligible", IDTier2Worktrees, enumerated, eligible)
	}
	if !complete {
		truncation = fmt.Sprintf("tier2 named %d of %d eligible worktrees; its --limit is not echoed in stdout", enumerated, eligible)
	}
	matched := eligible
	for reason, count := range skips {
		// tier2's registry includes linked worktrees owned by other base
		// checkouts. Those entries are explicitly outside this class's root and
		// are not members of the matched population hostctl reports.
		if reason != "out-of-scope" {
			matched += count
		}
	}
	matchedComplete := complete && matched == eligible
	matchedTruncation := ""
	if !matchedComplete {
		matchedTruncation = fmt.Sprintf("tier2 names eligible worktrees but not %d matched worktrees withheld by in-scope gates", matched-eligible)
	}
	if skipped := skips["out-of-scope"]; skipped > 0 {
		basis := fmt.Sprintf("excluded %d raw registry entries reported as out-of-scope; they do not belong to the declared root population", skipped)
		notes = append(notes, basis)
	}
	matchedBasis := ""
	if skipped := skips["out-of-scope"]; skipped > 0 {
		matchedBasis = fmt.Sprintf("excluded %d raw registry entries reported as out-of-scope; they do not belong to the declared root population", skipped)
	}
	set := comparison.CandidateSet{
		Class: expectedClass, MatchedCount: matched, MatchedCountBasis: matchedBasis, EligibleCount: eligible,
		MatchedPaths:  comparison.PathPopulation{Paths: append([]string{}, paths...), Complete: matchedComplete, Truncation: matchedTruncation, Basis: matchedBasis},
		EligiblePaths: comparison.PathPopulation{Paths: paths, Complete: complete, Truncation: truncation},
		SkipReasons:   skips, Notes: notes,
	}
	before := len(set.EligiblePaths.Paths)
	set.Normalize()
	if len(set.EligiblePaths.Paths) != before {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: duplicate candidate paths were printed", IDTier2Worktrees)
	}
	return set, nil
}

func (spec tier) parse(stdout []byte) (comparison.CandidateSet, error) {
	text := strings.TrimSuffix(string(stdout), "\n")
	if strings.TrimSpace(text) == "" {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: empty stdout; a reaper that ran always prints a header, so this is a failed invocation and not an empty result", spec.id)
	}
	lines := strings.Split(text, "\n")

	var (
		root        string
		haveRoot    bool
		eligible    int
		haveHeader  bool
		identities  []string
		moreCount   int
		haveMore    bool
		skips       map[string]int
		haveSkips   bool
		stats       *statsLine
		notes       []string
		backupCount = -1
	)

	eligiblePrefix := "Eligible " + spec.eligibleNoun + ": "
	for number, line := range lines {
		where := fmt.Sprintf("line %d", number+1)
		switch {
		case strings.HasPrefix(line, "["):
			parsedRoot, err := spec.parseHeader(line)
			if err != nil {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: %w", spec.id, where, err)
			}
			if haveRoot {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: a second header line; one stdout capture must describe exactly one run", spec.id, where)
			}
			root, haveRoot = parsedRoot, true

		case strings.HasPrefix(line, eligiblePrefix):
			if haveHeader {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: a second %q line", spec.id, where, strings.TrimSuffix(eligiblePrefix, ": "))
			}
			count, err := parseEligible(line, eligiblePrefix)
			if err != nil {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: %w", spec.id, where, err)
			}
			eligible, haveHeader = count, true

		case strings.HasPrefix(line, "Skipped: "):
			if haveSkips {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: a second Skipped line", spec.id, where)
			}
			parsed, err := parseSkips(strings.TrimPrefix(line, "Skipped: "))
			if err != nil {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: %w", spec.id, where, err)
			}
			skips, haveSkips = parsed, true

		case strings.HasPrefix(line, "STATS\t"):
			if stats != nil {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: a second STATS trailer; the shell wrappers take the last one, but a comparison record must not guess which run it belongs to", spec.id, where)
			}
			parsed, err := parseStats(line)
			if err != nil {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: %w", spec.id, where, err)
			}
			stats = &parsed

		case spec.more != nil && spec.more.MatchString(line):
			if haveMore {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: a second truncation marker", spec.id, where)
			}
			count, err := strconv.Atoi(spec.more.FindStringSubmatch(line)[1])
			if err != nil {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: unreadable truncation marker %q: %w", spec.id, where, line, err)
			}
			moreCount, haveMore = count, true

		case spec.entry.MatchString(line):
			identities = append(identities, spec.entry.FindStringSubmatch(line)[2])

		case spec.id == IDTier4DevBundles && backupsPattern.MatchString(line):
			count, err := strconv.Atoi(backupsPattern.FindStringSubmatch(line)[1])
			if err != nil {
				return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %s: unreadable crash-snapshot count %q: %w", spec.id, where, line, err)
			}
			backupCount = count
		}
	}

	if !haveRoot {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: no %q header line; without it the root is unknown and no path can be resolved", spec.id, "["+spec.label+" DRY RUN] root=")
	}
	if !haveHeader {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: no %q line; the eligible count is the one number the whole comparison turns on and must never be inferred", spec.id, strings.TrimSuffix(eligiblePrefix, ": "))
	}

	// The STATS trailer only appears under --stats. When it is there it is the
	// authority, and a disagreement with the human-readable header means the
	// two halves of one run's output describe different runs.
	if stats != nil {
		if stats.eligible != eligible {
			return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: STATS reports %d eligible but the header line reports %d; the output is internally inconsistent and cannot be recorded", spec.id, stats.eligible, eligible)
		}
	} else {
		notes = append(notes, "no STATS trailer (the run omitted --stats); EligibleCount comes from the human-readable header line alone and has no machine-readable cross-check")
	}

	paths, err := spec.resolve(root, identities)
	if err != nil {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %w", spec.id, err)
	}

	complete, truncation, truncNotes, err := spec.truncation(len(identities), eligible, moreCount, haveMore)
	if err != nil {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %w", spec.id, err)
	}
	notes = append(notes, truncNotes...)

	if statsNotes, err := spec.checkStatsNames(stats, identities); err != nil {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %w", spec.id, err)
	} else {
		notes = append(notes, statsNotes...)
	}

	matched := eligible
	for _, count := range skips {
		matched += count
	}
	if !haveSkips {
		// Provable, not assumed: all three reapers guard the print with
		// `if skipped:`, so an absent line means an empty dict.
		notes = append(notes, "no Skipped line; "+spec.label+" prints one whenever its skip tally is non-empty, so its absence proves zero skips and MatchedCount equals EligibleCount")
	}

	if spec.id == IDTier4DevBundles && backupCount != 0 {
		if backupCount < 0 {
			notes = append(notes, "tier4 printed no crash-snapshot prune line (--no-prune-backups); snapshots under the root are outside this observation entirely")
		} else {
			notes = append(notes, fmt.Sprintf("tier4 would prune %d crash snapshots, which it counts in neither its eligible list nor its skip tally and never names; those entries are invisible to this comparison", backupCount))
		}
	}

	set := comparison.CandidateSet{
		Class: spec.class, MatchedCount: matched, EligibleCount: eligible,
		MatchedPaths: comparison.PathPopulation{
			Paths: append([]string{}, paths...), Complete: complete && matched == eligible,
		},
		EligiblePaths: comparison.PathPopulation{Paths: paths, Complete: complete, Truncation: truncation},
		SkipReasons:   skips, Notes: notes,
	}
	if !set.MatchedPaths.Complete {
		set.MatchedPaths.Truncation = fmt.Sprintf("%s names eligible entries but not %d matched entries withheld by gates", spec.label, matched-eligible)
	}
	before := len(set.EligiblePaths.Paths)
	set.Normalize()
	if dropped := before - len(set.EligiblePaths.Paths); dropped > 0 {
		// A reaper naming the same entry twice would make the counts and the
		// set disagree, so say it rather than let Normalize hide it.
		set.Notes = append(set.Notes, fmt.Sprintf("%d duplicate path(s) in the printed list were collapsed", dropped))
	}
	return set, nil
}

// parseHeader recovers the root from the reaper's header line. The root is
// trimmed out from the right, one known key=value trailer at a time, because
// tier4's root contains spaces and any whitespace split would sever it.
func (spec tier) parseHeader(line string) (string, error) {
	match := headerPattern.FindStringSubmatch(line)
	if match == nil {
		return "", fmt.Errorf("header line %q does not match `[<tier> <mode>] root=...`", line)
	}
	if match[1] != spec.label {
		return "", fmt.Errorf("header names %q but this parser reads %s output", match[1], spec.label)
	}
	if match[2] != "DRY RUN" {
		return "", fmt.Errorf("header reports mode %q; a comparison candidate set may only be built from a dry run, since an APPLY run's list is what it deleted rather than what it would delete", match[2])
	}
	rest := match[3]
	for index := len(spec.headerTrailers) - 1; index >= 0; index-- {
		key := spec.headerTrailers[index]
		space := strings.LastIndex(rest, " ")
		if space < 0 || !strings.HasPrefix(rest[space+1:], key+"=") {
			return "", fmt.Errorf("header line %q is missing its trailing %s= field, so the root cannot be delimited", line, key)
		}
		rest = rest[:space]
	}
	if rest == "" {
		return "", fmt.Errorf("header line %q carries an empty root", line)
	}
	if !filepath.IsAbs(rest) {
		return "", fmt.Errorf("header root %q is not absolute", rest)
	}
	return rest, nil
}

// parseEligible reads the "Eligible <noun>: N  reclaimable=..." header.
func parseEligible(line, prefix string) (int, error) {
	rest := strings.TrimPrefix(line, prefix)
	digits, remainder, found := strings.Cut(rest, "  reclaimable=")
	if !found {
		return 0, fmt.Errorf("eligible line %q has no reclaimable= field", line)
	}
	if remainder == "" {
		return 0, fmt.Errorf("eligible line %q has an empty reclaimable= field", line)
	}
	count, err := strconv.Atoi(digits)
	if err != nil {
		return 0, fmt.Errorf("eligible line %q has an unreadable count: %w", line, err)
	}
	if count < 0 {
		return 0, fmt.Errorf("eligible line %q reports a negative count", line)
	}
	return count, nil
}

// parseSkips reads the reaper's own skip breakdown, keeping its reason keys
// spelled exactly as it spells them: the vocabulary is the incumbent's, and
// translating it here would quietly assert an equivalence nobody checked.
func parseSkips(rest string) (map[string]int, error) {
	if strings.TrimSpace(rest) == "" {
		return nil, errors.New("Skipped line has no reasons; the reapers print the line only when they have at least one")
	}
	skips := make(map[string]int)
	for _, field := range strings.Split(rest, ", ") {
		match := skipPairPattern.FindStringSubmatch(field)
		if match == nil {
			return nil, fmt.Errorf("skip field %q does not parse as reason=count", field)
		}
		count, err := strconv.Atoi(match[2])
		if err != nil {
			return nil, fmt.Errorf("skip field %q has an unreadable count: %w", field, err)
		}
		if _, duplicate := skips[match[1]]; duplicate {
			return nil, fmt.Errorf("skip reason %q appears twice", match[1])
		}
		skips[match[1]] = count
	}
	return skips, nil
}

// parseStats reads the tab-separated trailer. The field order is the one every
// reaper writes and omi-reaper-common.sh's parse_stats() reads back:
// removed, bytes, errors, names, eligible, total.
func parseStats(line string) (statsLine, error) {
	fields := strings.Split(line, "\t")
	if len(fields) != statsFieldCount {
		return statsLine{}, fmt.Errorf("STATS trailer has %d tab-separated fields, want %d", len(fields), statsFieldCount)
	}
	removed, err := strconv.Atoi(fields[1])
	if err != nil {
		return statsLine{}, fmt.Errorf("STATS removed field %q: %w", fields[1], err)
	}
	bytes, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return statsLine{}, fmt.Errorf("STATS bytes field %q: %w", fields[2], err)
	}
	errorCount, err := strconv.Atoi(fields[3])
	if err != nil {
		return statsLine{}, fmt.Errorf("STATS errors field %q: %w", fields[3], err)
	}
	eligible, err := strconv.Atoi(fields[5])
	if err != nil {
		return statsLine{}, fmt.Errorf("STATS eligible field %q: %w", fields[5], err)
	}
	total, err := strconv.ParseInt(fields[6], 10, 64)
	if err != nil {
		return statsLine{}, fmt.Errorf("STATS total field %q: %w", fields[6], err)
	}
	var names []string
	if fields[4] != "" {
		names = strings.Split(fields[4], ";")
	}
	return statsLine{removed: removed, bytes: bytes, errors: errorCount, names: names, eligible: eligible, total: total}, nil
}

// resolve turns printed identities into absolute paths, rejecting anything
// that would place a candidate outside the root the reaper declared. A
// comparison that silently accepted a path outside the managed root would be
// comparing against something the incumbent never claimed to own.
func (spec tier) resolve(root string, identities []string) ([]string, error) {
	paths := make([]string, 0, len(identities))
	for _, identity := range identities {
		switch spec.form {
		case absolutePath:
			if !filepath.IsAbs(identity) {
				return nil, fmt.Errorf("printed path %q is not absolute", identity)
			}
			if identity != root && !strings.HasPrefix(identity, root+string(filepath.Separator)) {
				return nil, fmt.Errorf("printed path %q lies outside the declared root %q", identity, root)
			}
			paths = append(paths, filepath.Clean(identity))
		case baseName:
			if identity == "" || identity == "." || identity == ".." || strings.ContainsRune(identity, filepath.Separator) {
				return nil, fmt.Errorf("printed basename %q cannot be joined onto the root safely", identity)
			}
			paths = append(paths, filepath.Join(root, identity))
		}
	}
	return paths, nil
}

// truncation decides, from what the reaper printed, whether the enumeration is
// the whole eligible set. Complete-by-luck and capped must not look alike, so a
// list that happens to fit is reported complete and a capped one carries the
// reaper's own reason for stopping.
func (spec tier) truncation(enumerated, eligible, more int, haveMore bool) (bool, string, []string, error) {
	var notes []string
	if haveMore {
		if !spec.truncates {
			return false, "", nil, fmt.Errorf("%s printed a truncation marker, but %s enumerates every eligible entry; the output does not match this parser", spec.label, spec.label)
		}
		if enumerated+more != eligible {
			return false, "", nil, fmt.Errorf("%s enumerated %d entries and deferred %d more, which is %d, but reports %d eligible", spec.label, enumerated, more, enumerated+more, eligible)
		}
		if spec.printCap > 0 && enumerated != spec.printCap {
			return false, "", nil, fmt.Errorf("%s truncated after %d entries but its print cap is %d", spec.label, enumerated, spec.printCap)
		}
		switch spec.id {
		case IDTier3ScratchTmp:
			notes = append(notes, "tier3 caps its STATS names field at 40 as well, so the identity of the un-named eligible entries is not observable from this run's stdout at any flag setting")
			return false, fmt.Sprintf("tier3 prints at most %d of its eligible entries; %d of %d were not named", spec.printCap, more, eligible), notes, nil
		default:
			return false, fmt.Sprintf("tier1 stopped at its --limit after %d entries; %d of %d were not named. The limit is not echoed in stdout, so the cap's value is not observable here", enumerated, more, eligible), notes, nil
		}
	}
	if enumerated != eligible {
		return false, "", nil, fmt.Errorf("%s enumerated %d entries but reports %d eligible, with no truncation marker to account for the difference", spec.label, enumerated, eligible)
	}
	if spec.printCap > 0 && enumerated == spec.printCap {
		// Exactly at the cap with no marker is genuinely complete -- the
		// reaper prints the marker on len(eligible) > cap -- but it is worth
		// saying that one more entry would have been lost.
		notes = append(notes, fmt.Sprintf("the enumeration is complete but sits exactly on %s's print cap of %d; one more eligible entry would have truncated it", spec.label, spec.printCap))
	}
	return true, "", notes, nil
}

// checkStatsNames cross-checks the printed list against the STATS names field
// wherever that field is filled from the eligible set. Tier1 fills it from what
// it actually removed, so under a dry run it is empty by construction and the
// printed lines are the only evidence there is.
func (spec tier) checkStatsNames(stats *statsLine, identities []string) ([]string, error) {
	if stats == nil {
		return nil, nil
	}
	if !spec.statsNamesMirrorsEligible {
		if len(stats.names) != 0 {
			return nil, fmt.Errorf("%s reported removed names %q under a dry run, which it only does when it deleted something", spec.label, strings.Join(stats.names, ";"))
		}
		return []string{spec.label + "'s STATS names field is filled only under --apply, so a dry run offers no machine-readable path list; Paths come from the printed lines alone"}, nil
	}
	if len(stats.names) != len(identities) {
		return nil, fmt.Errorf("%s printed %d entries but its STATS names field lists %d; the two halves of the output disagree about what is eligible", spec.label, len(identities), len(stats.names))
	}
	for index := range identities {
		if identities[index] != stats.names[index] {
			return nil, fmt.Errorf("%s printed %q at position %d but its STATS names field has %q", spec.label, identities[index], index, stats.names[index])
		}
	}
	return nil, nil
}

// ParseFreeBytes reads the byte count printed by cleanup_run_log.py free
// <volume>. That helper prints an empty line when it cannot measure the volume,
// which is an unknown and never a zero: a free-space reading of 0 would look
// like a full disk and could justify a deletion nobody asked for.
func ParseFreeBytes(stdout []byte) (int64, error) {
	text := strings.TrimSpace(string(stdout))
	if text == "" {
		return 0, errors.New("incumbent: cleanup_run_log.py free printed nothing, which is its way of saying the volume could not be measured")
	}
	if strings.HasPrefix(text, "{") {
		return parseMacctlStatusFreeBytes([]byte(text))
	}
	if strings.ContainsAny(text, "\n\r") {
		return 0, fmt.Errorf("incumbent: cleanup_run_log.py free printed %d lines, want one", len(strings.Fields(text)))
	}
	free, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("incumbent: cleanup_run_log.py free printed %q, which is not a byte count: %w", text, err)
	}
	if free < 0 {
		return 0, fmt.Errorf("incumbent: cleanup_run_log.py free printed a negative byte count %d", free)
	}
	return free, nil
}
