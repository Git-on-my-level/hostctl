// Command secret-fixture records a disposable Darwin Keychain write exercise.
//
// It generates values in memory, supplies them to hostctl only on stdin, checks
// every captured byte for either value, and deletes only its fixed fixture item.
// The command emits a typed summary and never emits captured hostctl output.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"time"

	"hostctl/internal/secrets"
)

const (
	fixtureReference = "m6-write-fixture"
	fixtureService   = "dev.hostctl.m6-write-fixture"
	maxOutputBytes   = 1 << 20
)

type commandEnvelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Errors []struct {
		Code string `json:"code"`
	} `json:"errors"`
}

type commandResult struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
	Envelope commandEnvelope
}

type step struct {
	Name   string `json:"name"`
	Result string `json:"result"`
	Code   string `json:"code,omitempty"`
}

type report struct {
	SchemaVersion string `json:"schema_version"`
	Fixture       string `json:"fixture"`
	Backing       string `json:"backing"`
	Steps         []step `json:"steps"`
	Failure       *step  `json:"failure,omitempty"`
	AuthorityRead string `json:"authority_readback,omitempty"`
	LeakDetected  bool   `json:"leak_detected"`
	Cleanup       string `json:"cleanup"`
}

type setResult struct {
	Reference         string `json:"reference"`
	State             string `json:"state"`
	Overwritten       bool   `json:"overwritten"`
	RoundtripVerified bool   `json:"roundtrip_verified"`
	Receipt           string `json:"receipt"`
}

type statusResult struct {
	References []struct {
		Name     string `json:"name"`
		State    string `json:"state"`
		Verified bool   `json:"verified"`
		Receipt  string `json:"receipt"`
	} `json:"references"`
}

func main() {
	hostctl := flag.String("hostctl", "", "hostctl binary path (absolute or relative to the recorder working directory)")
	config := flag.String("config", "", "fixture config root containing secrets/secrets.json")
	storageConfig := flag.String("storage-config", "", "absolute applied storage prescription copied into the temporary complete config")
	flag.Parse()

	report, err := exercise(*hostctl, *config, *storageConfig)
	encoded, marshalErr := json.Marshal(report)
	if marshalErr == nil {
		_, _ = os.Stdout.Write(append(encoded, '\n'))
	}
	if err != nil || marshalErr != nil {
		os.Exit(1)
	}
}

func exercise(hostctl, fixtureConfig, storageConfig string) (report, error) {
	out := report{SchemaVersion: "1.0", Fixture: fixtureReference, Backing: "os_keychain", Cleanup: "not_needed"}
	if runtime.GOOS != "darwin" {
		return out, errors.New("Darwin fixture runner requires Darwin")
	}
	if hostctl == "" || fixtureConfig == "" || !absolute(storageConfig) {
		return out, errors.New("--hostctl and --config plus absolute --storage-config are required")
	}
	hostctl, err := filepath.Abs(hostctl)
	if err != nil {
		return out, fmt.Errorf("resolve hostctl binary: %w", err)
	}
	fixtureConfig, err = filepath.Abs(fixtureConfig)
	if err != nil {
		return out, fmt.Errorf("resolve fixture config: %w", err)
	}
	config, disposeConfig, err := compositeConfig(fixtureConfig, storageConfig)
	if err != nil {
		return out, err
	}
	defer disposeConfig()
	first, err := randomValue()
	if err != nil {
		return out, err
	}
	defer zero(first)
	second, err := randomValue()
	if err != nil {
		return out, err
	}
	defer zero(second)
	values := [][]byte{first, second}

	created := false
	finish := func(runErr error) (report, error) {
		if created {
			if cleanupErr := deleteFixture(); cleanupErr != nil {
				out.Cleanup = "failed"
				if runErr == nil {
					runErr = cleanupErr
				}
			} else {
				out.Cleanup = "deleted"
				status, statusErr := runHostctl(hostctl, config, nil, "secrets", "status")
				if statusErr != nil || leaked(status, values...) || referenceState(status, fixtureReference) != "absent" {
					out.Cleanup = "unverified"
					if runErr == nil {
						runErr = errors.New("fixture cleanup could not be verified")
					}
				}
			}
		}
		if journalLeak(values...) {
			out.LeakDetected = true
			if runErr == nil {
				runErr = errors.New("secret bytes appeared in the hostctl journal")
			}
		}
		return out, runErr
	}

	preflight, err := runHostctl(hostctl, config, nil, "secrets", "status")
	if err != nil || leaked(preflight, values...) {
		out.LeakDetected = leaked(preflight, values...)
		return finish(errors.New("fixture preflight failed"))
	}
	if referenceState(preflight, fixtureReference) != "absent" {
		out.Steps = append(out.Steps, step{Name: "preflight_absent", Result: "refused_existing_fixture"})
		return finish(errors.New("fixture item already exists; refusing to overwrite or delete it"))
	}
	out.Steps = append(out.Steps, step{Name: "preflight_absent", Result: "passed"})

	create, err := runHostctl(hostctl, config, first, "secrets", "set", "--ref", fixtureReference, "--attended")
	created = fixturePresent(hostctl, config)
	if err != nil || leaked(create, values...) || !validSet(create, false) {
		out.LeakDetected = leaked(create, values...)
		out.Failure = failureStep("attended_create", create)
		if created {
			out.AuthorityRead = nativeFixtureReadback(first)
		}
		return finish(errors.New("attended create failed"))
	}
	if !created {
		return finish(errors.New("attended create reported success but fixture presence was not observable"))
	}
	out.Steps = append(out.Steps, step{Name: "attended_create", Result: "roundtrip_verified"})

	refusal, _ := runHostctl(hostctl, config, second, "secrets", "set", "--ref", fixtureReference, "--attended")
	if leaked(refusal, values...) || refusal.ExitCode != 2 || firstCode(refusal.Envelope) != "secret_overwrite_required" {
		out.LeakDetected = leaked(refusal, values...)
		out.Failure = failureStep("overwrite_without_gate", refusal)
		return finish(errors.New("overwrite refusal did not match the contract"))
	}
	out.Steps = append(out.Steps, step{Name: "overwrite_without_gate", Result: "refused", Code: "secret_overwrite_required"})

	overwrite, err := runHostctl(hostctl, config, second, "secrets", "set", "--ref", fixtureReference, "--attended", "--overwrite")
	if err != nil || leaked(overwrite, values...) || !validSet(overwrite, true) {
		out.LeakDetected = leaked(overwrite, values...)
		out.Failure = failureStep("attended_overwrite", overwrite)
		return finish(errors.New("attended overwrite failed"))
	}
	out.Steps = append(out.Steps, step{Name: "attended_overwrite", Result: "roundtrip_verified"})

	doctor, err := runHostctl(hostctl, config, nil, "secrets", "doctor")
	if err != nil || leaked(doctor, values...) || !validDoctor(doctor) {
		out.LeakDetected = leaked(doctor, values...)
		out.Failure = failureStep("receipt_verify", doctor)
		return finish(errors.New("receipt verification failed"))
	}
	out.Steps = append(out.Steps, step{Name: "receipt_verify", Result: "verified_length_only"})
	return finish(nil)
}

func absolute(path string) bool { return path != "" && filepath.IsAbs(path) }

func compositeConfig(fixtureRoot, storageSource string) (string, func(), error) {
	secretsSource := filepath.Join(fixtureRoot, "secrets", "secrets.json")
	secretsBytes, err := os.ReadFile(secretsSource)
	if err != nil {
		return "", func() {}, fmt.Errorf("read fixture secrets prescription: %w", err)
	}
	storageBytes, err := os.ReadFile(storageSource)
	if err != nil {
		return "", func() {}, fmt.Errorf("read applied storage prescription: %w", err)
	}
	root, err := os.MkdirTemp("", "hostctl-secret-fixture-config-")
	if err != nil {
		return "", func() {}, fmt.Errorf("create temporary complete config: %w", err)
	}
	dispose := func() { _ = os.RemoveAll(root) }
	for _, directory := range []string{filepath.Join(root, "secrets"), filepath.Join(root, "storage")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			dispose()
			return "", func() {}, fmt.Errorf("create temporary config directory: %w", err)
		}
	}
	for path, data := range map[string][]byte{
		filepath.Join(root, "secrets", "secrets.json"):   secretsBytes,
		filepath.Join(root, "storage", "ephemeral.json"): storageBytes,
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			dispose()
			return "", func() {}, fmt.Errorf("write temporary config member: %w", err)
		}
	}
	return root, dispose, nil
}

func randomValue() ([]byte, error) {
	raw := make([]byte, 48)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	encoded := make([]byte, base64.RawURLEncoding.EncodedLen(len(raw)))
	base64.RawURLEncoding.Encode(encoded, raw)
	zero(raw)
	return encoded, nil
}

func runHostctl(binary, config string, input []byte, args ...string) (commandResult, error) {
	argv := append([]string{}, args...)
	argv = append(argv, "--config", config)
	command := exec.Command(binary, argv...)
	if input != nil {
		command.Stdin = bytes.NewReader(input)
	}
	var stdout, stderr limitedBuffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	result := commandResult{ExitCode: 0, Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			result.ExitCode = exitErr.ExitCode()
		} else {
			return result, err
		}
	}
	if stdout.overflow || stderr.overflow {
		return result, errors.New("command output exceeded fixture bound")
	}
	if err := json.Unmarshal(result.Stdout, &result.Envelope); err != nil {
		return result, errors.New("hostctl output was not an envelope")
	}
	if result.ExitCode != 0 || !result.Envelope.OK {
		return result, errors.New("hostctl command did not succeed")
	}
	return result, nil
}

type limitedBuffer struct {
	bytes.Buffer
	overflow bool
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	if b.Len()+len(data) > maxOutputBytes {
		b.overflow = true
		return len(data), nil
	}
	return b.Buffer.Write(data)
}

func leaked(result commandResult, values ...[]byte) bool {
	for _, value := range values {
		if len(value) != 0 && (bytes.Contains(result.Stdout, value) || bytes.Contains(result.Stderr, value)) {
			return true
		}
	}
	return false
}

func validSet(result commandResult, overwritten bool) bool {
	if result.ExitCode != 0 || !result.Envelope.OK {
		return false
	}
	var decoded setResult
	return json.Unmarshal(result.Envelope.Result, &decoded) == nil && decoded.Reference == fixtureReference && decoded.State == "stored" && decoded.Overwritten == overwritten && decoded.RoundtripVerified && decoded.Receipt == "length_only"
}

func referenceState(result commandResult, reference string) string {
	var decoded statusResult
	if json.Unmarshal(result.Envelope.Result, &decoded) != nil {
		return ""
	}
	for _, item := range decoded.References {
		if item.Name == reference {
			return item.State
		}
	}
	return ""
}

func fixturePresent(hostctl, config string) bool {
	status, err := runHostctl(hostctl, config, nil, "secrets", "status")
	return err == nil && referenceState(status, fixtureReference) == "present_unread"
}

func validDoctor(result commandResult) bool {
	var decoded statusResult
	if json.Unmarshal(result.Envelope.Result, &decoded) != nil {
		return false
	}
	for _, item := range decoded.References {
		if item.Name == fixtureReference {
			return item.State == "retrievable_now" && item.Verified && item.Receipt == "length_only"
		}
	}
	return false
}

func firstCode(envelope commandEnvelope) string {
	if len(envelope.Errors) == 0 {
		return ""
	}
	return envelope.Errors[0].Code
}

func failureStep(name string, result commandResult) *step {
	code := firstCode(result.Envelope)
	if code == "" {
		code = fmt.Sprintf("exit_%d", result.ExitCode)
	}
	return &step{Name: name, Result: "failed", Code: code}
}

func deleteFixture() error {
	current, err := user.Current()
	if err != nil || current.Username == "" {
		return errors.New("current account unavailable for fixture cleanup")
	}
	command := exec.Command("/usr/bin/security", "delete-generic-password", "-a", current.Username, "-s", fixtureService)
	command.Stdout = nil
	command.Stderr = nil
	if err := command.Run(); err != nil {
		return fmt.Errorf("delete exact fixture item: %w", err)
	}
	return nil
}

func nativeFixtureReadback(expected []byte) string {
	current, err := user.Current()
	if err != nil || current.Username == "" {
		return "account_unavailable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-a", current.Username, "-s", fixtureService, "-w")
	command.Stderr = nil
	var stdout limitedBuffer
	command.Stdout = &stdout
	if err := command.Run(); err != nil || ctx.Err() != nil || stdout.overflow {
		return "unavailable"
	}
	actual := stdout.Bytes()
	if len(actual) > 0 && actual[len(actual)-1] == '\n' {
		actual = actual[:len(actual)-1]
	}
	defer zero(actual)
	if bytes.Equal(actual, expected) {
		return "exact_match"
	}
	return "different_bytes"
}

func journalLeak(values ...[]byte) bool {
	journal, err := secrets.DefaultJournal()
	if err != nil {
		return true
	}
	data, err := os.ReadFile(journal.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return true
	}
	for _, value := range values {
		if len(value) != 0 && bytes.Contains(data, value) {
			return true
		}
	}
	return false
}

func zero(value []byte) {
	for index := range value {
		value[index] = 0
	}
}
