//go:build darwin && cgo

package darwinkeychain

import (
	"fmt"
	"os"
)

// DisposableKeychain is comparison infrastructure. Production adapters never
// select an alternate keychain; the explicit reference exists only so fixtures
// can exercise native ACL behavior without touching the login Keychain.
type DisposableKeychain struct {
	path      string
	reference *keychainHandle
	owned     bool
}

func CreateDisposableKeychain(path string, password []byte) (*DisposableKeychain, error) {
	if path == "" || len(password) == 0 {
		return nil, fmt.Errorf("disposable keychain requires a path and non-empty password")
	}
	reference, status := keychainCreate(path, password)
	if status != statusSuccess || reference == nil {
		return nil, fmt.Errorf("create disposable keychain failed with status %d", status)
	}
	return &DisposableKeychain{path: path, reference: reference, owned: true}, nil
}

func OpenDisposableKeychain(path string, password []byte) (*DisposableKeychain, error) {
	reference, status := keychainOpen(path)
	if status != statusSuccess || reference == nil {
		return nil, fmt.Errorf("open disposable keychain failed with status %d", status)
	}
	if status = keychainUnlock(reference, password); status != statusSuccess {
		keychainRelease(reference)
		return nil, fmt.Errorf("unlock disposable keychain failed with status %d", status)
	}
	return &DisposableKeychain{path: path, reference: reference}, nil
}

func (keychain *DisposableKeychain) Set(account, service string, value []byte, overwrite bool) error {
	if keychain == nil || keychain.reference == nil || account == "" || service == "" || len(value) == 0 {
		return fmt.Errorf("invalid disposable keychain set")
	}
	exists := keychainPresenceAt(keychain.reference, account, service) == statusSuccess
	if exists && !overwrite {
		return fmt.Errorf("disposable keychain overwrite requires explicit approval")
	}
	status := keychainSetAt(keychain.reference, account, service, value, exists)
	if status != statusSuccess {
		return fmt.Errorf("disposable keychain set failed with status %d", status)
	}
	return nil
}

func (keychain *DisposableKeychain) Close() error {
	if keychain == nil || keychain.reference == nil {
		return nil
	}
	reference := keychain.reference
	keychain.reference = nil
	var deleteErr error
	if keychain.owned {
		if status := keychainDelete(reference); status != statusSuccess {
			deleteErr = fmt.Errorf("delete disposable keychain failed with status %d", status)
		}
	}
	keychainRelease(reference)
	if keychain.owned {
		if _, err := os.Lstat(keychain.path); err == nil {
			return fmt.Errorf("disposable keychain remained after delete")
		} else if !os.IsNotExist(err) && deleteErr == nil {
			deleteErr = fmt.Errorf("inspect disposable keychain cleanup: %w", err)
		}
	}
	return deleteErr
}
