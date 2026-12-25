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
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/secrets"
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
	SchemaVersion  string          `json:"schema_version"`
	Fixture        string          `json:"fixture"`
	Backing        string          `json:"backing"`
	Steps          []step          `json:"steps"`
	Failure        *step           `json:"failure,omitempty"`
	ConsumerDomain string          `json:"consumer_domain,omitempty"`
	AuthorityRead  string          `json:"authority_readback,omitempty"`
	LeakDetected   bool            `json:"leak_detected"`
	Cleanup        string          `json:"cleanup"`
	Rotation       *rotationReport `json:"live_rotation,omitempty"`
}

type rotationReport struct {
	Reference      string `json:"reference"`
	State          string `json:"state"`
	ConsumerDomain string `json:"consumer_domain"`
	AuthorityRead  string `json:"authority_readback"`
	Receipt        string `json:"receipt"`
	LeakDetected   bool   `json:"leak_detected"`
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
	backgroundProbe := flag.Bool("background-probe", false, "internal: run the native consumer inside a disposable Background-domain service")
	probeSocket := flag.String("probe-socket", "", "internal: owner-only local socket used by the background probe")
	probeAccount := flag.String("probe-account", "", "internal: non-secret Keychain account label for the background probe")
	probeService := flag.String("probe-service", "", "internal: non-secret Keychain service label for the background probe")
	checkBackgroundDomain := flag.Bool("check-background-domain", false, "verify the disposable probe starts in the Background domain without reading a credential")
	rotationConfig := flag.String("rotation-config", "", "complete reviewed config root for an optional existing-item rotation in the same attended window")
	rotationRef := flag.String("rotation-ref", "", "existing prescribed reference to rotate without changing its value")
	rotationAccount := flag.String("rotation-account", "", "non-secret platform account label for the existing rotation item")
	rotationService := flag.String("rotation-service", "", "non-secret platform service label for the existing rotation item")
	flag.Parse()
	if *backgroundProbe {
		os.Exit(backgroundProbeChild(*probeSocket, *probeAccount, *probeService))
	}
	if *checkBackgroundDomain {
		domain, verdict, err := backgroundConsumerReadback(nil, "", "")
		result := map[string]any{"domain": domain, "verdict": verdict, "ok": err == nil && domain == "Background"}
		if err != nil {
			result["error"] = err.Error()
		}
		_ = json.NewEncoder(os.Stdout).Encode(result)
		if err != nil || domain != "Background" {
			os.Exit(1)
		}
		return
	}

	report, err := exercise(*hostctl, *config, *storageConfig)
	rotationRequested := *rotationConfig != "" || *rotationRef != "" || *rotationAccount != "" || *rotationService != ""
	if err == nil && rotationRequested {
		if *rotationConfig == "" || *rotationRef == "" || *rotationAccount == "" || *rotationService == "" {
			err = errors.New("all rotation flags are required together")
		} else {
			rotation, rotationErr := rotateExisting(*hostctl, *rotationConfig, *rotationRef, *rotationAccount, *rotationService)
			report.Rotation = &rotation
			err = rotationErr
		}
	}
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
				status, statusErr := runHostctl(hostctl, config, nil, "secrets", "status", "--all")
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

	preflight, err := runHostctl(hostctl, config, nil, "secrets", "status", "--all")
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
	if err != nil || leaked(create, values...) || !validSet(create, fixtureReference, false) {
		out.LeakDetected = leaked(create, values...)
		out.Failure = failureStep("attended_create", create)
		if created {
			out.AuthorityRead = nativeReadback(first, currentUsername(), fixtureService)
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
	if err != nil || leaked(overwrite, values...) || !validSet(overwrite, fixtureReference, true) {
		out.LeakDetected = leaked(overwrite, values...)
		out.Failure = failureStep("attended_overwrite", overwrite)
		return finish(errors.New("attended overwrite failed"))
	}
	out.Steps = append(out.Steps, step{Name: "attended_overwrite", Result: "roundtrip_verified"})

	// The consumer boundary is intentionally outside hostctl. Prove that the
	// item ACL installed by the attended create is usable by an independent
	// platform client in the caller's Background launchd domain. Expected bytes
	// cross only an owner-only local socket; authority bytes stay in the child,
	// are compared and zeroed there, and only the typed verdict is emitted.
	out.ConsumerDomain, out.AuthorityRead, err = backgroundConsumerReadback(second, currentUsername(), fixtureService)
	if err != nil || out.ConsumerDomain != "Background" {
		out.Failure = &step{Name: "background_consumer_domain", Result: "failed", Code: "unavailable"}
		return finish(errors.New("disposable platform client could not run in the Background launchd domain"))
	}
	out.Steps = append(out.Steps, step{Name: "background_consumer_domain", Result: "verified"})
	if out.AuthorityRead != "exact_match" {
		out.Failure = &step{Name: "background_consumer_read", Result: "failed", Code: out.AuthorityRead}
		return finish(errors.New("independent background platform client could not read exact fixture bytes"))
	}
	out.Steps = append(out.Steps, step{Name: "background_consumer_read", Result: "exact_match"})

	doctor, err := runHostctl(hostctl, config, nil, "secrets", "doctor")
	if err != nil || leaked(doctor, values...) || !validDoctor(doctor, fixtureReference) {
		out.LeakDetected = leaked(doctor, values...)
		out.Failure = failureStep("receipt_verify", doctor)
		return finish(errors.New("receipt verification failed"))
	}
	out.Steps = append(out.Steps, step{Name: "receipt_verify", Result: "verified_length_only"})
	return finish(nil)
}

func absolute(path string) bool { return path != "" && filepath.IsAbs(path) }

func rotateExisting(hostctl, config, reference, account, service string) (rotationReport, error) {
	out := rotationReport{Reference: reference, State: "not_started", ConsumerDomain: "unavailable", AuthorityRead: "not_checked", Receipt: "not_checked"}
	if runtime.GOOS != "darwin" || hostctl == "" || !absolute(config) || reference == "" || account == "" || service == "" {
		return out, errors.New("existing rotation requires Darwin and complete non-empty bindings")
	}
	preflight, err := runHostctl(hostctl, config, nil, "secrets", "status", "--all")
	if err != nil || referenceState(preflight, reference) != "present_unread" {
		return out, errors.New("existing rotation preflight did not prove presence")
	}
	value, err := readAuthorityValue(account, service)
	if err != nil {
		return out, err
	}
	defer value.Destroy()
	set, err := runHostctl(hostctl, config, value.Bytes(), "secrets", "set", "--ref", reference, "--attended", "--overwrite")
	if err != nil || leaked(set, value.Bytes()) || !validSet(set, reference, true) {
		out.LeakDetected = leaked(set, value.Bytes())
		out.State = "write_failed"
		return out, errors.New("existing attended rotation failed")
	}
	out.State = "roundtrip_verified"
	out.Receipt = "length_only"
	out.ConsumerDomain, out.AuthorityRead, err = backgroundConsumerReadback(value.Bytes(), account, service)
	if err != nil || out.ConsumerDomain != "Background" || out.AuthorityRead != "exact_match" {
		return out, errors.New("existing rotation did not pass independent Background-domain exact read")
	}
	doctor, err := runHostctl(hostctl, config, nil, "secrets", "doctor")
	if err != nil || leaked(doctor, value.Bytes()) || !validDoctor(doctor, reference) {
		out.LeakDetected = leaked(doctor, value.Bytes())
		return out, errors.New("existing rotation receipt assurance did not verify")
	}
	if journalLeak(value.Bytes()) {
		out.LeakDetected = true
		return out, errors.New("existing secret bytes appeared in the hostctl journal")
	}
	out.State = "verified_background_read"
	return out, nil
}

func readAuthorityValue(account, service string) (*secrets.Value, error) {
	current, err := user.Current()
	if err != nil || current.HomeDir == "" {
		return nil, errors.New("current account unavailable for existing rotation")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-a", account, "-s", service, "-w")
	command.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + current.HomeDir}
	command.Stderr = io.Discard
	output := &secretOutput{limit: secrets.MaxValueBytes + 1}
	command.Stdout = output
	if err := command.Run(); err != nil || ctx.Err() != nil || output.overflow {
		output.zero()
		return nil, errors.New("existing platform authority read failed")
	}
	if len(output.bytes) > 0 && output.bytes[len(output.bytes)-1] == '\n' {
		output.bytes = output.bytes[:len(output.bytes)-1]
	}
	if len(output.bytes) == 0 || len(output.bytes) > secrets.MaxValueBytes {
		output.zero()
		return nil, errors.New("existing platform authority value is outside the verified bound")
	}
	value := secrets.NewValue(output.bytes)
	output.zero()
	return value, nil
}

type secretOutput struct {
	bytes    []byte
	limit    int
	overflow bool
}

func (output *secretOutput) Write(value []byte) (int, error) {
	remaining := output.limit - len(output.bytes)
	if remaining <= 0 || len(value) > remaining {
		if remaining > 0 {
			output.bytes = append(output.bytes, value[:remaining]...)
		}
		output.overflow = true
		return len(value), nil
	}
	output.bytes = append(output.bytes, value...)
	return len(value), nil
}

func (output *secretOutput) zero() {
	zero(output.bytes)
	output.bytes = nil
}

func currentUsername() string {
	current, err := user.Current()
	if err != nil {
		return ""
	}
	return current.Username
}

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
	argv = append(argv, "--config", config, "--verbose")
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
	// A failure without a result writes its envelope to stderr.
	document := result.Stdout
	if len(document) == 0 {
		document = result.Stderr
	}
	if err := json.Unmarshal(document, &result.Envelope); err != nil {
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

func validSet(result commandResult, reference string, overwritten bool) bool {
	if result.ExitCode != 0 || !result.Envelope.OK {
		return false
	}
	var decoded setResult
	return json.Unmarshal(result.Envelope.Result, &decoded) == nil && decoded.Reference == reference && decoded.State == "stored" && decoded.Overwritten == overwritten && decoded.RoundtripVerified && decoded.Receipt == "length_only"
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
	status, err := runHostctl(hostctl, config, nil, "secrets", "status", "--all")
	return err == nil && referenceState(status, fixtureReference) == "present_unread"
}

func validDoctor(result commandResult, reference string) bool {
	var decoded statusResult
	if json.Unmarshal(result.Envelope.Result, &decoded) != nil {
		return false
	}
	for _, item := range decoded.References {
		if item.Name == reference {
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

func nativeReadback(expected []byte, account, service string) string {
	current, err := user.Current()
	if err != nil || account == "" || service == "" {
		return "account_unavailable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-a", account, "-s", service, "-w")
	command.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + current.HomeDir}
	command.Stderr = nil
	var stdout limitedBuffer
	command.Stdout = &stdout
	if err := command.Run(); err != nil || ctx.Err() != nil || stdout.overflow {
		return "unavailable"
	}
	return classifyReadback(expected, stdout.Bytes())
}

func classifyReadback(expected, output []byte) string {
	defer zero(output)
	actual := output
	if len(actual) > 0 && actual[len(actual)-1] == '\n' {
		actual = actual[:len(actual)-1]
	}
	if bytes.Equal(actual, expected) {
		return "exact_match"
	}
	return "different_bytes"
}

type backgroundAnchor struct {
	ASID string
}

var (
	asidPattern       = regexp.MustCompile(`(?m)^\s*asid = ([0-9]+)$`)
	backgroundPattern = regexp.MustCompile(`(?m)^\s*session = Background$`)
)

// backgroundConsumerReadback launches this fixture executable through a
// disposable one-shot definition in the existing per-user Background session.
// The child sends its PID first; the parent proves that PID carries the same
// audit session as the Background domain before sending expected bytes over an
// owner-only local socket. The child compares and zeroes the bytes and returns
// one typed byte. The exact definition is unloaded before its temporary file is
// removed; it is comparison infrastructure, never installed automation.
func backgroundConsumerReadback(expected []byte, account, service string) (domain string, verdict string, runErr error) {
	current, err := user.Current()
	if err != nil || current.Uid == "" {
		return "unavailable", "unavailable", errors.New("current account unavailable for background probe")
	}
	executable, err := os.Executable()
	if err != nil {
		return "unavailable", "unavailable", errors.New("fixture executable unavailable")
	}
	root, err := os.MkdirTemp("", "hostctl-m6-background-probe-")
	if err != nil {
		return "unavailable", "unavailable", errors.New("create background probe directory")
	}
	defer os.RemoveAll(root)
	socketPath := filepath.Join(root, "probe.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return "unavailable", "unavailable", errors.New("listen for background probe")
	}
	defer listener.Close()
	if err := os.Chmod(socketPath, 0o600); err != nil {
		return "unavailable", "unavailable", errors.New("protect background probe socket")
	}
	anchor, err := backgroundDomainAnchor(current.Uid)
	if err != nil {
		return "unavailable", "unavailable", err
	}
	label := fmt.Sprintf("dev.hostctl.m6-background-probe.%d", os.Getpid())
	plistPath := filepath.Join(root, "probe.plist")
	if err := os.WriteFile(plistPath, []byte(backgroundProbePlist(label, executable, socketPath, account, service)), 0o600); err != nil {
		return "unavailable", "unavailable", errors.New("write background probe definition")
	}
	load := exec.Command("/bin/launchctl", "load", "-S", "Background", plistPath)
	load.Stdout = io.Discard
	load.Stderr = io.Discard
	if err := load.Run(); err != nil {
		return "unavailable", "unavailable", errors.New("load disposable Background probe")
	}
	defer func() {
		unload := exec.Command("/bin/launchctl", "unload", "-S", "Background", plistPath)
		unload.Stdout = io.Discard
		unload.Stderr = io.Discard
		_ = unload.Run()
		probe := exec.Command("/bin/launchctl", "print", "user/"+current.Uid+"/"+label)
		probe.Stdout = io.Discard
		probe.Stderr = io.Discard
		if err := probe.Run(); err == nil && runErr == nil {
			runErr = errors.New("disposable Background probe remained loaded")
		}
	}()

	unixListener, ok := listener.(*net.UnixListener)
	if !ok {
		return "unavailable", "unavailable", errors.New("background probe listener type unavailable")
	}
	if err := unixListener.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return "unavailable", "unavailable", errors.New("bound background probe deadline")
	}
	connection, err := listener.Accept()
	if err != nil {
		return "unavailable", "unavailable", errors.New("accept background probe")
	}
	defer connection.Close()
	if err := connection.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return "unavailable", "unavailable", errors.New("bound background probe connection")
	}
	var childPID uint32
	if err := binary.Read(connection, binary.BigEndian, &childPID); err != nil || childPID == 0 {
		return "unavailable", "unavailable", errors.New("invalid background probe PID frame")
	}
	childASID, err := processASID(int(childPID))
	if err != nil || childASID != anchor.ASID {
		return "unavailable", "not_checked", fmt.Errorf("probe process audit session %q did not match Background %q", childASID, anchor.ASID)
	}
	domain = "Background"
	if expected == nil {
		return domain, "domain_only", nil
	}
	if len(expected) == 0 || len(expected) > secrets.MaxValueBytes {
		return domain, "not_checked", errors.New("background probe expected value outside bound")
	}
	if err := binary.Write(connection, binary.BigEndian, uint32(len(expected))); err != nil {
		return domain, "unavailable", errors.New("write background probe length")
	}
	if err := writeAll(connection, expected); err != nil {
		return domain, "unavailable", errors.New("write background probe expected bytes")
	}
	response := []byte{0}
	if _, err := io.ReadFull(connection, response); err != nil {
		return domain, "unavailable", errors.New("read background probe verdict")
	}
	switch response[0] {
	case 1:
		return domain, "exact_match", nil
	case 2:
		return domain, "different_bytes", nil
	default:
		return domain, "unavailable", nil
	}
}

func backgroundProbeChild(socketPath, account, service string) int {
	if socketPath == "" {
		return 1
	}
	connection, err := net.DialTimeout("unix", socketPath, 5*time.Second)
	if err != nil {
		return 1
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
	if err := binary.Write(connection, binary.BigEndian, uint32(os.Getpid())); err != nil {
		return 1
	}
	var expectedLength uint32
	if err := binary.Read(connection, binary.BigEndian, &expectedLength); err != nil {
		// Domain-only preflight deliberately closes without sending a value.
		return 0
	}
	if expectedLength == 0 || expectedLength > secrets.MaxValueBytes {
		return 1
	}
	expected := make([]byte, int(expectedLength))
	if _, err := io.ReadFull(connection, expected); err != nil {
		zero(expected)
		return 1
	}
	verdict := nativeReadback(expected, account, service)
	zero(expected)
	response := byte(3)
	if verdict == "exact_match" {
		response = 1
	} else if verdict == "different_bytes" {
		response = 2
	}
	if err := writeAll(connection, []byte{response}); err != nil {
		return 1
	}
	return 0
}

func writeAll(writer io.Writer, value []byte) error {
	for len(value) > 0 {
		written, err := writer.Write(value)
		if err != nil {
			return err
		}
		if written <= 0 {
			return io.ErrUnexpectedEOF
		}
		value = value[written:]
	}
	return nil
}

func backgroundProbePlist(label, executable, socketPath, account, service string) string {
	escape := func(value string) string {
		var encoded bytes.Buffer
		_ = xml.EscapeText(&encoded, []byte(value))
		return encoded.String()
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>--background-probe</string><string>--probe-socket</string><string>%s</string><string>--probe-account</string><string>%s</string><string>--probe-service</string><string>%s</string></array>
<key>RunAtLoad</key><true/>
<key>ProcessType</key><string>Background</string>
<key>LimitLoadToSessionType</key><string>Background</string>
<key>StandardOutPath</key><string>/dev/null</string>
<key>StandardErrorPath</key><string>/dev/null</string>
</dict></plist>
`, escape(label), escape(executable), escape(socketPath), escape(account), escape(service))
}

func backgroundDomainAnchor(uid string) (backgroundAnchor, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/bin/launchctl", "print", "user/"+uid)
	var output limitedBuffer
	command.Stdout = &output
	command.Stderr = io.Discard
	if err := command.Run(); err != nil || ctx.Err() != nil || output.overflow {
		return backgroundAnchor{}, errors.New("inspect Background launchd domain")
	}
	return parseBackgroundDomain(output.String())
}

func parseBackgroundDomain(output string) (backgroundAnchor, error) {
	if !backgroundPattern.MatchString(output) {
		return backgroundAnchor{}, errors.New("per-user launchd domain is not Background")
	}
	asid := asidPattern.FindStringSubmatch(output)
	if len(asid) != 2 {
		return backgroundAnchor{}, errors.New("Background launchd identity is incomplete")
	}
	return backgroundAnchor{ASID: asid[1]}, nil
}

func processASID(pid int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/bin/launchctl", "print", "pid/"+strconv.Itoa(pid))
	var output limitedBuffer
	command.Stdout = &output
	command.Stderr = io.Discard
	if err := command.Run(); err != nil || ctx.Err() != nil || output.overflow {
		return "", errors.New("inspect background probe audit session")
	}
	match := asidPattern.FindStringSubmatch(output.String())
	if len(match) != 2 {
		return "", errors.New("background probe audit session is missing")
	}
	return match[1], nil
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
