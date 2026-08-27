//go:build !darwin || !cgo

package main

import (
	"encoding/json"
	"os"
)

func main() {
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"schema_version": "1.0", "backing": "disposable_keychain", "promptless": true, "failure": "Darwin with cgo is required"})
	os.Exit(1)
}
