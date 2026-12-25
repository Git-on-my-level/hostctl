// Command linux-secret-fixture records a disposable headless secrets exercise.
//
// It generates values in memory, supplies them to hostctl only on stdin, checks
// captured command and journal bytes for either value, and removes only the
// exact fixture items it proved absent before the run.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/Git-on-my-level/hostctl/internal/secrets"
)

const maxOutputBytes = 1 << 20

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
	Adapter       string `json:"adapter"`
	Steps         []step `json:"steps"`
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

type doctorResult struct {
	References []struct {
		Name     string `json:"name"`
		State    string `json:"state"`
		Verified bool   `json:"verified"`
		Receipt  string `json:"receipt"`
	} `json:"references"`
}

func main() {
	hostctl := flag.String("hostctl", "", "hostctl binary path")
	config := flag.String("config", "", "complete fixture config root")
	fileRef := flag.String("file-ref", "", "owner-only file reference")
	sealedRef := flag.String("sealed-ref", "", "TPM2-only sealed reference")
	filePath := flag.String("file-path", "", "exact disposable file item path")
	sealedPath := flag.String("sealed-path", "", "exact disposable sealed item path")
	flag.Parse()

	out, err := exercise(*hostctl, *config, *fileRef, *sealedRef, *filePath, *sealedPath)
	encoded, marshalErr := json.Marshal(out)
	if marshalErr == nil {
		_, _ = os.Stdout.Write(append(encoded, '\n'))
	}
	if err != nil || marshalErr != nil {
		os.Exit(1)
	}
}

func exercise(hostctl, config, fileRef, sealedRef, filePath, sealedPath string) (report, error) {
	out := report{SchemaVersion: "1.0", Fixture: "linux-headless-m6", Adapter: "secrets/linux-file-sealed", Cleanup: "not_needed"}
	if runtime.GOOS != "linux" {
		return out, errors.New("Linux fixture runner requires Linux")
	}
	paths := []*string{&hostctl, &config, &filePath, &sealedPath}
	for _, path := range paths {
		absolute, err := filepath.Abs(*path)
		if err != nil || *path == "" {
			return out, errors.New("hostctl, config, and item paths are required")
		}
		*path = absolute
	}
	if fileRef == "" || sealedRef == "" || filePath == sealedPath || filepath.Dir(filePath) != filepath.Dir(sealedPath) {
		return out, errors.New("two distinct references in one fixture directory are required")
	}
	if err := ensureFixtureDirectory(filepath.Dir(filePath)); err != nil {
		return out, err
	}
	if err := preflightPaths(filePath, sealedPath); err != nil {
		out.Steps = append(out.Steps, step{Name: "preflight_absent", Result: "refused_existing_fixture"})
		return out, err
	}
	out.Steps = append(out.Steps, step{Name: "preflight_absent", Result: "passed"})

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
	sealed, err := randomValue()
	if err != nil {
		return out, err
	}
	defer zero(sealed)
	values := [][]byte{first, second, sealed}
	createdFile, createdSealed := false, false
	finish := func(runErr error) (report, error) {
		if createdFile {
			if err := removeExact(filePath); err != nil {
				out.Cleanup = "failed"
				if runErr == nil {
					runErr = err
				}
			}
		}
		if createdSealed {
			if err := removeExact(sealedPath); err != nil {
				out.Cleanup = "failed"
				if runErr == nil {
					runErr = err
				}
			}
		}
		if out.Cleanup != "failed" {
			if err := preflightPaths(filePath, sealedPath); err != nil {
				out.Cleanup = "unverified"
				if runErr == nil {
					runErr = err
				}
			} else {
				out.Cleanup = "deleted"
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

	create, err := runHostctl(hostctl, config, first, "secrets", "set", "--ref", fileRef, "--attended")
	createdFile = pathExists(filePath)
	if err != nil || leaked(create, values...) || !validSet(create, fileRef, false) || !secureFile(filePath) {
		out.LeakDetected = leaked(create, values...)
		return finish(errors.New("owner-only file create failed"))
	}
	out.Steps = append(out.Steps, step{Name: "file_create", Result: "roundtrip_verified"})

	refusal, _ := runHostctl(hostctl, config, second, "secrets", "set", "--ref", fileRef, "--attended")
	if leaked(refusal, values...) || refusal.ExitCode != 2 || firstCode(refusal.Envelope) != "secret_overwrite_required" {
		out.LeakDetected = leaked(refusal, values...)
		return finish(errors.New("file overwrite refusal did not match the contract"))
	}
	out.Steps = append(out.Steps, step{Name: "overwrite_without_gate", Result: "refused", Code: "secret_overwrite_required"})

	overwrite, err := runHostctl(hostctl, config, second, "secrets", "set", "--ref", fileRef, "--attended", "--overwrite")
	if err != nil || leaked(overwrite, values...) || !validSet(overwrite, fileRef, true) || !secureFile(filePath) {
		out.LeakDetected = leaked(overwrite, values...)
		return finish(errors.New("owner-only file overwrite failed"))
	}
	out.Steps = append(out.Steps, step{Name: "file_overwrite", Result: "roundtrip_verified"})

	doctor, _ := runHostctl(hostctl, config, nil, "secrets", "doctor")
	if leaked(doctor, values...) || !doctorVerified(doctor, fileRef) {
		out.LeakDetected = leaked(doctor, values...)
		return finish(errors.New("file receipt verification failed"))
	}
	out.Steps = append(out.Steps, step{Name: "file_receipt", Result: "verified_length_only"})

	sealedAttempt, sealedErr := runHostctl(hostctl, config, sealed, "secrets", "set", "--ref", sealedRef, "--attended")
	createdSealed = pathExists(sealedPath)
	if leaked(sealedAttempt, values...) {
		out.LeakDetected = true
		return finish(errors.New("sealed attempt leaked value bytes"))
	}
	if sealedErr == nil {
		if !validSet(sealedAttempt, sealedRef, false) || !secureFile(sealedPath) {
			return finish(errors.New("sealed create did not satisfy the write contract"))
		}
		out.Steps = append(out.Steps, step{Name: "hardware_sealed", Result: "roundtrip_verified"})
	} else if firstCode(sealedAttempt.Envelope) == "secret_requirement_unsatisfied" && !createdSealed {
		out.Steps = append(out.Steps, step{Name: "hardware_sealed", Result: "unavailable_fail_closed", Code: "secret_requirement_unsatisfied"})
	} else {
		return finish(errors.New("sealed authority neither succeeded nor failed closed"))
	}
	if stages, _ := filepath.Glob(filepath.Join(filepath.Dir(filePath), ".hostctl-secret-stage-*")); len(stages) != 0 {
		return finish(errors.New("staged secret artifact survived the fixture"))
	}
	return finish(nil)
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
	result := commandResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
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

func validSet(result commandResult, reference string, overwritten bool) bool {
	if result.ExitCode != 0 || !result.Envelope.OK {
		return false
	}
	var decoded setResult
	return json.Unmarshal(result.Envelope.Result, &decoded) == nil && decoded.Reference == reference && decoded.State == "stored" && decoded.Overwritten == overwritten && decoded.RoundtripVerified && decoded.Receipt == "length_only"
}

func doctorVerified(result commandResult, reference string) bool {
	var decoded doctorResult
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

func leaked(result commandResult, values ...[]byte) bool {
	for _, value := range values {
		if len(value) != 0 && (bytes.Contains(result.Stdout, value) || bytes.Contains(result.Stderr, value)) {
			return true
		}
	}
	return false
}

func journalLeak(values ...[]byte) bool {
	journal, err := secrets.DefaultJournal()
	if err != nil {
		return true
	}
	data, err := os.ReadFile(journal.Path)
	if err != nil {
		return true
	}
	defer zero(data)
	for _, value := range values {
		if len(value) != 0 && bytes.Contains(data, value) {
			return true
		}
	}
	return false
}

func ensureFixtureDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create fixture directory: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return errors.New("fixture directory is not owner-only")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return errors.New("fixture directory owner differs")
	}
	return nil
}

func preflightPaths(paths ...string) error {
	for _, path := range paths {
		if pathExists(path) {
			return fmt.Errorf("fixture item already exists: %s", filepath.Base(path))
		}
	}
	return nil
}

func secureFile(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func removeExact(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove exact fixture item: %w", err)
	}
	return nil
}

func zero(value []byte) {
	for index := range value {
		value[index] = 0
	}
}
