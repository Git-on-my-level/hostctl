package maintenance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

// OutcomeDetails is execution evidence, not policy. Old receipts lack this
// information and therefore cannot establish that a partial run had no faults.
type OutcomeDetails struct {
	SummaryKnown bool           `json:"summary_known"`
	Failed       int            `json:"failed"`
	Uncertain    int            `json:"uncertain"`
	Skipped      int            `json:"skipped"`
	GateReasons  map[string]int `json:"gate_reasons"`
	ErrorCodes   []string       `json:"error_codes"`
}

func (d *OutcomeDetails) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := strictjson.Decode(data, &fields); err != nil {
		return err
	}
	for _, key := range []string{"summary_known", "failed", "uncertain", "skipped", "gate_reasons", "error_codes"} {
		value, ok := fields[key]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("outcome evidence missing %s", key)
		}
	}
	type plain OutcomeDetails
	return strictjson.Decode(data, (*plain)(d))
}

type Assessment struct {
	Completion string `json:"completion"`
	Progress   string `json:"progress"`
	Execution  string `json:"execution"`
	Retention  string `json:"retention"`
}

func (r Run) Assess() *Assessment {
	a := &Assessment{Completion: "failed", Progress: "none_observed", Execution: "unknown", Retention: "unknown"}
	switch r.Outcome {
	case "running":
		a.Completion = "unfinished"
	case "succeeded", "no_work":
		a.Completion = "complete"
	case "partial":
		a.Completion = "partial"
	case "blocked":
		a.Completion = "blocked"
	}
	if r.Applied > 0 && r.ObservedBytes > 0 {
		a.Progress = "observed"
	}
	d := r.Details
	if d == nil || !d.SummaryKnown {
		return a
	}
	a.Execution = "clear"
	switch {
	case d.Failed > 0:
		a.Execution = "failed"
	case d.Uncertain > 0:
		a.Execution = "uncertain"
	}
	for _, code := range d.ErrorCodes {
		// These describe a bounded result. Every other code remains a blocker,
		// including new codes a newer writer may add.
		if code != "apply_partial" && code != "apply_budget_limited" && a.Execution == "clear" {
			a.Execution = "blocked"
		}
	}
	a.Retention = "none"
	if d.Skipped > 0 {
		a.Retention = "safety_retained"
	}
	count := 0
	budgetDeferred := 0
	for reason, n := range d.GateReasons {
		count += n
		switch reason {
		case "apply_budget_limited", "candidate_measurement_overflow":
			budgetDeferred += n
		case "open_handle_present", "active_claim_present", "protected_path", "age_below_minimum", "worktree_admin_owned":
		default:
			a.Retention = "unclassified"
		}
	}
	if count != d.Skipped {
		a.Retention = "unclassified"
	}
	if a.Retention == "safety_retained" && budgetDeferred > 0 {
		a.Retention = "safety_and_budget"
		if budgetDeferred == d.Skipped {
			a.Retention = "budget_deferred"
		}
	}
	return a
}

func (r Run) ProgressingPartial() bool {
	a := r.Assess()
	return r.Outcome == "partial" && r.BacklogKnown && a.Progress == "observed" && a.Execution == "clear" && (a.Retention == "none" || a.Retention == "safety_retained" || a.Retention == "budget_deferred" || a.Retention == "safety_and_budget")
}
