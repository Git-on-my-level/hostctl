package darwinkeychain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
)

type Adapter struct{}

var sessionProbe = securitySession

func New() *Adapter { return &Adapter{} }

func (*Adapter) ID() string { return "secrets/darwin-keychain" }

func (a *Adapter) Capabilities(now time.Time) contract.CapabilitySet {
	graphic, remote, sessionErr := sessionProbe()
	interactive := sessionErr == nil && graphic && !remote
	until := now.Add(30 * time.Second).UTC().Format(time.RFC3339)
	probed := now.UTC().Format(time.RFC3339)
	capability := func(status string, executable bool, state string, constraints map[string]contract.Constraint) contract.Capability {
		return contract.Capability{Status: status, Executable: executable, Constraints: constraints, ProbedAt: probed, ValidUntil: until, ProbeState: state}
	}
	sessionEvidence := fmt.Sprintf("caller security session graphic=%t remote=%t", graphic, remote)
	readStatus, readState := "degraded", "complete"
	if !interactive {
		readStatus, readState = "unavailable", "failed"
	}
	set := contract.CapabilitySet{
		"secret_list": capability("supported", true, "complete", map[string]contract.Constraint{
			"backing":           secrets.Probe("os_keychain", "Security.framework generic-password authority is present"),
			"enumeration_scope": secrets.Implementation("prescribed_references", "adapter enumerates only config references"),
		}),
		"secret_presence": capability("supported", true, "complete", map[string]contract.Constraint{
			"prompt_risk":      secrets.Implementation(false, "SecItemCopyMatching uses kSecUseAuthenticationUIFail and never asks for value data"),
			"attribute_source": secrets.Probe("SecItemCopyMatching.attributes", "Security.framework attribute query"),
		}),
		"secret_verify": capability(readStatus, interactive, readState, map[string]contract.Constraint{
			"prompt_risk":                  secrets.Implementation(false, "verification forces authentication UI failure rather than prompting"),
			"receipt_check":                secrets.Implementation(true, "hostctl checks the latest write receipt after retrieval"),
			"requires_interactive_session": secrets.Implementation(true, "login Keychain access is session-bound"),
		}),
		"secret_get": capability(readStatus, interactive, readState, a.getConstraints(sessionEvidence, interactive)),
		"secret_set": capability(readStatus, interactive, readState, a.setConstraints(sessionEvidence, interactive)),
	}
	if !NativeAvailable {
		for name, c := range set {
			c.Status, c.Executable, c.ProbeState = "unavailable", false, "failed"
			c.Constraints["native_implementation"] = secrets.Implementation(false, "binary built without Darwin CGO Security.framework support; install a native release")
			set[name] = c
		}
	}
	return set
}

func (*Adapter) Assurance(ref secretconfig.Reference) map[string]contract.Constraint {
	return map[string]contract.Constraint{
		"backing":           secrets.Implementation("os_keychain", "reference selects a generic-password item"),
		"hardware_backed":   secrets.Unknown("item_acl_dependent"),
		"encrypted_at_rest": secrets.Implementation(true, "Darwin Keychain encrypts generic-password value data at rest"),
		"access_control":    secrets.Unknown("item_acl_unverified"),
	}
}

func (a *Adapter) WriteAssurance(ref secretconfig.Reference) map[string]contract.Constraint {
	assurance := a.Assurance(ref)
	assurance["access_control"] = secrets.Implementation("any_same_user_process", "attended write installs and verifies the live decrypt ACL before success")
	return assurance
}

func (a *Adapter) getConstraints(sessionEvidence string, interactive bool) map[string]contract.Constraint {
	unlock := "unavailable_session"
	if interactive {
		unlock = "indeterminate"
	}
	return map[string]contract.Constraint{
		"backing":                      secrets.Probe("os_keychain", "Security.framework generic-password authority is present"),
		"hardware_backed":              secrets.Unknown("item_acl_dependent"),
		"encrypted_at_rest":            secrets.Implementation(true, "Darwin Keychain encrypts generic-password value data at rest"),
		"access_control":               secrets.Implementation("any_same_user_process", "incumbent-compatible login Keychain item ACL"),
		"requires_interactive_session": secrets.Implementation(true, "login Keychain access is session-bound"),
		"unlock_state":                 secrets.Probe(unlock, sessionEvidence),
		"prompt_risk":                  secrets.Implementation(false, "get forces authentication UI failure rather than prompting"),
	}
}

func (a *Adapter) setConstraints(sessionEvidence string, interactive bool) map[string]contract.Constraint {
	constraints := a.getConstraints(sessionEvidence, interactive)
	constraints["prompt_risk"] = secrets.Implementation(true, "attended SecItemUpdate may display the platform authorization UI")
	constraints["write_verification"] = secrets.Implementation("same_invocation_byte_compare", "native SecItem write is read back and byte-compared before success")
	constraints["max_value_bytes"] = secrets.Implementation(secrets.MaxValueBytes, "input and platform readback channels are bounded by hostctl")
	constraints["value_encoding"] = secrets.Implementation("utf8_without_nul_cr_lf", "roundtrip verification uses the bounded platform security client output channel")
	return constraints
}

func (*Adapter) Presence(ref secretconfig.Reference) (secrets.Presence, error) {
	if ref.Backing != "os_keychain" {
		return secrets.Presence{State: "indeterminate", Attributes: map[string]any{}}, secrets.ErrBackingUnsupported
	}
	status := keychainPresence(ref.Item.Account, ref.Item.Service)
	switch status {
	case statusSuccess:
		return secrets.Presence{State: "present_unread", Attributes: map[string]any{"backing": "os_keychain", "service": ref.Item.Service, "account": ref.Item.Account}}, nil
	case statusItemNotFound:
		return secrets.Presence{State: "absent", Attributes: map[string]any{"backing": "os_keychain", "service": ref.Item.Service, "account": ref.Item.Account}}, nil
	case statusInteractionNotAllowed, statusAuthFailed, statusUserCanceled:
		return secrets.Presence{State: "indeterminate", Attributes: map[string]any{"backing": "os_keychain", "service": ref.Item.Service, "account": ref.Item.Account}}, fmt.Errorf("keychain attribute query refused: %w", secrets.ErrWouldPrompt)
	default:
		return secrets.Presence{State: "indeterminate", Attributes: map[string]any{"backing": "os_keychain", "service": ref.Item.Service, "account": ref.Item.Account}}, fmt.Errorf("keychain attribute query failed with status %d: %w", status, secrets.ErrIndeterminate)
	}
}

func (*Adapter) Get(ref secretconfig.Reference) (*secrets.Value, error) {
	if ref.Backing != "os_keychain" {
		return nil, secrets.ErrBackingUnsupported
	}
	graphic, remote, err := sessionProbe()
	if err != nil || !graphic || remote {
		return nil, secrets.ErrInteractionDenied
	}
	presence, presenceErr := New().Presence(ref)
	if presenceErr != nil {
		return nil, presenceErr
	}
	if presence.State == "absent" {
		return nil, secrets.ErrAbsent
	}
	// The legacy login-Keychain authority can block indefinitely inside a direct
	// SecItem value read even when an LAContext forbids UI (observed on the
	// reference host). The platform's own security client is therefore the value
	// transport: service and account are non-secret argv, value bytes travel only
	// through a bounded anonymous pipe, stderr is discarded, and a deadline kills
	// the authority rather than letting verification hang. No consumer is exec'd.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-a", ref.Item.Account, "-s", ref.Item.Service, "-w")
	command.WaitDelay = time.Second
	command.Stdin = nil
	command.Stderr = io.Discard
	command.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + os.Getenv("HOME")}
	// security -w appends one trailing LF, so allow MaxValueBytes+1 on the wire
	// and enforce MaxValueBytes after stripping that terminator.
	output := &boundedOutput{limit: secrets.MaxValueBytes + 1, cancel: cancel}
	command.Stdout = output
	defer output.zero()
	err = command.Run()
	data, overflow := output.snapshot()
	defer clear(data)
	if overflow {
		return nil, fmt.Errorf("keychain value exceeds verified capacity: %w", secrets.ErrIndeterminate)
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("keychain read timed out: %w", secrets.ErrIndeterminate)
		}
		return nil, secrets.ErrWouldPrompt
	}
	if len(data) > 0 && data[len(data)-1] == '\n' {
		data = data[:len(data)-1]
	}
	if len(data) > secrets.MaxValueBytes {
		return nil, fmt.Errorf("keychain value exceeds verified capacity: %w", secrets.ErrIndeterminate)
	}
	return secrets.NewValue(data), nil
}

type boundedOutput struct {
	mu       sync.Mutex
	bytes    []byte
	limit    int
	overflow bool
	cancel   context.CancelFunc
}

func (w *boundedOutput) Write(value []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	remaining := w.limit - len(w.bytes)
	if remaining <= 0 || len(value) > remaining {
		if remaining > 0 {
			w.bytes = append(w.bytes, value[:remaining]...)
		}
		w.overflow = true
		if w.cancel != nil {
			w.cancel()
		}
		return len(value), nil
	}
	w.bytes = append(w.bytes, value...)
	return len(value), nil
}

func (w *boundedOutput) snapshot() ([]byte, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.bytes...), w.overflow
}

func (w *boundedOutput) zero() {
	w.mu.Lock()
	defer w.mu.Unlock()
	clear(w.bytes)
	w.bytes = nil
}

func (a *Adapter) Set(ref secretconfig.Reference, value *secrets.Value, overwrite bool) error {
	if ref.Backing != "os_keychain" {
		return secrets.ErrBackingUnsupported
	}
	if value == nil || value.Len() == 0 || value.Len() > secrets.MaxValueBytes {
		return fmt.Errorf("secret value length is outside the verified bound")
	}
	if !utf8.Valid(value.Bytes()) || bytes.IndexByte(value.Bytes(), 0) >= 0 || bytes.ContainsAny(value.Bytes(), "\r\n") {
		return fmt.Errorf("Darwin Keychain transport supports UTF-8 values without NUL, CR, or LF")
	}
	graphic, remote, err := sessionProbe()
	if err != nil || !graphic || remote {
		return secrets.ErrInteractionDenied
	}
	presence, err := a.Presence(ref)
	if err != nil {
		return err
	}
	exists := presence.State == "present_unread"
	if exists && !overwrite {
		return secrets.ErrOverwriteRequired
	}
	status := keychainSet(ref.Item.Account, ref.Item.Service, value.Bytes(), exists)
	switch status {
	case statusSuccess:
	case statusInteractionNotAllowed, statusAuthFailed, statusUserCanceled:
		return secrets.ErrInteractionDenied
	default:
		return fmt.Errorf("keychain write failed with status %d", status)
	}
	stored, err := a.Get(ref)
	if err != nil {
		return fmt.Errorf("keychain roundtrip read failed: %w", secrets.ErrWriteMismatch)
	}
	defer stored.Destroy()
	if !bytes.Equal(stored.Bytes(), value.Bytes()) {
		return secrets.ErrWriteMismatch
	}
	return nil
}

const (
	statusSuccess               = 0
	statusUserCanceled          = -128
	statusAuthFailed            = -25293
	statusItemNotFound          = -25300
	statusInteractionNotAllowed = -25308
)
