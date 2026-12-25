package contract

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

const SchemaVersion = "1.0"

const (
	ExitOK          = 0
	ExitUsage       = 1
	ExitRefusal     = 2
	ExitPartial     = 3
	ExitConfig      = 4
	ExitOperational = 5
)

type Message struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

type Host struct {
	ID       *string `json:"id"`
	Basis    string  `json:"basis,omitempty"`
	Evidence *string `json:"evidence,omitempty"`
}

type Config struct {
	State           string             `json:"state"`
	Source          *string            `json:"source"`
	Digest          *string            `json:"digest"`
	HostID          *string            `json:"host_id"`
	Commit          *string            `json:"commit"`
	Clean           *bool              `json:"clean"`
	ReviewedAt      *string            `json:"reviewed_at"`
	ValidUntil      *string            `json:"valid_until"`
	RemoteFreshness string             `json:"remote_freshness"`
	Diagnostics     []ConfigDiagnostic `json:"diagnostics"`
}

type ConfigDiagnostic struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Path    string `json:"path"`
	Value   any    `json:"value,omitempty"`
}

type Limits struct {
	Limited bool    `json:"limited"`
	Reason  *string `json:"reason"`
}

type Envelope struct {
	SchemaVersion   string    `json:"schema_version"`
	Command         string    `json:"command"`
	RequestID       string    `json:"request_id"`
	GeneratedAt     string    `json:"generated_at"`
	Host            Host      `json:"host"`
	Config          Config    `json:"config"`
	SideEffectClass string    `json:"side_effect_class"`
	OK              bool      `json:"ok"`
	Result          any       `json:"result"`
	Warnings        []Message `json:"warnings"`
	Errors          []Message `json:"errors"`
	NextActions     []Message `json:"next_actions"`
	Limits          Limits    `json:"limits"`
}

func NewEnvelope(command string, now time.Time, host Host, config Config) Envelope {
	if config.Diagnostics == nil {
		config.Diagnostics = []ConfigDiagnostic{}
	}
	return Envelope{
		SchemaVersion: SchemaVersion, Command: command, RequestID: UUID(),
		GeneratedAt: now.UTC().Format(time.RFC3339), Host: host, Config: config,
		SideEffectClass: "read_only", OK: true,
		Warnings: []Message{}, Errors: []Message{}, NextActions: []Message{},
		Limits: Limits{Limited: false},
	}
}

func (e *Envelope) Fail(exit int, code, message string, details map[string]any) int {
	e.OK = false
	e.Result = nil
	e.Errors = append(e.Errors, Message{Code: code, Message: message, Details: nonNil(details)})
	return exit
}

func Warn(code, message string, details map[string]any) Message {
	return Message{Code: code, Message: message, Details: nonNil(details)}
}

func nonNil(v map[string]any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	return v
}

func UUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// There is no safe fallback identity. The fixed all-zero value remains
		// schema-valid while making the entropy failure visible and correlatable.
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	s := hex.EncodeToString(b[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", s[:8], s[8:12], s[12:16], s[16:20], s[20:])
}

// Marshal encodes the complete envelope, nulls and empty members included. It
// is what --verbose prints; MarshalCompact is the default. A self-describing
// command has no host, config or observation time to complete it with.
func Marshal(e Envelope) ([]byte, error) {
	if selfDescribing(e.Command) {
		return MarshalCompact(e)
	}
	return json.Marshal(e)
}

func ConfigStateDetails(config Config) map[string]any {
	if config.Diagnostics == nil {
		config.Diagnostics = []ConfigDiagnostic{}
	}
	return map[string]any{"state": config.State, "diagnostics": config.Diagnostics}
}

func ConfigWarning(config Config) Message {
	return Warn("config_"+config.State, "prescription source is not ready; factual fields remain available", ConfigStateDetails(config))
}
