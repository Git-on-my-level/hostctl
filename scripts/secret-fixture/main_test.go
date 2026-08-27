package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClassifyReadbackComparesAndZeroesCapturedBytes(t *testing.T) {
	expected := []byte("fixture-value")
	output := append([]byte{}, expected...)
	output = append(output, '\n')
	if got := classifyReadback(expected, output); got != "exact_match" {
		t.Fatalf("classifyReadback=%q", got)
	}
	if !bytes.Equal(output, make([]byte, len(output))) {
		t.Fatal("captured authority output was not zeroed")
	}

	different := []byte("different\n")
	if got := classifyReadback(expected, different); got != "different_bytes" {
		t.Fatalf("different classifyReadback=%q", got)
	}
	if !bytes.Equal(different, make([]byte, len(different))) {
		t.Fatal("different captured authority output was not zeroed")
	}
}

func TestParseBackgroundDomainRequiresSessionAndASID(t *testing.T) {
	output := "user/501 = {\n\ttype = user\n\tsession = Background\n\tsecurity context = {\n\t\tuid = 501\n\t\tasid = 100047\n\t}\n}"
	anchor, err := parseBackgroundDomain(output)
	if err != nil {
		t.Fatal(err)
	}
	if anchor.ASID != "100047" {
		t.Fatalf("anchor=%+v", anchor)
	}
	for _, invalid := range []string{
		strings.Replace(output, "Background", "Aqua", 1),
		strings.Replace(output, "asid = 100047\n", "", 1),
	} {
		if _, err := parseBackgroundDomain(invalid); err == nil {
			t.Fatalf("accepted invalid domain output: %s", invalid)
		}
	}
}

func TestBackgroundProbePlistHasExactDisposableBoundary(t *testing.T) {
	plist := backgroundProbePlist("fixture.label", "/tmp/a&b/fixture", "/tmp/<socket>", "a&b", "service<one>")
	for _, expected := range []string{"fixture.label", "/tmp/a&amp;b/fixture", "/tmp/&lt;socket&gt;", "a&amp;b", "service&lt;one&gt;", "<string>--background-probe</string>", "<key>LimitLoadToSessionType</key><string>Background</string>", "<string>/dev/null</string>"} {
		if !strings.Contains(plist, expected) {
			t.Fatalf("plist missing %q: %s", expected, plist)
		}
	}
	if strings.Contains(plist, fixtureService) {
		t.Fatal("probe definition unexpectedly embeds the authority item")
	}
}

func TestLeakDetectionCoversBothOutputChannels(t *testing.T) {
	secret := []byte("planted-secret")
	for name, result := range map[string]commandResult{
		"stdout": {Stdout: []byte("prefix planted-secret suffix")},
		"stderr": {Stderr: []byte("prefix planted-secret suffix")},
	} {
		if !leaked(result, secret) {
			t.Fatalf("%s leak was not detected", name)
		}
	}
	if leaked(commandResult{Stdout: []byte("clean")}, secret) {
		t.Fatal("clean output reported a leak")
	}
}

func TestCompositeConfigCopiesOnlyPrescriptions(t *testing.T) {
	fixture := t.TempDir()
	if err := os.MkdirAll(filepath.Join(fixture, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	secretDocument := []byte(`{"schema_version":"test"}`)
	storageDocument := []byte(`{"storage":"test"}`)
	if err := os.WriteFile(filepath.Join(fixture, "secrets", "secrets.json"), secretDocument, 0o600); err != nil {
		t.Fatal(err)
	}
	storage := filepath.Join(t.TempDir(), "ephemeral.json")
	if err := os.WriteFile(storage, storageDocument, 0o600); err != nil {
		t.Fatal(err)
	}
	root, dispose, err := compositeConfig(fixture, storage)
	if err != nil {
		t.Fatal(err)
	}
	for path, expected := range map[string][]byte{
		filepath.Join(root, "secrets", "secrets.json"):   secretDocument,
		filepath.Join(root, "storage", "ephemeral.json"): storageDocument,
	} {
		actual, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(actual) != string(expected) {
			t.Fatalf("%s=%q, want %q", path, actual, expected)
		}
	}
	dispose()
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("temporary config still exists: %v", err)
	}
}

func TestSetValidationRequiresRoundtripAndReceipt(t *testing.T) {
	result := setResult{Reference: fixtureReference, State: "stored", RoundtripVerified: true, Receipt: "length_only"}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	command := commandResult{Envelope: commandEnvelope{OK: true, Result: encoded}}
	if !validSet(command, fixtureReference, false) {
		t.Fatal("valid create was rejected")
	}
	result.RoundtripVerified = false
	encoded, _ = json.Marshal(result)
	command.Envelope.Result = encoded
	if validSet(command, fixtureReference, false) {
		t.Fatal("unverified write was accepted")
	}
}
