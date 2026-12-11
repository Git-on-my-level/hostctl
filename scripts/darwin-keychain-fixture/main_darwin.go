//go:build darwin && cgo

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
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/secrets"
	"github.com/Git-on-my-level/hostctl/internal/secrets/darwinkeychain"
)

const (
	account = "hostctl-fixture"
	service = "dev.hostctl.disposable-keychain-fixture"
)

var (
	asidPattern       = regexp.MustCompile(`(?m)^\s*asid = ([0-9]+)$`)
	backgroundPattern = regexp.MustCompile(`(?m)^\s*session = Background$`)
)

type report struct {
	SchemaVersion    string   `json:"schema_version"`
	Backing          string   `json:"backing"`
	Promptless       bool     `json:"promptless"`
	Steps            []string `json:"steps"`
	ConsumerDomain   string   `json:"consumer_domain"`
	AuthorityRead    string   `json:"authority_readback"`
	SearchListStable bool     `json:"search_list_unchanged"`
	SupervisorClean  bool     `json:"supervisor_unit_removed"`
	LeakDetected     bool     `json:"leak_detected"`
	Cleanup          string   `json:"cleanup"`
	Failure          string   `json:"failure,omitempty"`
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--child" {
		os.Exit(child(os.Args[2:]))
	}
	out, err := exercise()
	if err != nil {
		out.Failure = err.Error()
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
	if err != nil {
		os.Exit(1)
	}
}

func exercise() (out report, runErr error) {
	out = report{SchemaVersion: "1.0", Backing: "disposable_keychain", Promptless: true, ConsumerDomain: "unavailable", AuthorityRead: "not_checked", Cleanup: "not_needed"}
	searchListBefore, err := boundedCommand("/usr/bin/security", "list-keychains", "-d", "user")
	if err != nil {
		return out, errors.New("snapshot user keychain search list")
	}
	root, err := os.MkdirTemp("", "hostctl-disposable-keychain-")
	if err != nil {
		return out, errors.New("create fixture directory")
	}
	defer os.RemoveAll(root)
	if err := os.Chmod(root, 0o700); err != nil {
		return out, errors.New("protect fixture directory")
	}
	password, err := randomText(48)
	if err != nil {
		return out, err
	}
	defer zero(password)
	first, err := randomText(48)
	if err != nil {
		return out, err
	}
	defer zero(first)
	second, err := randomText(48)
	if err != nil {
		return out, err
	}
	defer zero(second)
	keychainPath := filepath.Join(root, "fixture.keychain-db")
	keychain, err := darwinkeychain.CreateDisposableKeychain(keychainPath, password)
	if err != nil {
		return out, errors.New("create disposable keychain")
	}
	defer func() {
		if closeErr := keychain.Close(); closeErr != nil {
			out.Cleanup = "failed"
			if runErr == nil {
				runErr = closeErr
			}
		} else {
			out.Cleanup = "deleted"
		}
		searchListAfter, searchErr := boundedCommand("/usr/bin/security", "list-keychains", "-d", "user")
		out.SearchListStable = searchErr == nil && bytes.Equal(searchListBefore, searchListAfter)
		if !out.SearchListStable && runErr == nil {
			runErr = errors.New("disposable keychain changed the user search list")
		}
	}()
	out.Steps = append(out.Steps, "keychain_created")
	if err := keychain.Set(account, service, first, false); err != nil {
		return out, errors.New("disposable create failed")
	}
	out.Steps = append(out.Steps, "item_created")
	if err := keychain.Set(account, service, second, false); err == nil {
		return out, errors.New("overwrite without gate succeeded")
	}
	out.Steps = append(out.Steps, "overwrite_refused")
	if err := keychain.Set(account, service, second, true); err != nil {
		return out, errors.New("attended-equivalent overwrite failed")
	}
	out.Steps = append(out.Steps, "item_overwritten")
	out.ConsumerDomain, out.AuthorityRead, out.SupervisorClean, err = backgroundReadback(keychainPath, password, second)
	if err != nil {
		return out, err
	}
	out.Steps = append(out.Steps, "background_exact_read")
	encoded, err := json.Marshal(out)
	if err != nil {
		return out, errors.New("encode leak check")
	}
	out.LeakDetected = bytes.Contains(encoded, password) || bytes.Contains(encoded, first) || bytes.Contains(encoded, second)
	zero(encoded)
	if out.LeakDetected {
		return out, errors.New("fixture value reached the typed report")
	}
	return out, nil
}

func backgroundReadback(keychainPath string, password, expected []byte) (domain, verdict string, supervisorClean bool, runErr error) {
	current, err := user.Current()
	if err != nil || current.Uid == "" {
		return "unavailable", "not_checked", false, errors.New("current account unavailable")
	}
	executable, err := os.Executable()
	if err != nil {
		return "unavailable", "not_checked", false, errors.New("fixture executable unavailable")
	}
	root, err := os.MkdirTemp("", "hostctl-disposable-background-")
	if err != nil {
		return "unavailable", "not_checked", false, errors.New("create Background fixture directory")
	}
	defer os.RemoveAll(root)
	socketPath := filepath.Join(root, "probe.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return "unavailable", "not_checked", false, errors.New("listen for Background fixture")
	}
	defer listener.Close()
	if err := os.Chmod(socketPath, 0o600); err != nil {
		return "unavailable", "not_checked", false, errors.New("protect Background fixture socket")
	}
	anchor, err := backgroundAnchor(current.Uid)
	if err != nil {
		return "unavailable", "not_checked", false, err
	}
	label := fmt.Sprintf("dev.hostctl.disposable-keychain.%d", os.Getpid())
	plistPath := filepath.Join(root, "probe.plist")
	if err := os.WriteFile(plistPath, []byte(plist(label, executable, socketPath, keychainPath)), 0o600); err != nil {
		return "unavailable", "not_checked", false, errors.New("write Background fixture definition")
	}
	load := exec.Command("/bin/launchctl", "load", "-S", "Background", plistPath)
	load.Stdout, load.Stderr = io.Discard, io.Discard
	if err := load.Run(); err != nil {
		return "unavailable", "not_checked", false, errors.New("load Background fixture")
	}
	defer func() {
		unload := exec.Command("/bin/launchctl", "unload", "-S", "Background", plistPath)
		unload.Stdout, unload.Stderr = io.Discard, io.Discard
		unloadErr := unload.Run()
		probe := exec.Command("/bin/launchctl", "print", "user/"+current.Uid+"/"+label)
		probe.Stdout, probe.Stderr = io.Discard, io.Discard
		probeErr := probe.Run()
		supervisorClean = unloadErr == nil && probeErr != nil
		if !supervisorClean && runErr == nil {
			runErr = errors.New("disposable Background fixture remained loaded")
		}
	}()
	unixListener, ok := listener.(*net.UnixListener)
	if !ok {
		return "unavailable", "not_checked", false, errors.New("Background listener type unavailable")
	}
	_ = unixListener.SetDeadline(time.Now().Add(10 * time.Second))
	connection, err := listener.Accept()
	if err != nil {
		return "unavailable", "not_checked", false, errors.New("accept Background fixture")
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
	var pid uint32
	if err := binary.Read(connection, binary.BigEndian, &pid); err != nil || pid == 0 {
		return "unavailable", "not_checked", false, errors.New("invalid Background PID")
	}
	asid, err := processASID(int(pid))
	if err != nil || asid != anchor {
		return "unavailable", "not_checked", false, errors.New("Background audit session mismatch")
	}
	if err := sendFrame(connection, password); err != nil {
		return "Background", "not_checked", false, errors.New("send temporary keychain password")
	}
	if err := sendFrame(connection, expected); err != nil {
		return "Background", "not_checked", false, errors.New("send expected bytes")
	}
	response := []byte{0}
	if _, err := io.ReadFull(connection, response); err != nil {
		return "Background", "unavailable", false, errors.New("read Background verdict")
	}
	if response[0] != 1 {
		return "Background", "unavailable", false, errors.New("Background authority read did not match")
	}
	return "Background", "exact_match", false, nil
}

func child(args []string) int {
	if len(args) != 2 {
		return 2
	}
	connection, err := net.DialTimeout("unix", args[0], 5*time.Second)
	if err != nil {
		return 1
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
	if err := binary.Write(connection, binary.BigEndian, uint32(os.Getpid())); err != nil {
		return 1
	}
	password, err := receiveFrame(connection)
	if err != nil {
		return 1
	}
	defer zero(password)
	expected, err := receiveFrame(connection)
	if err != nil {
		return 1
	}
	defer zero(expected)
	keychain, err := darwinkeychain.OpenDisposableKeychain(args[1], password)
	if err != nil {
		_, _ = connection.Write([]byte{3})
		return 1
	}
	defer keychain.Close()
	current, err := user.Current()
	if err != nil {
		_, _ = connection.Write([]byte{3})
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-a", account, "-s", service, "-w", args[1])
	command.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + current.HomeDir}
	command.Stderr = io.Discard
	var output bytes.Buffer
	command.Stdout = &output
	if err := command.Run(); err != nil || output.Len() > secrets.MaxValueBytes+1 {
		zero(output.Bytes())
		_, _ = connection.Write([]byte{3})
		return 1
	}
	actual := output.Bytes()
	if len(actual) > 0 && actual[len(actual)-1] == '\n' {
		actual = actual[:len(actual)-1]
	}
	matched := bytes.Equal(actual, expected)
	zero(output.Bytes())
	if matched {
		_, _ = connection.Write([]byte{1})
		return 0
	}
	_, _ = connection.Write([]byte{2})
	return 1
}

func randomText(size int) ([]byte, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return nil, errors.New("generate fixture bytes")
	}
	encoded := make([]byte, base64.RawURLEncoding.EncodedLen(len(raw)))
	base64.RawURLEncoding.Encode(encoded, raw)
	zero(raw)
	return encoded, nil
}

func zero(value []byte) {
	for index := range value {
		value[index] = 0
	}
}

func sendFrame(writer io.Writer, value []byte) error {
	if len(value) == 0 || len(value) > secrets.MaxValueBytes {
		return errors.New("frame outside bound")
	}
	if err := binary.Write(writer, binary.BigEndian, uint32(len(value))); err != nil {
		return err
	}
	for len(value) > 0 {
		written, err := writer.Write(value)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		value = value[written:]
	}
	return nil
}

func receiveFrame(reader io.Reader) ([]byte, error) {
	var length uint32
	if err := binary.Read(reader, binary.BigEndian, &length); err != nil || length == 0 || length > secrets.MaxValueBytes {
		return nil, errors.New("invalid frame")
	}
	value := make([]byte, length)
	if _, err := io.ReadFull(reader, value); err != nil {
		zero(value)
		return nil, err
	}
	return value, nil
}

func backgroundAnchor(uid string) (string, error) {
	output, err := boundedCommand("/bin/launchctl", "print", "user/"+uid)
	if err != nil || !backgroundPattern.Match(output) {
		return "", errors.New("Background domain unavailable")
	}
	match := asidPattern.FindStringSubmatch(string(output))
	if len(match) != 2 {
		return "", errors.New("Background audit session unavailable")
	}
	return match[1], nil
}

func processASID(pid int) (string, error) {
	output, err := boundedCommand("/bin/launchctl", "print", "pid/"+strconv.Itoa(pid))
	if err != nil {
		return "", err
	}
	match := asidPattern.FindStringSubmatch(string(output))
	if len(match) != 2 {
		return "", errors.New("process audit session unavailable")
	}
	return match[1], nil
}

func boundedCommand(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, name, args...)
	command.Stderr = io.Discard
	output, err := command.Output()
	if err != nil || ctx.Err() != nil || len(output) > 1<<20 {
		return nil, errors.New("bounded command failed")
	}
	return output, nil
}

func plist(label, executable, socketPath, keychainPath string) string {
	escape := func(value string) string {
		var output bytes.Buffer
		_ = xml.EscapeText(&output, []byte(value))
		return output.String()
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>--child</string><string>%s</string><string>%s</string></array>
<key>RunAtLoad</key><true/><key>ProcessType</key><string>Background</string>
<key>LimitLoadToSessionType</key><string>Background</string>
<key>StandardOutPath</key><string>/dev/null</string><key>StandardErrorPath</key><string>/dev/null</string>
</dict></plist>
`, escape(label), escape(executable), escape(socketPath), escape(keychainPath))
}
