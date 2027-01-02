package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"sort"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
)

type secretReferenceResult struct {
	Name       string                         `json:"name"`
	Backing    string                         `json:"backing"`
	State      string                         `json:"state"`
	Attributes map[string]any                 `json:"attributes"`
	Assurance  map[string]contract.Constraint `json:"assurance,omitempty"`
	Receipt    string                         `json:"receipt"`
	Verified   bool                           `json:"verified"`
	Length     *int                           `json:"value_length"`
}

func (a *App) runSecretsCapabilities(request Request, envelope contract.Envelope) (contract.Envelope, int) {
	set := a.Secrets.Capabilities(a.Now())
	if err := contract.ValidateCapabilities(set, contract.SecretBaselines, a.Now()); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "secret_capability_schema_invalid", "secrets adapter capability projection violated its assurance schema", map[string]any{"error": err.Error()})
	}
	results := make([]contract.RequirementResult, 0, len(request.Requirements))
	matched := true
	for _, expression := range request.Requirements {
		result, err := contract.MatchRequirement(set, expression)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitUsage, "requirement_invalid", err.Error(), map[string]any{"requirement": expression})
		}
		results = append(results, result)
		matched = matched && result.Matched
	}
	envelope.Result = map[string]any{"class": "secrets", "adapter": a.Secrets.ID(), "capabilities": set, "requirements": results}
	if !matched {
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "secret_capability_requirement_unsatisfied", Message: "one or more secrets capability requirements were not satisfied", Details: map[string]any{"requirements": results}})
		return envelope, contract.ExitRefusal
	}
	return envelope, contract.ExitOK
}

func (a *App) runSecrets(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if request.Command == "secrets.doctor" || request.Command == "secrets.set" {
		envelope.SideEffectClass = "local_operational_write"
	}
	if source.Identity.State != "ready" || source.Identity.Source == nil {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "secrets operations require a ready prescription source", contract.ConfigStateDetails(source.Identity))
	}
	prescription, _, err := secretconfig.Load(*source.Identity.Source, envelope.Host.ID, a.Now())
	if err != nil {
		return secretConfigFailure(envelope, err)
	}
	if request.Command == "secrets.set" {
		return a.runSecretSet(request, source, envelope, prescription)
	}
	if request.Command == "secrets.resolve" {
		return a.runSecretResolve(request, source, envelope, prescription)
	}
	journal, journalErr := secrets.DefaultJournal()
	if journalErr != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "secret_journal_unavailable", "secrets access journal path could not be resolved", map[string]any{"error": journalErr.Error()})
	}
	refs := secretconfig.SortedReferences(prescription)
	if request.Command == "secrets.status" || request.Command == "secrets.inventory" {
		results := make([]secretReferenceResult, 0, len(refs))
		indeterminate := false
		for _, ref := range refs {
			presence, presenceErr := a.Secrets.Presence(ref)
			state := presence.State
			if presenceErr != nil {
				state = secrets.ErrorState(presenceErr)
				if state == "present_locked" {
					state = "indeterminate"
				}
				indeterminate = true
			}
			receipt := "unknown"
			assurance := a.Secrets.Assurance(ref)
			if request.Command == "secrets.inventory" {
				latest, receiptErr := journal.LatestReceipt(ref.Name)
				if receiptErr != nil {
					return envelope, envelope.Fail(contract.ExitOperational, "secret_journal_unavailable", "secrets receipt journal could not be read", map[string]any{"reference": ref.Name, "error": receiptErr.Error()})
				}
				if latest == nil {
					receipt = "absent"
				} else {
					receipt = latest.Mode
					assurance = effectiveSecretAssurance(assurance, latest)
				}
			}
			results = append(results, secretReferenceResult{Name: ref.Name, Backing: ref.Backing, State: state, Attributes: nonNilMap(presence.Attributes), Assurance: assurance, Receipt: receipt, Verified: false})
		}
		if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "secret attributes were inspected"); changed {
			return envelope, exit
		}
		counts := secretCounts(results)
		base := map[string]any{"adapter": a.Secrets.ID(), "references": results, "counts": counts}
		if request.Command == "secrets.status" {
			base["assurance"] = shareAssurance(results)
			if !request.All {
				summarizeStatus(base, results, counts, func(row secretReferenceResult) bool {
					return row.State == "present_unread" && row.Assurance == nil
				})
			}
		}
		envelope.Result = base
		if indeterminate {
			envelope.OK = false
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "secret_presence_indeterminate", Message: "one or more prescribed references could not be inspected without interaction"})
			return envelope, contract.ExitRefusal
		}
		return envelope, contract.ExitOK
	}
	if request.Command != "secrets.doctor" {
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "secrets command is not implemented", nil)
	}
	// Doctor may perform configured verified reads and therefore writes the access
	// journal. Its side-effect declaration reflects that even when no reference is
	// configured for verification.
	held, lockErr := lock.AcquireExclusive("secrets")
	if lockErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_lock_unavailable", "secrets class advisory lock could not be acquired", map[string]any{"error": lockErr.Error()})
	}
	defer held.Close()
	results, findings, present := a.doctorSecrets(envelope, prescription, refs, journal)
	if present < prescription.Coverage.MinPresent {
		findings = append(findings, finding{Code: "secret_coverage_unmet", Severity: "critical", Message: "present reference count is below the configured floor", Evidence: map[string]any{"present": present, "min_present": prescription.Coverage.MinPresent}})
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "secret effects were verified"); changed {
		return envelope, exit
	}
	state := "healthy"
	if len(findings) != 0 {
		state = "unhealthy"
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "secret_doctor_findings", Message: "one or more secrets findings require attention", Details: map[string]any{"finding_count": len(findings)}})
	}
	envelope.Result = map[string]any{"adapter": a.Secrets.ID(), "state": state, "references": results, "findings": findings, "coverage": map[string]any{"min_present": prescription.Coverage.MinPresent, "present": present}}
	if len(findings) != 0 {
		return envelope, contract.ExitRefusal
	}
	return envelope, contract.ExitOK
}

// shareAssurance moves assurance out of the rows into one entry per backing,
// which is what determines it. A row that differs from its backing's entry
// keeps its own, so sharing never misstates a reference.
func shareAssurance(rows []secretReferenceResult) map[string]map[string]contract.Constraint {
	shared := map[string]map[string]contract.Constraint{}
	for i := range rows {
		common, ok := shared[rows[i].Backing]
		if !ok {
			common = rows[i].Assurance
			shared[rows[i].Backing] = common
		}
		if reflect.DeepEqual(common, rows[i].Assurance) {
			rows[i].Assurance = nil
		}
	}
	return shared
}

func (a *App) doctorSecrets(envelope contract.Envelope, prescription *secretconfig.Config, refs []secretconfig.Reference, journal secrets.Journal) ([]secretReferenceResult, []finding, int) {
	results := make([]secretReferenceResult, 0, len(refs))
	findings := []finding{}
	present := 0
	for _, ref := range refs {
		presence, presenceErr := a.Secrets.Presence(ref)
		result := secretReferenceResult{Name: ref.Name, Backing: ref.Backing, State: presence.State, Attributes: nonNilMap(presence.Attributes), Assurance: a.Secrets.Assurance(ref), Receipt: "unknown"}
		if presenceErr != nil {
			result.State = secrets.ErrorState(presenceErr)
			findings = append(findings, finding{Code: "secret_presence_indeterminate", Severity: "critical", Message: "secret presence could not be determined without interaction", Evidence: map[string]any{"reference": ref.Name, "state": result.State}})
			results = append(results, result)
			continue
		}
		if presence.State == "absent" {
			findings = append(findings, finding{Code: "secret_absent", Severity: "critical", Message: "prescribed secret reference is absent", Evidence: map[string]any{"reference": ref.Name, "state": "absent"}})
			results = append(results, result)
			continue
		}
		present++
		latest, receiptErr := journal.LatestReceipt(ref.Name)
		if receiptErr != nil {
			result.State = "indeterminate"
			findings = append(findings, finding{Code: "secret_journal_unavailable", Severity: "critical", Message: "write receipt could not be read", Evidence: map[string]any{"reference": ref.Name, "state": "indeterminate"}})
			results = append(results, result)
			continue
		}
		if latest == nil {
			result.Receipt = "absent"
		} else {
			result.Receipt = latest.Mode
			result.Assurance = effectiveSecretAssurance(result.Assurance, latest)
		}
		if unmet := unmetRequirements(result.Assurance, ref.Require); len(unmet) != 0 {
			findings = append(findings, finding{Code: "secret_requirement_unsatisfied", Severity: "critical", Message: "backing assurance does not satisfy the prescription", Evidence: map[string]any{"reference": ref.Name}})
		}
		if ref.Verify != "non_interactive" {
			results = append(results, result)
			continue
		}
		if err := journal.RecordAccess(ref.Name, "verify", "started", envelope.Command, envelope.RequestID); err != nil {
			result.State = "indeterminate"
			findings = append(findings, finding{Code: "secret_access_journal_failed", Severity: "critical", Message: "access journal failed before retrieval; value was not read", Evidence: map[string]any{"reference": ref.Name, "state": "indeterminate"}})
			results = append(results, result)
			continue
		}
		value, getErr := a.Secrets.Get(ref)
		outcome := "succeeded"
		if getErr != nil {
			outcome = "failed"
		}
		if err := journal.RecordAccess(ref.Name, "verify", outcome, envelope.Command, envelope.RequestID); err != nil {
			if value != nil {
				value.Destroy()
			}
			result.State = "indeterminate"
			findings = append(findings, finding{Code: "secret_access_journal_failed", Severity: "critical", Message: "access outcome could not be journaled", Evidence: map[string]any{"reference": ref.Name, "state": "indeterminate"}})
			results = append(results, result)
			continue
		}
		if getErr != nil {
			result.State = secrets.ErrorState(getErr)
			code := "secret_retrieval_indeterminate"
			if errors.Is(getErr, secrets.ErrWouldPrompt) || errors.Is(getErr, secrets.ErrInteractionDenied) {
				code = "secret_would_prompt"
			} else if errors.Is(getErr, secrets.ErrAbsent) {
				code = "secret_absent"
			}
			findings = append(findings, finding{Code: code, Severity: "critical", Message: "secret could not be verified non-interactively", Evidence: map[string]any{"reference": ref.Name, "state": result.State}})
			results = append(results, result)
			continue
		}
		length := value.Len()
		result.Length = &length
		result.State = "retrievable_now"
		result.Verified = true
		if length < ref.Expect.MinLength {
			findings = append(findings, finding{Code: "secret_length_below_minimum", Severity: "critical", Message: "retrieved value is shorter than the configured minimum", Evidence: map[string]any{"reference": ref.Name}})
			result.Verified = false
		}
		if ref.Receipt != "none" && (latest == nil || latest.Mode != ref.Receipt || !secrets.VerifyReceipt(latest, value)) {
			findings = append(findings, finding{Code: "secret_integrity_drift", Severity: "critical", Message: "retrieved value does not match its write receipt", Evidence: map[string]any{"reference": ref.Name}})
			result.Verified = false
		}
		value.Destroy()
		results = append(results, result)
	}
	return results, findings, present
}

func (a *App) runSecretSet(request Request, source config.Source, envelope contract.Envelope, prescription *secretconfig.Config) (contract.Envelope, int) {
	ref, ok := prescription.References[request.SecretRef]
	if !ok {
		return envelope, envelope.Fail(contract.ExitConfig, "secret_reference_unknown", "secret reference is not prescribed", map[string]any{"reference": request.SecretRef})
	}
	if !request.Attended && (ref.CreatePolicy != "unattended_if_absent" || request.Overwrite) {
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_set_attendance_required", "secret creation requires an attended assertion unless unattended_if_absent is prescribed; overwrite always requires attendance", map[string]any{"reference": request.SecretRef})
	}
	if unmet := unmetRequirements(a.Secrets.WriteAssurance(ref), ref.Require); len(unmet) != 0 {
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_requirement_unsatisfied", "secret backing does not satisfy the prescribed assurance", map[string]any{"reference": ref.Name, "requirements": unmet})
	}
	presence, presenceErr := a.Secrets.Presence(ref)
	if presenceErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_presence_indeterminate", "existing secret state could not be determined", map[string]any{"reference": ref.Name, "state": secrets.ErrorState(presenceErr)})
	}
	overwrite := presence.State == "present_unread"
	if overwrite && !request.Overwrite {
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_overwrite_required", "secret reference already exists; overwrite was not authorized", map[string]any{"reference": ref.Name})
	}
	if file, ok := a.Input.(*os.File); ok {
		if info, err := file.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return envelope, envelope.Fail(contract.ExitRefusal, "secret_set_input_invalid", "secret value must arrive through an inherited pipe or descriptor, not a terminal", map[string]any{"reference": ref.Name})
		}
	}
	reader := a.Input
	if reader == nil {
		reader = bytes.NewReader(nil)
	}
	data, err := io.ReadAll(io.LimitReader(reader, secrets.MaxValueBytes+1))
	if err != nil || len(data) == 0 || len(data) > secrets.MaxValueBytes || len(data) < ref.Expect.MinLength {
		zeroBytes(data)
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_set_input_invalid", "secret input is empty, unreadable, over capacity, or below its configured minimum", map[string]any{"reference": ref.Name})
	}
	value := secrets.NewValue(data)
	zeroBytes(data)
	defer value.Destroy()
	held, lockErr := lock.AcquireExclusive("secrets")
	if lockErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_lock_unavailable", "secrets class advisory lock could not be acquired", map[string]any{"error": lockErr.Error()})
	}
	defer held.Close()
	// Presence is a write gate, so re-evaluate it under the class lock on the
	// exact reference immediately before mutation. The first check only avoids
	// soliciting input for an already-known refusal.
	presence, presenceErr = a.Secrets.Presence(ref)
	if presenceErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_presence_indeterminate", "existing secret state could not be re-verified immediately before write", map[string]any{"reference": ref.Name, "state": secrets.ErrorState(presenceErr)})
	}
	overwrite = presence.State == "present_unread"
	if overwrite && !request.Overwrite {
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_overwrite_required", "secret reference became present before write; overwrite was not authorized", map[string]any{"reference": ref.Name})
	}
	journal, journalErr := secrets.DefaultJournal()
	if journalErr != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "secret_journal_unavailable", "secrets access journal path could not be resolved", map[string]any{"error": journalErr.Error()})
	}
	capability := "set"
	if overwrite {
		capability = "set_overwrite"
	}
	if err := journal.RecordAccess(ref.Name, capability, "started", envelope.Command, envelope.RequestID); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "secret_access_journal_failed", "access journal failed before write; store was not changed", map[string]any{"reference": ref.Name})
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the secret write was admitted but not performed"); changed {
		return envelope, exit
	}
	if err := held.Verify(); err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_lock_unavailable", "secrets class advisory lock no longer verifies; store was not changed", map[string]any{"error": err.Error()})
	}
	setErr := a.Secrets.Set(ref, value, request.Overwrite)
	outcome := "succeeded"
	if setErr != nil {
		outcome = "failed"
	}
	if err := journal.RecordAccess(ref.Name, capability, outcome, envelope.Command, envelope.RequestID); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "secret_access_journal_failed", "write outcome could not be journaled", map[string]any{"reference": ref.Name})
	}
	if setErr != nil {
		return secretSetFailure(envelope, ref.Name, setErr)
	}
	if err := journal.RecordReceipt(ref.Name, ref.Receipt, value, overwrite, a.Secrets.WriteAssurance(ref)); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "secret_access_journal_failed", "write receipt could not be journaled after the verified write", map[string]any{"reference": ref.Name})
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the secret was written and verified"); changed {
		return envelope, exit
	}
	envelope.Result = map[string]any{"reference": ref.Name, "state": "stored", "overwritten": overwrite, "value_length": value.Len(), "roundtrip_verified": true, "receipt": ref.Receipt}
	return envelope, contract.ExitOK
}

func effectiveSecretAssurance(base map[string]contract.Constraint, receipt *secrets.Receipt) map[string]contract.Constraint {
	result := make(map[string]contract.Constraint, len(base))
	for key, constraint := range base {
		result[key] = constraint
	}
	if receipt == nil {
		return result
	}
	for key, constraint := range receipt.Assurance {
		if constraint.Basis == "probe" || constraint.Basis == "implementation" {
			result[key] = constraint
		}
	}
	return result
}

func secretConfigFailure(envelope contract.Envelope, err error) (contract.Envelope, int) {
	var configErr *secretconfig.Error
	if errors.As(err, &configErr) {
		switch configErr.Code {
		case "secrets_config_missing":
			return envelope, envelope.Fail(contract.ExitConfig, "secrets_config_missing", "config source has no secrets prescription", map[string]any{"path": configErr.Path})
		case "secrets_config_host_mismatch":
			return envelope, envelope.Fail(contract.ExitConfig, "secrets_config_host_mismatch", "secrets prescription does not match the live host", map[string]any{"path": configErr.Path})
		case "secrets_config_expired":
			return envelope, envelope.Fail(contract.ExitConfig, "secrets_config_expired", "secrets prescription has expired", map[string]any{"path": configErr.Path})
		default:
			return envelope, envelope.Fail(contract.ExitConfig, "secrets_config_invalid", "secrets prescription is invalid", map[string]any{"path": configErr.Path, "reason": configErr.Code})
		}
	}
	return envelope, envelope.Fail(contract.ExitOperational, "secrets_config_invalid", "secrets prescription could not be loaded", map[string]any{})
}

func secretSetFailure(envelope contract.Envelope, reference string, err error) (contract.Envelope, int) {
	switch {
	case errors.Is(err, secrets.ErrOverwriteRequired):
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_overwrite_required", "secret reference exists and overwrite was not authorized", map[string]any{"reference": reference})
	case errors.Is(err, secrets.ErrInteractionDenied), errors.Is(err, secrets.ErrWouldPrompt):
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_interaction_not_allowed", "secret write is unavailable outside an attended local interactive session", map[string]any{"reference": reference})
	case errors.Is(err, secrets.ErrWriteMismatch):
		return envelope, envelope.Fail(contract.ExitOperational, "secret_write_mismatch", "stored secret failed same-invocation roundtrip verification", map[string]any{"reference": reference})
	default:
		return envelope, envelope.Fail(contract.ExitOperational, "secret_write_failed", "secret write failed", map[string]any{"reference": reference})
	}
}

func unmetRequirements(assurance map[string]contract.Constraint, requirements map[string]any) []map[string]any {
	keys := make([]string, 0, len(requirements))
	for key := range requirements {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	results := []map[string]any{}
	for _, key := range keys {
		actual, ok := assurance[key]
		matched := ok && (actual.Basis == "probe" || actual.Basis == "implementation") && jsonEqual(actual.Value, requirements[key])
		if !matched {
			var value any
			var basis any
			if ok {
				value = actual.Value
				basis = actual.Basis
			}
			results = append(results, map[string]any{"requirement": key, "expected": requirements[key], "actual": value, "basis": basis})
		}
	}
	return results
}

func jsonEqual(left, right any) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && reflect.DeepEqual(leftJSON, rightJSON)
}

func secretCounts(results []secretReferenceResult) map[string]int {
	counts := map[string]int{"total": len(results), "present": 0, "absent": 0, "indeterminate": 0}
	for _, result := range results {
		switch result.State {
		case "present_unread", "retrievable_now":
			counts["present"]++
		case "absent":
			counts["absent"]++
		default:
			counts["indeterminate"]++
		}
	}
	return counts
}

func nonNilMap(value map[string]any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	return value
}

func zeroBytes(value []byte) {
	for i := range value {
		value[i] = 0
	}
}
