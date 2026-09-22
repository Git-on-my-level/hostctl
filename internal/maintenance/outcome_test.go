package maintenance

import (
	"hostctl/internal/contract"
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
