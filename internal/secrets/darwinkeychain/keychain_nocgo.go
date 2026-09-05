//go:build !darwin || !cgo

package darwinkeychain

import "errors"

// NativeAvailable reports the compiled Security.framework implementation.
const NativeAvailable = false

func keychainPresence(string, string) int          { return statusInteractionNotAllowed }
func keychainSet(string, string, []byte, bool) int { return statusInteractionNotAllowed }
func securitySession() (bool, bool, error) {
	return false, false, errors.New("Security.framework adapter unavailable")
}
