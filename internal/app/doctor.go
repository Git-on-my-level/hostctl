package app

import (
	"reflect"
	"slices"
	"sort"

	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"github.com/Git-on-my-level/hostctl/internal/contract"
)

// Top-level `hostctl doctor`.
//
// `<subsystem> doctor` is the canonical grammar (SPEC §5), and `hostctl doctor`
// used to be an argv parse failure whose flat usage line read as though `doctor`
// were a top-level verb that had been mistyped. It is the obvious thing to type,
// so it answers the obvious question: does this host satisfy every prescription
// it has?
//
// It owns no judgement of its own. Each subsystem's own read-only doctor
// produces the verdict for that subsystem, and this command reports them side by
// side with the worst as the overall verdict. Adding a rule here that a
// subsystem's own doctor does not have would be a second desired-state store in
// all but name.
//
// Two distinctions the fan-out is required to preserve:
//
//   - "did not look" is not "looked and found nothing" (AGENTS.md). A subsystem
//     this host has no prescription for is `not_configured`, never `healthy`;
//     one whose doctor could not reach an answer is `unavailable`, never
//     `healthy`; and a subsystem this command deliberately does not run is
//     `not_evaluated`, stated with its reason rather than omitted.
//   - Read-only means read-only. `secrets doctor` is `local_operational_write`
//     because it journals a verified read, so it is declared here and reported
//     as `not_evaluated` rather than quietly run or quietly dropped.

// doctorSubsystemStates is the closed vocabulary of per-subsystem answers.
//
// Only the first two are verdicts. `not_configured` and `not_evaluated` are
// answers about coverage — nothing was judged — so they never become the
// overall state and never colour it. They are reported as the explicit list of
// what the verdict does not cover, which is the whole point: a caller must be
// able to tell that secrets was considered and skipped rather than forgotten,
// and that managed-files has no prescription here rather than a clean bill of
// health.
var doctorSubsystemStates = []string{"healthy", "unhealthy", "unavailable", "not_configured", "not_evaluated"}

// doctorVerdictStates are the states that carry a verdict, worst last.
var doctorVerdictStates = []string{"healthy", "unhealthy", "unavailable"}

func doctorVerdictRank(state string) int {
	for i, known := range doctorVerdictStates {
		if known == state {
			return i
		}
	}
	return -1
}

// doctorTarget is one subsystem this command fans out to. Command is the
// contract-table command name; Argv is what a caller runs to see the whole
// answer for that subsystem alone.
type doctorTarget struct {
	Name    string
	Command string
	Argv    []string
	// TakesConfig is false for `config source status`, which resolves the
	// managed source itself and declares no --config flag.
	TakesConfig bool
}

var doctorTargets = []doctorTarget{
	{Name: "config-source", Command: "config.source.status", Argv: []string{"hostctl", "config", "source", "status"}},
	{Name: "storage", Command: "storage.doctor", Argv: []string{"hostctl", "storage", "doctor"}, TakesConfig: true},
	{Name: "services", Command: "services.doctor", Argv: []string{"hostctl", "services", "doctor"}, TakesConfig: true},
	{Name: "packages", Command: "packages.doctor", Argv: []string{"hostctl", "packages", "doctor"}, TakesConfig: true},
	{Name: "managed-files", Command: "managed-files.doctor", Argv: []string{"hostctl", "managed-files", "doctor"}, TakesConfig: true},
}

// doctorDeclined names a subsystem that has a doctor this command will not run,
// and says why. Declaring it is the point: a reader must be able to tell that
// secrets was considered and deliberately skipped, not forgotten.
type doctorDeclined struct {
	Name    string
	Command string
	Argv    []string
	Reason  string
}

var doctorDeclinedTargets = []doctorDeclined{{
	Name:    "secrets",
	Command: "secrets.doctor",
	Argv:    []string{"hostctl", "secrets", "doctor"},
	Reason:  "secrets doctor is local_operational_write: it performs a verified read and journals the access. hostctl doctor is read_only and will not perform it. Run it explicitly.",
}}

// doctorSubsystemResult is one row of the fan-out.
type doctorSubsystemResult struct {
	Name    string `json:"name"`
	Command string `json:"command"`
	State   string `json:"state"`
	// Exit is the subsystem doctor's own exit code, or null when this command
	// did not run it.
	Exit *int `json:"exit"`
	// Reason says why a non-healthy state is what it is, in the subsystem's own
	// words where it produced any.
	Reason *string `json:"reason"`
	// ErrorCodes and WarningCodes are the codes the subsystem's own envelope
	// carried. Consumers key on codes, never messages (SPEC §8).
	ErrorCodes   []string `json:"error_codes"`
	WarningCodes []string `json:"warning_codes"`
	// ConfigState is the prescription-source state the subsystem observed, which
	// is what separates "no prescription for this class" from "the source could
	// not be read".
	ConfigState string   `json:"config_state"`
	Argv        []string `json:"argv"`
}

// classConfigMissingCodes are the per-class refusals that mean exactly "this
// config source has no prescription for this class". They are the answer
// `not_configured` exists for, and must never be folded into `unhealthy`.
var classConfigMissingCodes = map[string]bool{
	"services_config_missing":      true,
	"packages_config_missing":      true,
	"managed_files_config_missing": true,
	"secrets_config_missing":       true,
	"storage_config_missing":       true,
}

func (a *App) runDoctor(request Request, envelope contract.Envelope) (contract.Envelope, int) {
	rows := make([]doctorSubsystemResult, 0, len(doctorTargets)+len(doctorDeclinedTargets))
	// The subsystem exits fold into one exit with SPEC §8's own severity order
	// for multiple failures: 5, 3, 4, 2, 1. A subsystem that answered
	// "not prescribed here" contributes nothing to that fold, because it is an
	// answer rather than a failure.
	contributing := []int{}
	for _, target := range doctorTargets {
		target.Argv = a.scopeFollowupArgv(request, target.Argv)
		if target.Command == "config.source.status" && a.SourcePaths == nil {
			// Fail closed rather than panic: a caller that built this App
			// without a source resolver gets "could not look", not a verdict.
			rows = append(rows, doctorSubsystemResult{
				Name: target.Name, Command: target.Command, State: "unavailable",
				Reason:     reasonOf("managed config source paths cannot be resolved in this process"),
				ErrorCodes: []string{}, WarningCodes: []string{},
				ConfigState: envelope.Config.State, Argv: target.Argv,
			})
			contributing = append(contributing, contract.ExitOperational)
			continue
		}
		sub := Request{Command: target.Command}
		if target.TakesConfig {
			sub.ConfigPath = request.ConfigPath
		}
		subEnvelope, subExit := a.Run(sub)
		row := a.doctorRow(target, subEnvelope, subExit)
		rows = append(rows, row)
		if doctorVerdictRank(row.State) >= 0 {
			contributing = append(contributing, subExit)
		}
		// The subsystem's own next actions are the accurate ones; this command
		// relays them rather than inventing its own remediation vocabulary.
		envelope.NextActions = append(envelope.NextActions, subEnvelope.NextActions...)
		for _, warning := range subEnvelope.Warnings {
			// Shared source warnings recur across the fan-out. Keep different
			// evidence, but relay an identical observation only once.
			if !slices.ContainsFunc(envelope.Warnings, func(existing contract.Message) bool {
				return reflect.DeepEqual(existing, warning)
			}) {
				envelope.Warnings = append(envelope.Warnings, contract.Warn(warning.Code, warning.Message, warning.Details))
			}
		}
		if row.State == "unhealthy" || row.State == "unavailable" {
			envelope.NextActions = append(envelope.NextActions, contract.Message{
				Code:    "next_subsystem_doctor",
				Message: "run this subsystem's own doctor to see the whole answer it produced",
				Details: map[string]any{"argv": target.Argv, "subsystem": target.Name, "state": row.State},
			})
		}
	}
	for _, declined := range doctorDeclinedTargets {
		reason := declined.Reason
		rows = append(rows, doctorSubsystemResult{
			Name: declined.Name, Command: declined.Command, State: "not_evaluated",
			Exit: nil, Reason: &reason, ErrorCodes: []string{}, WarningCodes: []string{},
			ConfigState: envelope.Config.State, Argv: a.scopeFollowupArgv(request, declined.Argv),
		})
	}

	counts := map[string]int{}
	for _, state := range doctorSubsystemStates {
		counts[state] = 0
	}
	// The overall state is the worst verdict among the subsystems that produced
	// one. A subsystem with no verdict cannot make the host look worse, and
	// — the half that matters — cannot make it look judged: `covers` and
	// `excludes` say exactly what the verdict is a verdict about.
	overall := "healthy"
	covers := []string{}
	excludes := []map[string]any{}
	for _, row := range rows {
		counts[row.State]++
		if doctorVerdictRank(row.State) < 0 {
			excludes = append(excludes, map[string]any{"name": row.Name, "state": row.State, "reason": row.Reason})
			continue
		}
		covers = append(covers, row.Name)
		if doctorVerdictRank(row.State) > doctorVerdictRank(overall) {
			overall = row.State
		}
	}
	sort.Strings(covers)
	// Nothing judged is not a clean bill of health. A green light for a host
	// nobody has described is the "zero eligible read as healthy" shape this
	// project exists to prevent, so it is a config refusal instead.
	nothingJudged := len(covers) == 0
	if nothingJudged {
		overall = "not_configured"
	}
	envelope.Result = map[string]any{
		"state":            overall,
		"subsystems":       rows,
		"counts":           counts,
		"declared":         len(rows),
		"verdict_covers":   covers,
		"verdict_excludes": excludes,
		"read_only":        true,
	}

	if nothingJudged {
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{
			Code:    "doctor_no_prescription",
			Message: "every subsystem was looked up and none of them produced a verdict on this host, so there is nothing to assert",
			Details: map[string]any{"excludes": excludes},
		})
		nextContext(&envelope)
		return envelope, contract.ExitConfig
	}
	exit := doctorFoldExits(contributing)
	if overall != "healthy" && exit == contract.ExitOK {
		// `config source status` exits 0 for every condition, including a
		// configured source that cannot authorise a plan. Folding that 0 would
		// report success for an unhealthy host; callers that key on ok or the
		// exit must still see a refusal.
		exit = contract.ExitRefusal
	}
	if exit == contract.ExitOK {
		return envelope, exit
	}
	envelope.OK = false
	envelope.Errors = append(envelope.Errors, contract.Message{
		Code:    "doctor_subsystem_not_healthy",
		Message: "at least one subsystem doctor did not return a healthy verdict",
		Details: map[string]any{
			"unhealthy":   doctorSubsystemNames(rows, "unhealthy"),
			"unavailable": doctorSubsystemNames(rows, "unavailable"),
			"state":       overall,
		},
	})
	return envelope, exit
}

// doctorFoldExits applies SPEC §8's rule for multiple failures: the most severe
// outcome in the order 5, 3, 4, 2, 1.
func doctorFoldExits(exits []int) int {
	severity := []int{contract.ExitOperational, contract.ExitPartial, contract.ExitConfig, contract.ExitRefusal, contract.ExitUsage}
	for _, candidate := range severity {
		for _, exit := range exits {
			if exit == candidate {
				return candidate
			}
		}
	}
	return contract.ExitOK
}

func doctorSubsystemNames(rows []doctorSubsystemResult, state string) []string {
	names := []string{}
	for _, row := range rows {
		if row.State == state {
			names = append(names, row.Name)
		}
	}
	sort.Strings(names)
	return names
}

// doctorRow classifies one subsystem envelope. Classification reads only the
// exit code, the registered codes, and the config state: never a message.
func (a *App) doctorRow(target doctorTarget, envelope contract.Envelope, exit int) doctorSubsystemResult {
	row := doctorSubsystemResult{
		Name: target.Name, Command: target.Command, Exit: &exit,
		ErrorCodes: messageCodes(envelope.Errors), WarningCodes: messageCodes(envelope.Warnings),
		ConfigState: envelope.Config.State, Argv: target.Argv,
	}
	if target.Command == "config.source.status" {
		// `config source status` inspects the managed source itself, so its own
		// envelope config block is the fixed "absent" placeholder rather than a
		// fact. The state it reports in its result is the fact.
		if status, ok := envelope.Result.(configsource.Status); ok {
			row.ConfigState = status.State
		}
		row.State, row.Reason = doctorConfigSourceState(envelope, exit)
		return row
	}
	row.State, row.Reason = doctorSubsystemState(envelope, exit)
	return row
}

// doctorConfigSourceState classifies `config source status`, which reports the
// source's condition in its result and exits 0 for every condition. An
// unconfigured source is `not_configured`; a source that exists but is dirty,
// stale, malformed or bound to another host is `unhealthy`, because a plan or
// apply cannot be authorised from it.
func doctorConfigSourceState(envelope contract.Envelope, exit int) (string, *string) {
	if exit != contract.ExitOK {
		return "unavailable", reasonOf("config source status did not complete")
	}
	status, ok := envelope.Result.(configsource.Status)
	if !ok {
		return "unavailable", reasonOf("config source status returned no recognisable result")
	}
	if !status.Configured {
		return "not_configured", reasonOf("no managed config source is enrolled on this host")
	}
	if status.State == "ready" && status.InSync {
		return "healthy", nil
	}
	return "unhealthy", reasonOf("managed config source state is " + status.State + " and cannot authorise a plan")
}

// doctorSubsystemState classifies a subsystem doctor envelope.
//
// The load-bearing case is exit 4. It means "the prescription is not usable",
// which covers both "this host has no prescription for this class" — an answer,
// and `not_configured` — and "the source exists but could not be read" — not an
// answer, and `unavailable`. Collapsing the two is the single most repeated
// mistake in this codebase's problem domain (AGENTS.md).
func doctorSubsystemState(envelope contract.Envelope, exit int) (string, *string) {
	switch exit {
	case contract.ExitOK:
		return "healthy", nil
	case contract.ExitConfig:
		for _, message := range envelope.Errors {
			if classConfigMissingCodes[message.Code] {
				return "not_configured", reasonOf("this config source carries no prescription for this class")
			}
		}
		if envelope.Config.State == "absent" {
			return "not_configured", reasonOf("this host has no prescription source, so the class was looked up and found absent")
		}
		return "unavailable", reasonOf("the prescription source is " + envelope.Config.State + ", so the class could not be judged")
	case contract.ExitRefusal:
		if envelope.Result == nil {
			// A refusal that produced no result never reached the judgement:
			// a held lock, an indeterminate probe, an unmet capability. It did
			// not look, so it cannot be reported as having found something.
			return "unavailable", reasonOf("the subsystem doctor refused before it could produce a verdict")
		}
		return "unhealthy", reasonOf("the subsystem doctor found the host does not satisfy its prescription")
	default:
		return "unavailable", reasonOf("the subsystem doctor could not complete")
	}
}

func reasonOf(text string) *string { return &text }

func messageCodes(messages []contract.Message) []string {
	codes := []string{}
	for _, message := range messages {
		codes = append(codes, message.Code)
	}
	return codes
}
