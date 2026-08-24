package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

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
	if !validSet(command, false) {
		t.Fatal("valid create was rejected")
	}
	result.RoundtripVerified = false
	encoded, _ = json.Marshal(result)
	command.Envelope.Result = encoded
	if validSet(command, false) {
		t.Fatal("unverified write was accepted")
	}
}
