package app

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/storage/review"
)

// runStorageReview issues the acknowledgement sheet for one review class.
//
// It is read-only and writes no file, exactly as `storage plan` is: the caller
// saves the result, a person edits and signs it, and `storage plan
// --acknowledgement` reads it back. Issuing it is not approving it — the sheet
// arrives with every candidate marked false and acknowledged_by empty, because
// the account that ran the command is not necessarily the person who decides.
func (a *App) runStorageReview(request Request, source config.Source, envelope contract.Envelope, storage *config.Storage) (contract.Envelope, int) {
	class, known := storage.Classes[request.Class]
	if !known {
		return envelope, envelope.Fail(contract.ExitConfig, "storage_class_unknown", fmt.Sprintf("class %s is not in the prescription", request.Class), map[string]any{"class": request.Class})
	}
	if class.Eligibility != "review" {
		return envelope, envelope.Fail(contract.ExitRefusal, "storage_class_not_reviewable",
			"only an eligibility:review class has candidates awaiting a person; an auto class acts on its own",
			map[string]any{"class": request.Class, "eligibility": class.Eligibility})
	}
	report := storageeval.Evaluate(request.Class, class, a.Now())
	if report.State != "healthy" {
		return envelope, envelope.Fail(contract.ExitRefusal, "storage_class_not_plannable",
			"class evaluation did not satisfy its coverage and safety contract, so its candidates are not fit to review",
			map[string]any{"class": request.Class, "state": report.State, "report": report})
	}
	issued := make([]review.Issued, 0, len(report.Retained))
	gates := declaredGates(class)
	for _, candidate := range report.Retained {
		if candidate.Reason != "eligibility_review" {
			continue
		}
		issued = append(issued, review.Issued{
			Path: candidate.Path, Identifier: candidate.Identifier,
			SizeBytes: candidate.SizeBytes, AgeAt: candidate.AgeAt, GatesPassed: gates,
		})
	}
	document, err := review.Issue(request.Class, pointerValue(envelope.Host.ID), pointerValue(source.Identity.Digest), report.SelectorDigest, issued, a.Now())
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "storage_review_failed", "the acknowledgement sheet could not be issued", map[string]any{"class": request.Class, "error": err.Error()})
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the review sheet was issued"); changed {
		return envelope, exit
	}
	envelope.Result = map[string]any{
		"acknowledgement":     document,
		"matched_candidates":  report.MatchedCandidates,
		"awaiting_review":     len(document.Candidates),
		"retained_by_gate":    retainedByGate(report),
		"lifetime_hours":      int64(review.Lifetime.Hours()),
		"reclaimable_bytes":   reviewableBytes(document),
		"selector_digest":     report.SelectorDigest,
		"prescription_digest": pointerValue(source.Identity.Digest),
	}
	if len(document.Candidates) > 0 {
		nextStoragePlanAcknowledged(&envelope, request.Class)
	}
	return envelope, contract.ExitOK
}

// declaredGates names the gates this class requires, all of which a
// review-retained candidate has already passed. It is the evidence the sheet
// carries: a person is being asked to accept a specific set of proofs, and a
// sheet that only listed paths would be asking them to accept nothing in
// particular.
func declaredGates(class config.Class) []string {
	gates := []string{}
	worktree := class.HandlerParameters.Discovery.Mode == "linked_worktrees"
	if worktree {
		gates = append(gates, "worktree_registered")
	}
	if worktree || class.HandlerParameters.Discovery.Mode == "staged_worktrees" {
		gates = append(gates, "vcs_clean")
	}
	if class.Destroy != nil && class.Destroy.Scope == "worktree" {
		gates = append(gates, "untracked_absent")
		remote := ""
		if class.VcsSynced != nil {
			remote = class.VcsSynced.Remote
		}
		gates = append(gates, "vcs_synced:"+remote)
	}
	if class.ActiveClaim != nil && class.ActiveClaim.Document != "" {
		gates = append(gates, "active_claim_absent:"+class.ActiveClaim.AuthorityID)
	}
	for _, marker := range class.ProtectMarkers {
		gates = append(gates, "protect_marker_absent:"+marker)
	}
	for _, sentinel := range class.RequireSentinels {
		gates = append(gates, "sentinel:"+sentinel)
	}
	gates = append(gates, fmt.Sprintf("min_age_hours:%g", class.Age.MinAgeHours))
	return gates
}

// classesAwaitingReview names the classes whose candidates passed every gate
// and are held only for a person, and for which this run was shown no sheet.
// A class with a presented sheet is left out: its owner has already answered,
// and what they did not approve was declined, not overlooked.
func classesAwaitingReview(reports map[string]storageeval.Report, presented map[string]review.Document) []string {
	var names []string
	for name, report := range reports {
		if _, answered := presented[name]; answered {
			continue
		}
		for _, candidate := range report.Retained {
			if candidate.Reason == "eligibility_review" {
				names = append(names, name)
				break
			}
		}
	}
	sort.Strings(names)
	return names
}

// retainedByGate is the other half of the sheet: what was *not* offered for
// review, and which gate held it. Without it, "33 matched, 8 to review" is the
// riddle storage inventory --matched-set already had to answer once.
func retainedByGate(report storageeval.Report) map[string]int {
	counts := map[string]int{}
	for _, candidate := range report.Retained {
		if candidate.Reason == "eligibility_review" {
			continue
		}
		gate := candidate.Reason
		if head, _, found := strings.Cut(gate, ":"); found {
			gate = head
		}
		counts[gate]++
	}
	return counts
}

func reviewableBytes(document review.Document) int64 {
	var total int64
	for _, candidate := range document.Candidates {
		total += candidate.SizeBytes
	}
	return total
}

// loadAcknowledgements reads every --acknowledgement document presented on the
// command line and keys them by the class each names. Two documents for one
// class is a usage mistake with two possible intentions, so it is refused
// rather than resolved by order.
func loadAcknowledgements(paths []string) (map[string]review.Document, *review.Error) {
	documents := map[string]review.Document{}
	for _, path := range paths {
		document, err := review.Load(path)
		if err != nil {
			return nil, err
		}
		if existing, clash := documents[document.Class]; clash {
			return nil, &review.Error{
				Code:    review.CodeUnbound,
				Message: "two acknowledgements were presented for the same policy class",
				Details: map[string]any{"class": document.Class, "issued_at": []string{existing.IssuedAt, document.IssuedAt}},
			}
		}
		documents[document.Class] = document
	}
	return documents, nil
}

// bindAcknowledgements validates each presented document against the host, the
// prescription, and the class as it evaluates right now, and restricts it to
// the candidates still fit to act on. Rejections are returned per class so the
// caller can warn about approvals this run declined to honour.
func bindAcknowledgements(documents map[string]review.Document, reports map[string]storageeval.Report, storage *config.Storage, hostID, prescriptionDigest string, now time.Time) (map[string]review.Binding, map[string][]review.Rejection, *review.Error) {
	bindings := map[string]review.Binding{}
	rejections := map[string][]review.Rejection{}
	for _, className := range sortedClassNames(documents) {
		document := documents[className]
		class, known := storage.Classes[className]
		if !known {
			return nil, nil, &review.Error{Code: review.CodeUnbound, Message: "the acknowledgement names a policy class this prescription does not define", Details: map[string]any{"class": className}}
		}
		if class.Eligibility != "review" {
			return nil, nil, &review.Error{Code: review.CodeUnbound, Message: "the acknowledgement names a class that is not eligibility:review, so there is nothing for a person to confirm", Details: map[string]any{"class": className, "eligibility": class.Eligibility}}
		}
		report, evaluated := reports[className]
		if !evaluated {
			return nil, nil, &review.Error{Code: review.CodeUnbound, Message: "the acknowledgement names a class this run did not evaluate; --class excluded it", Details: map[string]any{"class": className}}
		}
		binding, bindErr := review.Bind(document, className, hostID, prescriptionDigest, report.SelectorDigest, now)
		if bindErr != nil {
			return nil, nil, bindErr
		}
		reviewable := []string{}
		for _, candidate := range report.Retained {
			if candidate.Reason == "eligibility_review" {
				reviewable = append(reviewable, candidate.Path)
			}
		}
		restricted, dropped := binding.Restrict(reviewable)
		bindings[className] = restricted
		if len(dropped) > 0 {
			rejections[className] = dropped
		}
	}
	return bindings, rejections, nil
}

func sortedClassNames(documents map[string]review.Document) []string {
	names := make([]string, 0, len(documents))
	for name := range documents {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// acknowledgementRefusalExit maps a binding failure to its exit. A document
// that is unreadable, malformed, expired, unbound, or unsigned is a refusal to
// act (2), not a configuration fault: the prescription is fine and the
// operator's paperwork is not.
func acknowledgementRefusal(envelope *contract.Envelope, err *review.Error) int {
	return envelope.Fail(contract.ExitRefusal, err.Code, err.Message, err.Details)
}

// warnRejectedAcknowledgements reports approvals this run declined to honour.
//
// It is a warning rather than a refusal: the rest of the sheet is still valid
// and the plan is still worth having. But it must be said out loud and with
// the paths in it, because "I approved eight and got seven" is otherwise
// indistinguishable between hostctl declining and the operator mis-editing the
// document — and the most important case, a path that now names a different
// directory than the one reviewed, is invisible from the plan alone.
func warnRejectedAcknowledgements(envelope *contract.Envelope, rejections map[string][]review.Rejection) {
	if len(rejections) == 0 {
		return
	}
	classes := make([]string, 0, len(rejections))
	for name := range rejections {
		classes = append(classes, name)
	}
	sort.Strings(classes)
	total := 0
	byClass := map[string]any{}
	for _, name := range classes {
		entries := make([]map[string]any, 0, len(rejections[name]))
		for _, rejection := range rejections[name] {
			entries = append(entries, map[string]any{"path": rejection.Path, "reason": rejection.Reason})
		}
		byClass[name] = entries
		total += len(entries)
	}
	envelope.Warnings = append(envelope.Warnings, contract.Message{
		Code:    "review_acknowledgement_candidate_changed",
		Message: "one or more acknowledged candidates were not planned",
		Details: map[string]any{"acknowledged_not_planned": total, "classes": byClass},
	})
}
