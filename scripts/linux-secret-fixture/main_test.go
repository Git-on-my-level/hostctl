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
}

func TestSetValidationRequiresRoundtripAndReceipt(t *testing.T) {
	result := setResult{Reference: "fixture", State: "stored", RoundtripVerified: true, Receipt: "length_only"}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	command := commandResult{Envelope: commandEnvelope{OK: true, Result: encoded}}
	if !validSet(command, "fixture", false) {
		t.Fatal("valid create was rejected")
	}
	result.RoundtripVerified = false
	encoded, _ = json.Marshal(result)
	command.Envelope.Result = encoded
	if validSet(command, "fixture", false) {
		t.Fatal("unverified write was accepted")
	}
}

func TestPreflightRefusesEitherExistingItem(t *testing.T) {
	dir := t.TempDir()
	one := filepath.Join(dir, "one")
	two := filepath.Join(dir, "two")
	if err := os.WriteFile(two, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := preflightPaths(one, two); err == nil {
		t.Fatal("existing second fixture item was accepted")
	}
}
