package app

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/schema"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
)

func validateInventoryResultSchema(t *testing.T, result any) []byte {
	t.Helper()
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	if violations := validator.ValidateJSON("hostctl/storage-inventory-result/1.0", data); len(violations) != 0 {
		t.Fatal(violations)
	}
	return data
}

func TestInventoryMatchedSetAdmissionRejectionsSchema(t *testing.T) {
	for _, tc := range []struct {
		name   string
		counts map[string]int
	}{
		{name: "nil"},
		{name: "empty", counts: map[string]int{}},
		{name: "blocked", counts: map[string]int{"ignored_content_not_allowlisted": 2, "ignored_credential_marker": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observation, err := (&fakeStorage{}).Observe()
			if err != nil {
				t.Fatal(err)
			}
			result := inventoryResult(observation)
			result["matched_set"] = matchedSetResult(map[string]storageeval.Report{"worktrees": {AdmissionRejections: tc.counts}})
			data := validateInventoryResultSchema(t, result)
			var decoded struct {
				MatchedSet struct {
					Classes []map[string]json.RawMessage `json:"classes"`
				} `json:"matched_set"`
			}
			if err := json.Unmarshal(data, &decoded); err != nil {
				t.Fatal(err)
			}
			if len(decoded.MatchedSet.Classes) != 1 {
				t.Fatal("missing class")
			}
			raw, present := decoded.MatchedSet.Classes[0]["admission_rejections"]
			if len(tc.counts) == 0 {
				if present {
					t.Fatalf("empty counts must be omitted, got %s", raw)
				}
				return
			}
			if !present {
				t.Fatal("rejection counts omitted")
			}
			var counts map[string]int
			if err := json.Unmarshal(raw, &counts); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(counts, tc.counts) {
				t.Fatalf("counts %v want %v", counts, tc.counts)
			}
		})
	}
}
