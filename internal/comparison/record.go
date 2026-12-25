package comparison

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/canonical"
)

// ErrWindowDiscarded says the structural quiescence check failed: the inventory
// changed under the harness in a way the recipe did not declare volatile.
//
// PLAN.md M1: "a window whose inventory digest changed is discarded rather than
// explained after the fact". The sentinel exists so a caller can tell that
// outcome from a broken harness -- the run worked, the bundle is written, and
// it simply is not acceptance evidence. A discarded window is evidence, not
// nothing, which is why Record still writes the bundle on this path.
var ErrWindowDiscarded = errors.New("observation window discarded: the structural inventory digest changed within it")

const (
	defaultCommandTimeout  = 5 * time.Minute
	defaultEvidenceTimeout = 2 * time.Minute
	// schemaMaxExitCode is the bundle schema's cap on exit_code.
	schemaMaxExitCode = 125
)

// CommandResult is one executed command as observed by the harness.
type CommandResult struct {
	Argv     []string
	ExitCode int
	Stdout   []byte
	Stderr   []byte
	Started  time.Time
	Ended    time.Time
	// Err is set when the command could not be run at all (not found, timed
	// out, killed). It is distinct from a non-zero ExitCode: one is the
	// harness failing, the other is the command answering.
	Err error
}

// Runner executes one command. It is an injected function so that every test in
// this package is hermetic: nothing in the comparison package reaches a real
// host unless the caller hands it a runner that does.
type Runner func(argv []string, timeout time.Duration) CommandResult

// ExecRunner is the production Runner.
func ExecRunner(argv []string, timeout time.Duration) CommandResult {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	result := CommandResult{Argv: append([]string(nil), argv...), ExitCode: -1, Started: time.Now().UTC()}
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	result.Ended = time.Now().UTC()
	result.Stdout = stdout.Bytes()
	result.Stderr = stderr.Bytes()
	switch {
	case err == nil:
		result.ExitCode = 0
	case ctx.Err() != nil:
		result.Err = fmt.Errorf("timed out after %s", timeout)
	default:
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			result.ExitCode = exitErr.ExitCode()
		} else {
			result.Err = err
		}
	}
	return result
}

// A Recorder performs one comparison run and writes one bundle.
//
// The parser hooks are injected rather than imported for a structural reason:
// this package must stay unreachable from cmd/hostctl (see the package doc and
// TestHostctlBinaryDoesNotLinkTheHarness), and keeping the incumbent parser
// registry out of it means the harness's dependency graph is decided by the
// harness binary, not by a library import nobody looks at.
type Recorder struct {
	Recipe Recipe
	// Now supplies every timestamp. Injected so bundles are reproducible in
	// tests without a clock.
	Now func() time.Time
	// Run executes commands. Defaults to ExecRunner.
	Run Runner
	// RawDir receives every recorded command's stdout and stderr, and every
	// evidence payload, named by digest. Empty disables the sidecar.
	RawDir string
	// RawDirName is what the bundle notes call RawDir; normally the sidecar's
	// base name, so the note stays meaningful next to a moved bundle.
	RawDirName string
	// ParseIncumbent turns an incumbent dry-run's stdout into a CandidateSet
	// for class. The class argument is required by a parser whose incumbent
	// does not imply one; a single-class reaper may ignore it when it is empty.
	ParseIncumbent func(parser, class string, stdout []byte) (CandidateSet, error)
	// ParseFreeBytes turns the incumbent free-space reporter's stdout into a
	// byte count.
	ParseFreeBytes func(stdout []byte) (int64, error)
	// Progress receives one human line per step. Optional.
	Progress io.Writer

	commands []Command
	notes    []string
	blockers []string
	rawFiles map[string][]byte
}

func (r *Recorder) now() time.Time {
	if r.Now == nil {
		return time.Now().UTC()
	}
	return r.Now().UTC()
}

func (r *Recorder) note(format string, args ...any) {
	r.notes = append(r.notes, fmt.Sprintf(format, args...))
}

// block records a reason this bundle is not acceptance evidence. Every call
// makes the emitted bundle's complete false and adds a note saying why, so
// "complete: false" is never a verdict without a stated cause.
func (r *Recorder) block(format string, args ...any) {
	r.blockers = append(r.blockers, fmt.Sprintf(format, args...))
}

func (r *Recorder) progress(format string, args ...any) {
	if r.Progress == nil {
		return
	}
	fmt.Fprintf(r.Progress, format+"\n", args...)
}

func timeoutOf(seconds int, fallback time.Duration) time.Duration {
	if seconds <= 0 {
		return fallback
	}
	return time.Duration(seconds) * time.Second
}

// exec runs one command, records it in commands[], and stashes its raw output
// for the sidecar. Every command the bundle rests on goes through here; there is
// no path that runs a hostctl or incumbent command without recording it.
func (r *Recorder) exec(actor Actor, argv []string, timeout time.Duration) CommandResult {
	result := r.Run(argv, timeout)
	if result.Started.IsZero() {
		result.Started = r.now()
	}
	if result.Ended.IsZero() {
		result.Ended = r.now()
	}
	stdoutDigest := canonical.DigestBytes(result.Stdout)
	stderrDigest := canonical.DigestBytes(result.Stderr)
	code := result.ExitCode
	if code < 0 || code > schemaMaxExitCode {
		r.note("command %q reported exit status %d, recorded as %d because the bundle schema caps exit_code at %d",
			strings.Join(argv, " "), code, schemaMaxExitCode, schemaMaxExitCode)
		code = schemaMaxExitCode
	}
	r.commands = append(r.commands, Command{
		Actor:        actor,
		Argv:         append([]string(nil), argv...),
		ExitCode:     code,
		StdoutDigest: stdoutDigest,
		StderrDigest: stderrDigest,
		Interval:     Interval{StartedAt: Stamp(result.Started), EndedAt: Stamp(result.Ended)},
	})
	r.rawFiles[stdoutDigest] = result.Stdout
	r.rawFiles[stderrDigest] = result.Stderr
	if result.Err != nil {
		r.block("command %q could not be run: %v", strings.Join(argv, " "), result.Err)
	} else if result.ExitCode != 0 {
		r.block("command %q exited %d", strings.Join(argv, " "), result.ExitCode)
	}
	return result
}

// envelope is the subset of hostctl's output envelope the harness reads.
type envelope struct {
	Command string `json:"command"`
	Host    struct {
		ID *string `json:"id"`
	} `json:"host"`
	Config struct {
		State  string  `json:"state"`
		Source *string `json:"source"`
		Digest *string `json:"digest"`
		Commit *string `json:"commit"`
	} `json:"config"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Errors []struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
}

func (e envelope) errorSummary() string {
	if len(e.Errors) == 0 {
		return "no error detail in the envelope"
	}
	parts := make([]string, 0, len(e.Errors))
	for _, item := range e.Errors {
		parts = append(parts, item.Code+": "+item.Message)
	}
	return strings.Join(parts, "; ")
}

// hostctl runs one hostctl subcommand and decodes its envelope.
func (r *Recorder) hostctl(args ...string) (CommandResult, envelope, error) {
	// Evidence is the complete envelope. --verbose prints it on stdout, or on
	// stderr when a failure has no result.
	argv := append(append([]string{r.Recipe.HostctlBinary}, args...), "--verbose")
	result := r.exec(ActorHostctl, argv, defaultCommandTimeout)
	if result.Err != nil {
		return result, envelope{}, fmt.Errorf("run %s: %w", strings.Join(argv, " "), result.Err)
	}
	var decoded envelope
	document := result.Stdout
	if len(document) == 0 {
		document = result.Stderr
	}
	if err := json.Unmarshal(document, &decoded); err != nil {
		return result, envelope{}, fmt.Errorf("%s: output is not a hostctl envelope: %w", strings.Join(argv, " "), err)
	}
	if result.ExitCode != 0 || !decoded.OK {
		return result, decoded, fmt.Errorf("%s exited %d (ok=%t): %s",
			strings.Join(argv, " "), result.ExitCode, decoded.OK, decoded.errorSummary())
	}
	return result, decoded, nil
}

// Record performs the run and writes the bundle to out.
//
// The sequence is fixed and each step is there for a reason:
//
//  1. before evidence, so the window has a floor;
//  2. identity -- version, binary digest, adapter, config -- every field read
//     from an actual command's output, never assumed;
//  3. per class: plan A, the incumbent dry run, plan B. Plan A against plan B
//     is the stability check for that class, which is what makes a verdict
//     possible on a host whose TMPDIR is itself under test;
//  4. after evidence;
//  5. structural quiescence over the inventory with the recipe's declared
//     volatile pointers removed.
//
// A non-nil error that is ErrWindowDiscarded means the bundle was written and
// is not acceptance evidence. Any other non-nil error means the harness could
// not produce a bundle at all.
func (r *Recorder) Record(out io.Writer) (Bundle, error) {
	if r.Run == nil {
		r.Run = ExecRunner
	}
	if r.ParseIncumbent == nil || r.ParseFreeBytes == nil {
		return Bundle{}, fmt.Errorf("recorder has no incumbent parsers wired")
	}
	r.rawFiles = map[string][]byte{}
	recipe := r.Recipe
	started := r.now()

	// 1. Before evidence.
	r.progress("capturing before evidence (%d items)", len(recipe.Evidence))
	beforeItems, beforePayloads, beforeFailures := r.captureWindow(recipe.Evidence, "before")
	for digest, payload := range beforePayloads {
		r.rawFiles[digest] = payload
	}
	for _, failure := range beforeFailures {
		r.block("%s", failure)
	}

	// 2. Identity. Every value below is read out of a command that actually ran.
	binaryPath, err := filepath.Abs(recipe.HostctlBinary)
	if err != nil {
		return Bundle{}, fmt.Errorf("resolve hostctl_binary: %w", err)
	}
	binary, err := os.ReadFile(binaryPath)
	if err != nil {
		return Bundle{}, fmt.Errorf("read hostctl binary %s: %w", binaryPath, err)
	}
	binaryDigest := canonical.DigestBytes(binary)
	r.note("hostctl_binary %q resolved to %s", recipe.HostctlBinary, binaryPath)

	r.progress("reading hostctl identity")
	_, versionEnvelope, err := r.hostctl("version")
	if err != nil {
		return Bundle{}, fmt.Errorf("hostctl version: %w", err)
	}
	var versionResult struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(versionEnvelope.Result, &versionResult); err != nil {
		return Bundle{}, fmt.Errorf("decode version result: %w", err)
	}
	if strings.TrimSpace(versionResult.Version) == "" {
		return Bundle{}, fmt.Errorf("hostctl version reported an empty version string")
	}

	r.progress("reading storage inventory (before)")
	inventoryCommand, inventoryBefore, err := r.hostctl("storage", "inventory", "--config", recipe.ConfigPath)
	if err != nil {
		return Bundle{}, fmt.Errorf("hostctl storage inventory (before): %w", err)
	}
	identity, err := identityFrom(recipe, inventoryBefore)
	if err != nil {
		return Bundle{}, err
	}
	// Only a recipe with a free_space step needs the capacity reading, so a
	// status-only run is not refused over a member it never compares.
	freeBefore := int64(-1)
	if recipe.FreeSpace != nil {
		freeBefore, err = inventoryFreeBytes(inventoryBefore.Result)
		if err != nil {
			return Bundle{}, err
		}
	}
	quiescenceBefore, err := structuralDigest(inventoryBefore.Result, recipe.Quiescence.VolatilePointers)
	if err != nil {
		return Bundle{}, fmt.Errorf("structural quiescence digest (before): %w", err)
	}

	// The incumbent free-space reading is taken immediately after hostctl's so
	// the two readings bracket as little allocation activity as possible; the
	// tolerance in the recipe is the declared allowance for what is left.
	//
	// The whole step is skipped when the recipe declares no free_space, because
	// not every incumbent has a free-space primitive of its own: where the
	// incumbent's free-byte reading comes out of its status output, it is a
	// status field, and running a separate reporter would mean inventing a
	// measurement the incumbent does not make.
	freeIncumbent := int64(-1)
	freeAvailable := false
	freeReason := ""
	var freeResult CommandResult
	if recipe.FreeSpace != nil {
		r.progress("reading incumbent free space")
		freeResult = r.exec(ActorIncumbent, recipe.FreeSpace.IncumbentArgv,
			timeoutOf(recipe.FreeSpace.IncumbentTimeoutSecond, defaultCommandTimeout))
		switch {
		case freeResult.Err != nil:
			freeReason = fmt.Sprintf("the reporter could not be run: %v", freeResult.Err)
		case freeResult.ExitCode != 0:
			freeReason = fmt.Sprintf("the reporter exited %d", freeResult.ExitCode)
		default:
			parsed, parseErr := r.ParseFreeBytes(freeResult.Stdout)
			if parseErr != nil {
				freeReason = fmt.Sprintf("its output could not be parsed: %v", parseErr)
				r.block("incumbent free-space output could not be parsed: %v", parseErr)
			} else {
				freeIncumbent, freeAvailable = parsed, true
			}
		}
	}

	comparison := []Field{}
	redactions := []Redaction{}

	// 3. Per class: plan A, incumbent dry run, plan B.
	for _, class := range recipe.Classes {
		r.progress("comparing class %s", class.Class)
		observation := ClassObservation{Class: class.Class}

		planA, reasonA := r.planCandidates(recipe.ConfigPath, class.Class)
		if reasonA != "" {
			observation.HostctlUnavailure = reasonA
			r.block("class %s: %s", class.Class, reasonA)
		}

		incumbentResult := r.exec(ActorIncumbent, class.IncumbentArgv, timeoutOf(class.IncumbentTimeoutSeconds, defaultCommandTimeout))
		switch {
		case incumbentResult.Err != nil:
			observation.IncumbentUnavailure = fmt.Sprintf("the reaper could not be run: %v", incumbentResult.Err)
		case incumbentResult.ExitCode != 0:
			observation.IncumbentUnavailure = fmt.Sprintf("the reaper exited %d", incumbentResult.ExitCode)
		default:
			set, parseErr := r.ParseIncumbent(class.Parser, class.Class, incumbentResult.Stdout)
			if parseErr != nil {
				observation.IncumbentUnavailure = fmt.Sprintf("parser %s rejected its output: %v", class.Parser, parseErr)
				r.block("class %s: %s", class.Class, observation.IncumbentUnavailure)
			} else {
				observation.Incumbent = set
				observation.IncumbentAvailable = true
			}
		}

		planB, reasonB := r.planCandidates(recipe.ConfigPath, class.Class)
		if reasonB != "" && observation.HostctlUnavailure == "" {
			observation.HostctlUnavailure = reasonB
			r.block("class %s: %s", class.Class, reasonB)
		}

		observation.HostctlA, observation.HostctlB = planA, planB
		observation.HostctlAvailable = reasonA == "" && reasonB == ""

		fields, classRedactions := CompareClass(observation)
		comparison = append(comparison, fields...)
		redactions = append(redactions, classRedactions...)
		for _, field := range fields {
			switch field.Finding {
			case FindingIndeterminate:
				r.block("%s is indeterminate: %s", field.Field, field.Evidence)
			case FindingUnavailableHostctl:
				r.block("%s has no hostctl value: %s", field.Field, field.Evidence)
			}
		}
	}

	if recipe.FreeSpace != nil {
		// How far apart the two readings were taken is the term a free-space
		// tolerance is actually derived from: a tolerance justified by an
		// allocation rate times an assumed separation is only earned if the
		// separation held. Recording it lets a reviewer check that arithmetic
		// instead of trusting it.
		freeSeparation := freeResult.Started.Sub(inventoryCommand.Ended)
		if freeSeparation < 0 {
			freeSeparation = -freeSeparation
		}
		freeField := CompareFreeBytes(freeBefore, freeIncumbent, freeAvailable,
			recipe.FreeSpace.ToleranceBytes, recipe.FreeSpace.ToleranceBasis, freeReason)
		freeField.Evidence += fmt.Sprintf(" The two readings were taken %s apart (hostctl's inventory ended %s, the incumbent reporter started %s).",
			freeSeparation.Round(time.Millisecond), Stamp(inventoryCommand.Ended), Stamp(freeResult.Started))
		comparison = append(comparison, freeField)
	}

	// The status step: the whole-host comparison, for hosts where there is no
	// class-level one to make.
	if recipe.Status != nil {
		statusFields, statusBlockers := r.recordStatus(*recipe.Status)
		comparison = append(comparison, statusFields...)
		for _, blocker := range statusBlockers {
			r.block("%s", blocker)
		}
	}

	// 4/5. After inventory, after evidence, structural quiescence.
	r.progress("reading storage inventory (after)")
	discarded := false
	_, inventoryAfter, err := r.hostctl("storage", "inventory", "--config", recipe.ConfigPath)
	quiescenceAfter := ""
	if err != nil {
		r.block("the closing storage inventory failed, so structural quiescence could not be checked: %v", err)
	} else {
		quiescenceAfter, err = structuralDigest(inventoryAfter.Result, recipe.Quiescence.VolatilePointers)
		if err != nil {
			r.block("structural quiescence digest (after) could not be computed: %v", err)
		}
	}

	r.progress("capturing after evidence (%d items)", len(recipe.Evidence))
	afterItems, afterPayloads, afterFailures := r.captureWindow(recipe.Evidence, "after")
	for digest, payload := range afterPayloads {
		r.rawFiles[digest] = payload
	}
	for _, failure := range afterFailures {
		r.block("%s", failure)
	}

	r.note("structural quiescence basis: %s", recipe.Quiescence.Basis)
	r.note("structural quiescence pointers removed before digesting: %s",
		strings.Join(pointerList(recipe.Quiescence.VolatilePointers), ", "))
	r.note("structural inventory digest before=%s after=%s", quiescenceBefore, orNone(quiescenceAfter))
	if quiescenceAfter != "" && quiescenceAfter != quiescenceBefore {
		discarded = true
		r.block("the structural inventory digest changed within the window; the window is discarded rather than explained after the fact")
	}

	r.note("recipe %s sha256=%s", recipe.SourcePath, recipe.SourceDigest)
	r.note("%s", r.recipeGitState())
	if r.RawDir != "" {
		name := r.RawDirName
		if name == "" {
			name = filepath.Base(r.RawDir)
		}
		r.note("raw stdout, stderr, and evidence payloads are written next to this bundle in %s/, one file per digest", name)
	} else {
		r.note("no raw sidecar directory was written; the digests in this bundle cannot be re-derived from this run's bytes")
		r.block("no raw output sidecar was written")
	}

	redactions = append(redactions,
		Redaction{
			Field:  "commands[].stdout",
			Reason: "raw command output is digested rather than embedded so a claim about output cannot be edited without the digest moving; the bytes are in the sidecar directory named in notes",
			Method: RedactionDigestOnly,
		},
		Redaction{
			Field:  "commands[].stderr",
			Reason: "as commands[].stdout",
			Method: RedactionDigestOnly,
		},
		Redaction{
			Field:  "evidence.before[].content, evidence.after[].content",
			Reason: "filesystem listings, process tables, and launchd listings are digested rather than embedded",
			Method: RedactionDigestOnly,
		},
	)

	bundle := Bundle{
		SchemaVersion: BundleSchemaVersion,
		Milestone:     recipe.Milestone,
		HostID:        recipe.HostID,
		Interval:      Interval{StartedAt: Stamp(started), EndedAt: Stamp(r.now())},
		Hostctl:       HostctlIdentity{Version: versionResult.Version, BinaryDigest: binaryDigest},
		Adapter:       identity.adapter,
		Config:        identity.config,
		Commands:      r.commands,
		Comparison:    comparison,
		Evidence:      EvidenceWindow{Before: beforeItems, After: afterItems},
		Redactions:    redactions,
		Complete:      len(r.blockers) == 0,
		Notes:         append(append([]string{}, r.notes...), blockerNotes(r.blockers)...),
	}

	if err := r.flushRaw(); err != nil {
		return bundle, fmt.Errorf("write raw sidecar: %w", err)
	}
	if err := writeBundle(out, bundle); err != nil {
		return bundle, fmt.Errorf("write bundle: %w", err)
	}
	if discarded {
		return bundle, ErrWindowDiscarded
	}
	return bundle, nil
}

func orNone(value string) string {
	if value == "" {
		return "(not computed)"
	}
	return value
}

func pointerList(pointers []string) []string {
	if len(pointers) == 0 {
		return []string{"(none: the whole inventory result was digested)"}
	}
	return pointers
}

// blockerNotes renders every reason the bundle is incomplete. complete=false
// with no stated reason would be the same unreviewable verdict the schema's
// "omission is not agreement" rule rejects.
func blockerNotes(blockers []string) []string {
	if len(blockers) == 0 {
		return []string{"complete = true: every recipe observation was recorded and the window held."}
	}
	notes := []string{fmt.Sprintf("complete = false for %d reason(s):", len(blockers))}
	for _, blocker := range blockers {
		notes = append(notes, "  - "+blocker)
	}
	return notes
}

func writeBundle(out io.Writer, bundle Bundle) error {
	data, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return err
	}
	if _, err := out.Write(append(data, '\n')); err != nil {
		return err
	}
	return nil
}

func (r *Recorder) flushRaw() error {
	if r.RawDir == "" {
		return nil
	}
	digests := make([]string, 0, len(r.rawFiles))
	for digest := range r.rawFiles {
		digests = append(digests, digest)
	}
	sort.Strings(digests)
	for _, digest := range digests {
		if err := r.writeRaw(digest, r.rawFiles[digest]); err != nil {
			return err
		}
	}
	return nil
}

type runIdentity struct {
	adapter AdapterIdentity
	config  ConfigIdentity
}

// identityFrom reads the adapter and config identity out of the inventory
// envelope, and refuses a run whose host is not the recipe's host.
//
// The refusals here are fail-closed on purpose: a bundle that names the wrong
// host, or that cannot state the digest of the prescription that was in force,
// is not a weaker bundle -- it is a bundle whose central claims are unfounded.
func identityFrom(recipe Recipe, inventory envelope) (runIdentity, error) {
	var identity runIdentity
	if inventory.Host.ID == nil {
		return identity, fmt.Errorf("hostctl reported no host id; a bundle cannot say which host it was recorded on")
	}
	if *inventory.Host.ID != recipe.HostID {
		return identity, fmt.Errorf("host id mismatch: recipe says %q, hostctl reports %q", recipe.HostID, *inventory.Host.ID)
	}
	if inventory.Config.Digest == nil {
		return identity, fmt.Errorf("hostctl reported no config content digest (state %q); the prescription in force cannot be identified", inventory.Config.State)
	}
	if inventory.Config.State == "" {
		return identity, fmt.Errorf("hostctl reported no config state")
	}
	path := recipe.ConfigPath
	if inventory.Config.Source != nil && *inventory.Config.Source != "" {
		path = *inventory.Config.Source
	}
	identity.config = ConfigIdentity{
		Path:          path,
		Commit:        inventory.Config.Commit,
		ContentDigest: *inventory.Config.Digest,
		State:         inventory.Config.State,
	}
	var result struct {
		Adapter AdapterIdentity `json:"adapter"`
	}
	if err := json.Unmarshal(inventory.Result, &result); err != nil {
		return identity, fmt.Errorf("decode inventory adapter: %w", err)
	}
	if result.Adapter.ID == "" || result.Adapter.Version == "" {
		return identity, fmt.Errorf("storage inventory did not report an adapter id and version")
	}
	identity.adapter = result.Adapter
	return identity, nil
}

func inventoryFreeBytes(result json.RawMessage) (int64, error) {
	var decoded struct {
		Capacity struct {
			FreeBytes *int64 `json:"free_bytes"`
		} `json:"capacity"`
	}
	if err := json.Unmarshal(result, &decoded); err != nil {
		return 0, fmt.Errorf("decode inventory capacity: %w", err)
	}
	if decoded.Capacity.FreeBytes == nil {
		return 0, fmt.Errorf("storage inventory reported no capacity.free_bytes")
	}
	return *decoded.Capacity.FreeBytes, nil
}

// planCandidates runs inventory --matched-set so the compared path set is the
// pre-budget matched set, not the budgeted plan action expansion (finding 7).
func (r *Recorder) planCandidates(configPath, class string) (CandidateSet, string) {
	_, decoded, err := r.hostctl("storage", "inventory", "--config", configPath, "--class", class, "--matched-set")
	if err != nil {
		return CandidateSet{Class: class}, err.Error()
	}
	set, err := InventoryMatchedSet(decoded.Result, class)
	if err != nil {
		return CandidateSet{Class: class}, err.Error()
	}
	return set, ""
}

// recordStatus runs the status step's two commands and reduces them to one
// comparison entry per declared field.
//
// Both commands go through the recorder's ordinary paths, so both land in
// commands[] with their argv, exit code, and output digests: there is no reading
// in a bundle that is not traceable to a command line a reviewer can re-run.
//
// The returned blockers are reasons the bundle is not acceptance evidence. A
// side that produced no readable document blocks, because a status comparison
// whose fields are all unavailable is a run that compared nothing -- and the
// entries are still emitted, naming the pointers, since omission is not
// agreement.
func (r *Recorder) recordStatus(status StatusStep) ([]Field, []string) {
	var blockers []string

	r.progress("comparing host status (%d fields)", len(status.Fields))
	arguments := append(append([]string{}, status.HostctlCommand...), "--config", r.Recipe.ConfigPath)
	if command := status.HostctlCommand; len(command) == 2 && command[1] == "status" && command[0] != "workspace" {
		// A class status lists only exceptions by default; compare every row.
		arguments = append(arguments, "--all")
	}
	_, statusEnvelope, err := r.hostctl(arguments...)
	if err != nil {
		reason := err.Error()
		blockers = append(blockers, "the hostctl status command failed, so no status field has a hostctl value: "+reason)
		return StatusFieldsUnavailable(status.Fields, FindingUnavailableHostctl, reason), blockers
	}
	hostctlDocument, err := decodeJSON(statusEnvelope.Result)
	if err != nil {
		reason := fmt.Sprintf("the hostctl status result could not be decoded: %v", err)
		blockers = append(blockers, reason)
		return StatusFieldsUnavailable(status.Fields, FindingUnavailableHostctl, reason), blockers
	}

	incumbentResult := r.exec(ActorIncumbent, status.IncumbentArgv,
		timeoutOf(status.IncumbentTimeoutSeconds, defaultCommandTimeout))
	incumbentReason := ""
	switch {
	case incumbentResult.Err != nil:
		incumbentReason = fmt.Sprintf("the status reporter could not be run: %v", incumbentResult.Err)
	case incumbentResult.ExitCode != 0:
		incumbentReason = fmt.Sprintf("the status reporter exited %d", incumbentResult.ExitCode)
	}
	var incumbentDocument any
	if incumbentReason == "" {
		incumbentDocument, err = decodeJSON(incumbentResult.Stdout)
		if err != nil {
			incumbentReason = fmt.Sprintf("its output is not JSON this harness can read: %v", err)
		}
	}
	if incumbentReason != "" {
		blockers = append(blockers, "the incumbent status reporter produced no readable document: "+incumbentReason)
		return StatusFieldsUnavailable(status.Fields, FindingUnavailableIncumbent, incumbentReason), blockers
	}

	fields := make([]Field, 0, len(status.Fields))
	for _, spec := range status.Fields {
		field := CompareStatusField(spec, hostctlDocument, incumbentDocument)
		switch field.Finding {
		case FindingIndeterminate:
			blockers = append(blockers, fmt.Sprintf("%s is indeterminate: %s", field.Field, field.Evidence))
		case FindingUnavailableHostctl:
			blockers = append(blockers, fmt.Sprintf("%s has no hostctl value: %s", field.Field, field.Evidence))
		}
		fields = append(fields, field)
	}
	return fields, blockers
}

// decodeJSON decodes a document with UseNumber, so a byte count larger than
// float64 represents exactly is not silently rounded on its way into a
// comparison about byte counts.
func decodeJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var document any
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	return document, nil
}

// storagePlan is the subset of the storage-plan artifact the harness compares.
type storagePlan struct {
	StorageClasses []string `json:"storage_classes"`
	ClassCounts    map[string]struct {
		MatchedCandidates  int      `json:"matched_candidates"`
		EligibleCandidates int      `json:"eligible_candidates"`
		Truncated          bool     `json:"truncated"`
		TruncationReasons  []string `json:"truncation_reasons"`
	} `json:"class_counts"`
	Actions []struct {
		Class string `json:"class"`
		// CandidateRoot is what the comparison holds against the incumbent.
		// Path is one entry of a candidate's expansion, so comparing paths
		// compares a population the incumbent never enumerates.
		CandidateRoot string `json:"candidate_root"`
		Path          string `json:"path"`
	} `json:"actions"`
	Limits struct {
		Truncated bool     `json:"truncated"`
		Reasons   []string `json:"reasons"`
	} `json:"limits"`
}

// PlanCandidateSet reduces a storage-plan artifact to the normalized
// CandidateSet for one class.
//
// A plan-level truncation marks the class truncated too. The plan says the
// budget was hit but not which class lost entries, so treating a plan-level cap
// as "this class was complete" would let a cap masquerade as agreement.
func PlanCandidateSet(result json.RawMessage, class string) (CandidateSet, error) {
	var plan storagePlan
	if err := json.Unmarshal(result, &plan); err != nil {
		return CandidateSet{}, fmt.Errorf("decode storage plan: %w", err)
	}
	counts, ok := plan.ClassCounts[class]
	if !ok {
		return CandidateSet{}, fmt.Errorf("storage plan has no class_counts entry for class %q", class)
	}
	set := CandidateSet{
		Class:         class,
		MatchedCount:  counts.MatchedCandidates,
		EligibleCount: counts.EligibleCandidates,
	}
	reasons := append(append([]string{}, counts.TruncationReasons...), plan.Limits.Reasons...)
	eligibleComplete := !counts.Truncated && !plan.Limits.Truncated
	set.EligiblePaths.Complete = eligibleComplete
	if !eligibleComplete {
		set.EligiblePaths.Truncation = strings.Join(dedupe(reasons), ", ")
		if set.EligiblePaths.Truncation == "" {
			set.EligiblePaths.Truncation = "the plan reports truncation without naming a reason"
		}
	}
	// Compare candidate roots, not action paths. An action is one entry in a
	// candidate's deepest-first expansion, so a directory candidate contributes
	// itself and every descendant, while the incumbent parsers yield the
	// candidate the incumbent named. Comparing the two populations produced
	// unreadable hostctl-only and coverage figures for every class whose
	// candidates are directories -- recorded in a real-host comparison finding
	// as what motivated carrying candidate_root in the plan at all.
	seen := map[string]bool{}
	for _, action := range plan.Actions {
		if action.Class != class {
			continue
		}
		root := action.CandidateRoot
		if root == "" {
			return CandidateSet{}, fmt.Errorf("hostctl plan action %q carries no candidate_root; a plan from a binary that predates candidate-atomic gating cannot be compared, because its action paths are an expansion rather than a candidate set", action.Path)
		}
		if seen[root] {
			continue
		}
		seen[root] = true
		set.EligiblePaths.Paths = append(set.EligiblePaths.Paths, root)
	}
	set.MatchedPaths.Paths = append([]string{}, set.EligiblePaths.Paths...)
	set.MatchedPaths.Complete = eligibleComplete && counts.MatchedCandidates == counts.EligibleCandidates
	if !set.MatchedPaths.Complete {
		set.MatchedPaths.Truncation = "storage plan only enumerates eligible candidate roots; use storage inventory --matched-set for complete pre-eligibility paths"
	}
	set.Normalize()
	return set, nil
}

// InventoryMatchedSet reduces a storage inventory --matched-set result to both
// explicit pre-budget populations for one class. Matched paths measure
// discovery; eligible paths are the exact mutation-target comparison set. A
// plan is the wrong source because it is budget-truncated.
func InventoryMatchedSet(result json.RawMessage, class string) (CandidateSet, error) {
	var inventory struct {
		MatchedSet *struct {
			Classes []struct {
				Name               string    `json:"name"`
				MatchedCandidates  int       `json:"matched_candidates"`
				EligibleCandidates int       `json:"eligible_candidates"`
				Paths              *[]string `json:"paths"`
				MatchedPaths       *[]string `json:"matched_paths"`
				EligiblePaths      *[]string `json:"eligible_paths"`
			} `json:"classes"`
		} `json:"matched_set"`
	}
	if err := json.Unmarshal(result, &inventory); err != nil {
		return CandidateSet{}, fmt.Errorf("decode storage inventory: %w", err)
	}
	if inventory.MatchedSet == nil {
		return CandidateSet{}, fmt.Errorf("storage inventory has no matched_set; pass --matched-set")
	}
	for _, entry := range inventory.MatchedSet.Classes {
		if entry.Name != class {
			continue
		}
		if entry.Paths == nil || entry.MatchedPaths == nil || entry.EligiblePaths == nil {
			return CandidateSet{}, fmt.Errorf("storage inventory matched_set class %q must explicitly emit non-null paths, matched_paths, and eligible_paths arrays; omission is not an empty population", class)
		}
		set := CandidateSet{
			Class:         class,
			MatchedCount:  entry.MatchedCandidates,
			EligibleCount: entry.EligibleCandidates,
			MatchedPaths:  PathPopulation{Paths: append([]string{}, (*entry.MatchedPaths)...), Complete: true},
			EligiblePaths: PathPopulation{Paths: append([]string{}, (*entry.EligiblePaths)...), Complete: true},
		}
		if len(set.MatchedPaths.Paths) != set.MatchedCount {
			return CandidateSet{}, fmt.Errorf("storage inventory matched_set class %q reports %d matched candidates but enumerates %d matched_paths", class, set.MatchedCount, len(set.MatchedPaths.Paths))
		}
		if len(set.EligiblePaths.Paths) != set.EligibleCount {
			return CandidateSet{}, fmt.Errorf("storage inventory matched_set class %q reports %d eligible candidates but enumerates %d eligible_paths", class, set.EligibleCount, len(set.EligiblePaths.Paths))
		}
		if !sameStringSlice(*entry.Paths, *entry.MatchedPaths) {
			return CandidateSet{}, fmt.Errorf("storage inventory matched_set class %q legacy paths alias differs from matched_paths", class)
		}
		matchedBefore, eligibleBefore := len(set.MatchedPaths.Paths), len(set.EligiblePaths.Paths)
		set.Normalize()
		if len(set.MatchedPaths.Paths) != matchedBefore {
			return CandidateSet{}, fmt.Errorf("storage inventory matched_set class %q contains duplicate matched_paths", class)
		}
		if len(set.EligiblePaths.Paths) != eligibleBefore {
			return CandidateSet{}, fmt.Errorf("storage inventory matched_set class %q contains duplicate eligible_paths", class)
		}
		missing, _ := setDifference(set.EligiblePaths.Paths, set.MatchedPaths.Paths)
		if len(missing) > 0 {
			return CandidateSet{}, fmt.Errorf("storage inventory matched_set class %q eligible_paths is not a subset of matched_paths: %s", class, namePaths("eligible-only", missing))
		}
		return set, nil
	}
	return CandidateSet{}, fmt.Errorf("storage inventory matched_set has no class %q", class)
}

func sameStringSlice(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func dedupe(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// structuralDigest digests the inventory result with the recipe's declared
// volatile pointers removed.
//
// A pointer that does not resolve is an error rather than a no-op: the recipe
// claims those members exist and move, and a recipe describing a document shape
// hostctl no longer emits is not describing this run.
func structuralDigest(result json.RawMessage, pointers []string) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(result))
	decoder.UseNumber()
	var document any
	if err := decoder.Decode(&document); err != nil {
		return "", fmt.Errorf("decode inventory result: %w", err)
	}
	for _, pointer := range pointers {
		var err error
		document, err = RemovePointer(document, pointer)
		if err != nil {
			return "", err
		}
	}
	var buffer bytes.Buffer
	if err := canonical.Write(&buffer, document); err != nil {
		return "", fmt.Errorf("canonicalize inventory result: %w", err)
	}
	return canonical.DigestBytes(buffer.Bytes()), nil
}

// RemovePointer removes the member an RFC 6901 pointer names from a decoded
// JSON document, returning an error if the pointer resolves to nothing.
//
// One extension to RFC 6901 is supported: a "*" token stands for every element
// of an array. It exists because the members that genuinely move within a
// window are not all at fixed positions -- each volume's used_bytes moves, and
// the recipe has to be able to say so without asserting how many volumes this
// host has. Naming an index per volume would make the recipe wrong the moment a
// volume is added, and would say nothing about the one that appeared.
//
// The two restrictions keep the extension from becoming a way to delete
// evidence: a pointer may not END in a wildcard, and may not name an array
// element directly. Both would remove whole entries rather than a volatile
// member of each, and "this array is volatile" is not a claim a quiescence
// basis can support -- volume membership disappearing is exactly what the
// structural digest exists to catch.
func RemovePointer(document any, pointer string) (any, error) {
	if pointer == "" {
		return nil, fmt.Errorf("the empty JSON pointer names the whole document")
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, fmt.Errorf("%q is not an RFC 6901 pointer", pointer)
	}
	tokens := pointerTokens(pointer)
	if tokens[len(tokens)-1] == wildcardToken {
		return nil, fmt.Errorf("pointer %q ends in %q: removing every member of a container is not a declaration that one field is volatile", pointer, wildcardToken)
	}
	matched := 0
	if err := removeAt(document, tokens, pointer, &matched); err != nil {
		return nil, err
	}
	if matched == 0 {
		return nil, fmt.Errorf("pointer %q resolved to no member; the recipe is describing a document shape hostctl no longer emits", pointer)
	}
	return document, nil
}

// wildcardToken is the pointer token standing for every element of an array.
const wildcardToken = "*"

// pointerTokens splits an RFC 6901 pointer into its unescaped tokens. The
// pointer must already be known to start with "/".
func pointerTokens(pointer string) []string {
	tokens := strings.Split(pointer[1:], "/")
	for index := range tokens {
		tokens[index] = strings.ReplaceAll(strings.ReplaceAll(tokens[index], "~1", "/"), "~0", "~")
	}
	return tokens
}

// ReadPointer resolves an RFC 6901 pointer against a decoded JSON document.
//
// It is the read counterpart of RemovePointer and deliberately does NOT share
// its "*" extension: a wildcard names a set of values, and a field compared as
// one value cannot be given a set. A pointer containing "*" is refused rather
// than being read as an object key of that name, so that one spelling never
// means two things across the two functions.
//
// The three-way return is the whole point. Absence is data, not failure: a
// member the other tool simply does not report becomes an unavailable_* finding
// with the pointer named, which is a recorded outcome a reviewer can act on. An
// error is reserved for the cases where the recipe and the document disagree
// about shape -- a numeric token where an array was expected, a token under a
// scalar -- because those mean the recipe is describing a document neither tool
// emits, and reading that as "absent" would quietly turn a stale recipe into a
// bundle full of unavailable findings.
func ReadPointer(document any, pointer string) (any, bool, error) {
	if pointer == "" {
		// RFC 6901: the empty pointer names the whole document.
		return document, true, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, false, fmt.Errorf("%q is not an RFC 6901 pointer", pointer)
	}
	node := document
	for _, token := range pointerTokens(pointer) {
		if token == wildcardToken {
			return nil, false, fmt.Errorf("pointer %q contains %q: a wildcard read has no single value", pointer, wildcardToken)
		}
		switch container := node.(type) {
		case map[string]any:
			value, present := container[token]
			if !present {
				return nil, false, nil
			}
			node = value
		case []any:
			index, err := arrayIndex(token)
			if err != nil {
				return nil, false, fmt.Errorf("pointer %q: %q does not index an array of %d element(s): %w", pointer, token, len(container), err)
			}
			if index >= len(container) {
				return nil, false, nil
			}
			node = container[index]
		default:
			return nil, false, fmt.Errorf("pointer %q: %q is not inside a JSON object or array, but under a %s", pointer, token, jsonTypeName(node))
		}
	}
	return node, true, nil
}

// arrayIndex parses an array index token. RFC 6901 spells indices as decimal
// digits with no leading zeros, and reserves "-" for the element after the last,
// which no document contains.
func arrayIndex(token string) (int, error) {
	if token == "-" {
		return 0, fmt.Errorf("%q names the element after the last, which no document contains", token)
	}
	if token == "" {
		return 0, fmt.Errorf("an empty token is not an array index")
	}
	if len(token) > 1 && token[0] == '0' {
		return 0, fmt.Errorf("an array index may not have leading zeros")
	}
	index, err := strconv.Atoi(token)
	if err != nil || index < 0 {
		return 0, fmt.Errorf("not a non-negative integer")
	}
	return index, nil
}

// jsonTypeName names a decoded JSON value's type for evidence prose.
func jsonTypeName(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number, float64, int, int64:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", value)
	}
}

// removeAt walks node along tokens and deletes the member the final token names
// from every container the path reaches, counting the deletions in matched.
func removeAt(node any, tokens []string, pointer string, matched *int) error {
	token := tokens[0]
	last := len(tokens) == 1

	if token == wildcardToken {
		array, isArray := node.([]any)
		if !isArray {
			return fmt.Errorf("pointer %q: %q requires a JSON array, found %T", pointer, wildcardToken, node)
		}
		for _, element := range array {
			if err := removeAt(element, tokens[1:], pointer, matched); err != nil {
				return err
			}
		}
		return nil
	}

	if array, isArray := node.([]any); isArray {
		if last {
			return fmt.Errorf("pointer %q names an array element, whose removal renumbers its siblings; declare the volatile member inside the element instead", pointer)
		}
		index, err := strconv.Atoi(token)
		if err != nil || index < 0 || index >= len(array) {
			return fmt.Errorf("pointer %q: %q does not index an array of %d element(s)", pointer, token, len(array))
		}
		return removeAt(array[index], tokens[1:], pointer, matched)
	}

	object, isObject := node.(map[string]any)
	if !isObject {
		return fmt.Errorf("pointer %q: %q is not inside a JSON object", pointer, token)
	}
	value, present := object[token]
	if !present {
		return fmt.Errorf("pointer %q does not resolve: %q is absent", pointer, token)
	}
	if last {
		delete(object, token)
		*matched++
		return nil
	}
	return removeAt(value, tokens[1:], pointer, matched)
}

// recipeGitState reports whether the recipe file was committed and clean at
// record time.
//
// "Fixed before the run" is only checkable if the recipe was in version control
// before the run. A dirty or untracked recipe does not fail the run -- it makes
// the bundle say so, which is the honest outcome and lets a reviewer weigh it.
func (r *Recorder) recipeGitState() string {
	directory := filepath.Dir(r.Recipe.SourcePath)
	git, err := exec.LookPath("git")
	if err != nil {
		return "recipe git state unknown: git is not on PATH, so it could not be checked whether the recipe was committed before the run"
	}
	tracked := r.Run([]string{git, "-C", directory, "ls-files", "--error-unmatch", "--", r.Recipe.SourcePath}, 30*time.Second)
	if tracked.Err != nil || tracked.ExitCode != 0 {
		return "recipe git state: NOT TRACKED by git, so its tolerances cannot be shown to have been fixed before the run"
	}
	status := r.Run([]string{git, "-C", directory, "status", "--porcelain", "--", r.Recipe.SourcePath}, 30*time.Second)
	if status.Err != nil || status.ExitCode != 0 {
		return "recipe git state unknown: git status failed, so recipe cleanliness could not be checked"
	}
	if len(bytes.TrimSpace(status.Stdout)) != 0 {
		return "recipe git state: tracked but DIRTY at record time (" + strings.TrimSpace(string(status.Stdout)) + "); its tolerances cannot be shown to have been fixed before the run"
	}
	return "recipe git state: tracked and clean at record time, so its tolerances were fixed before the run"
}
