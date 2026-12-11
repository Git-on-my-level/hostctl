package maintenance

import (
	"encoding/json"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"testing"
	"time"
)

func TestPartialHealthRequiresCompleteFaultEvidence(t *testing.T) {
	cases := []struct {
		name      string
		details   *OutcomeDetails
		healthy   bool
		execution string
	}{
		{"legacy unknown", nil, false, "unknown"},
		{"safe retention", &OutcomeDetails{SummaryKnown: true, Skipped: 2, GateReasons: map[string]int{"open_handle_present": 2}}, true, "clear"},
		{"git admin companion", &OutcomeDetails{SummaryKnown: true, Skipped: 11, GateReasons: map[string]int{"worktree_admin_owned": 11}}, true, "clear"},
		{"failure with progress", &OutcomeDetails{SummaryKnown: true, Failed: 1}, false, "failed"},
		{"uncertain with progress", &OutcomeDetails{SummaryKnown: true, Uncertain: 1}, false, "uncertain"},
		{"unknown gate", &OutcomeDetails{SummaryKnown: true, Skipped: 1, GateReasons: map[string]int{"future_gate": 1}}, false, "clear"},
		{"planner fault", &OutcomeDetails{SummaryKnown: true, ErrorCodes: []string{"storage_class_not_plannable"}}, false, "blocked"},
		{"bounded", &OutcomeDetails{SummaryKnown: true, ErrorCodes: []string{"apply_budget_limited"}}, true, "clear"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			s, h, now := fixture(t)
			if err := s.Begin(h, "prior", "digest", now); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Finish(h, "prior", Completion{ExitCode: contract.ExitOperational}, now); err != nil {
				t.Fatal(err)
			}
			if err := s.Begin(h, "next", "digest", now); err != nil {
				t.Fatal(err)
			}
			state, err := s.Finish(h, "next", Completion{ExitCode: contract.ExitPartial, BacklogKnown: true, BacklogRemaining: true, Applied: 8, ObservedBytes: 6921822208, Details: tt.details}, now.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			got := s.Health(now.Add(2 * time.Second))
			if got.Healthy != tt.healthy || got.Assessment.Execution != tt.execution {
				t.Fatalf("health=%+v assessment=%+v", got, got.Assessment)
			}
			if *state.Last.ExitCode != 3 || state.LastSuccessAt != "" {
				t.Fatal("partial changed success evidence", state)
			}
			if tt.healthy && state.ConsecutiveFailures != 0 || !tt.healthy && state.ConsecutiveFailures != 2 {
				t.Fatal("wrong failure streak", state)
			}
		})
	}
}

func TestMissingOutcomeEvidenceCannotBecomeZero(t *testing.T) {
	complete := `{"summary_known":true,"failed":0,"uncertain":0,"skipped":0,"gate_reasons":{},"error_codes":[]}`
	for _, field := range []string{"summary_known", "failed", "uncertain", "skipped", "gate_reasons", "error_codes"} {
		var values map[string]json.RawMessage
		if err := json.Unmarshal([]byte(complete), &values); err != nil {
			t.Fatal(err)
		}
		delete(values, field)
		data, _ := json.Marshal(values)
		var got OutcomeDetails
		if err := json.Unmarshal(data, &got); err == nil {
			t.Fatalf("accepted missing %s", field)
		}
	}
}

func TestBudgetDeferralIsNotAnExecutionFailure(t *testing.T) {
	r := Run{Outcome: "partial", BacklogKnown: true, Applied: 1, ObservedBytes: 1, Details: &OutcomeDetails{SummaryKnown: true, Skipped: 2, GateReasons: map[string]int{"apply_budget_limited": 2}, ErrorCodes: []string{"apply_budget_limited"}}}
	if !r.ProgressingPartial() || r.Assess().Retention != "budget_deferred" {
		t.Fatal(r.Assess())
	}
	r.Details.GateReasons = map[string]int{"apply_budget_limited": 1, "open_handle_present": 1}
	if !r.ProgressingPartial() || r.Assess().Retention != "safety_and_budget" {
		t.Fatal(r.Assess())
	}
}
