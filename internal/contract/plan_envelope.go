package contract

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

type planEnvelope struct {
	SchemaVersion   string          `json:"schema_version"`
	Command         string          `json:"command"`
	RequestID       string          `json:"request_id"`
	GeneratedAt     string          `json:"generated_at"`
	Host            Host            `json:"host"`
	Config          Config          `json:"config"`
	SideEffectClass string          `json:"side_effect_class"`
	OK              bool            `json:"ok"`
	Result          json.RawMessage `json:"result"`
	Warnings        []Message       `json:"warnings"`
	Errors          []Message       `json:"errors"`
	NextActions     []Message       `json:"next_actions"`
	Limits          Limits          `json:"limits"`
}

func isAllowedPartialManagedFilesEnvelope(env planEnvelope, result []byte) bool {
	if env.Command != "managed-files.plan" || len(env.Errors) != 1 {
		return false
	}
	msg := env.Errors[0]
	if msg.Code != "managed_file_reference_refused" || msg.Details == nil {
		return false
	}
	var partial struct {
		Refusals []any `json:"refusals"`
	}
	if err := json.Unmarshal(result, &partial); err != nil || len(partial.Refusals) == 0 {
		return false
	}
	count, ok := msg.Details["refusal_count"].(float64)
	if !ok || int(count) != len(partial.Refusals) || float64(int(count)) != count {
		return false
	}
	refs, ok := msg.Details["references"].([]any)
	if !ok || !reflect.DeepEqual(refs, partial.Refusals) {
		return false
	}
	return true
}

// UnwrapPlanEnvelope extracts the frozen plan artifact from a hostctl CLI JSON
// envelope when data carries both "command" and "result" members. Bare plan
// artifacts are returned unchanged so strict artifact decoding and digest
// verification still own the payload.
func UnwrapPlanEnvelope(data []byte, expectedCommands ...string) ([]byte, error) {
	var probe map[string]json.RawMessage
	if err := strictjson.Decode(data, &probe); err != nil {
		return nil, err
	}
	_, hasCommand := probe["command"]
	_, hasResult := probe["result"]
	if !hasCommand || !hasResult {
		return data, nil
	}
	var env planEnvelope
	if err := strictjson.Decode(data, &env); err != nil {
		return nil, fmt.Errorf("plan envelope is invalid: %w", err)
	}
	if env.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("plan envelope schema_version %q is unsupported", env.SchemaVersion)
	}
	if len(expectedCommands) > 0 && !slices.Contains(expectedCommands, env.Command) {
		return nil, fmt.Errorf("plan envelope command %q does not match expected %v", env.Command, expectedCommands)
	}
	result := bytes.TrimSpace(env.Result)
	if len(result) == 0 || bytes.Equal(result, []byte("null")) {
		return nil, errors.New("plan envelope contains no result artifact")
	}
	if !env.OK {
		if !isAllowedPartialManagedFilesEnvelope(env, result) {
			return nil, errors.New("plan envelope reports failure (ok=false)")
		}
	} else if len(env.Errors) > 0 {
		return nil, errors.New("plan envelope carries errors")
	}
	return result, nil
}
