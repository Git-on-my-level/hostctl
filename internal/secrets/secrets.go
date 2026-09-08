package secrets

import (
	"errors"
	"fmt"
	"time"

	"hostctl/internal/contract"
	secretconfig "hostctl/internal/secrets/config"
)

const MaxValueBytes = 1024 * 1024

var (
	ErrAbsent             = errors.New("secret reference is absent")
	ErrIndeterminate      = errors.New("secret store state is indeterminate")
	ErrWouldPrompt        = errors.New("secret access would require interaction")
	ErrInteractionDenied  = errors.New("interactive secret access is not allowed in this session")
	ErrOverwriteRequired  = errors.New("secret reference exists and overwrite was not authorized")
	ErrWriteMismatch      = errors.New("stored secret failed roundtrip verification")
	ErrBackingUnsupported = errors.New("secret backing is not supported by this adapter")
	ErrInsecureStore      = errors.New("secret store permissions or identity are insecure")
)

// Value deliberately has no exported fields and no serialization method. It can
// be passed only to in-process consumers. Its formatters are redacting so even a
// stray diagnostic formatter cannot disclose the buffer.
type Value struct {
	bytes []byte
}

func NewValue(value []byte) *Value {
	owned := append([]byte(nil), value...)
	return &Value{bytes: owned}
}

func (v *Value) Bytes() []byte {
	if v == nil {
		return nil
	}
	return v.bytes
}

func (v *Value) Len() int {
	if v == nil {
		return 0
	}
	return len(v.bytes)
}

func (v *Value) Destroy() {
	if v == nil {
		return
	}
	for i := range v.bytes {
		v.bytes[i] = 0
	}
	v.bytes = nil
}

func (*Value) String() string   { return "[REDACTED SECRET]" }
func (*Value) GoString() string { return "[REDACTED SECRET]" }
func (*Value) Format(state fmt.State, verb rune) {
	_, _ = state.Write([]byte("[REDACTED SECRET]"))
}

type Presence struct {
	State      string         `json:"state"`
	Attributes map[string]any `json:"attributes"`
}

type Adapter interface {
	ID() string
	Capabilities(time.Time) contract.CapabilitySet
	Assurance(secretconfig.Reference) map[string]contract.Constraint
	WriteAssurance(secretconfig.Reference) map[string]contract.Constraint
	Presence(secretconfig.Reference) (Presence, error)
	Get(secretconfig.Reference) (*Value, error)
	Set(secretconfig.Reference, *Value, bool) error
}

func ErrorState(err error) string {
	switch {
	case err == nil:
		return "retrievable_now"
	case errors.Is(err, ErrAbsent):
		return "absent"
	case errors.Is(err, ErrWouldPrompt), errors.Is(err, ErrInteractionDenied):
		return "present_locked"
	default:
		return "indeterminate"
	}
}

func Evidence(value string) *string { return &value }

func Implementation(value any, evidence string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: "implementation", Evidence: Evidence(evidence), EvidenceKind: "guarantee"}
}

func Probe(value any, evidence string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: "probe", Evidence: Evidence(evidence), EvidenceKind: "direct"}
}

func Unknown(value any) contract.Constraint {
	return contract.Constraint{Value: value, Basis: "unknown", EvidenceKind: "unknown"}
}

// CapabilitiesFor keeps admission tied to the exact prescribed backing. A
// multi-backing adapter's aggregate discovery cannot authorize another backing.
func CapabilitiesFor(a Adapter, ref secretconfig.Reference, now time.Time) contract.CapabilitySet {
	if selector, ok := a.(interface {
		ForReference(secretconfig.Reference) Adapter
	}); ok {
		return selector.ForReference(ref).Capabilities(now)
	}
	return a.Capabilities(now)
}
