//go:build darwin && cgo

package darwinkeychain

import (
	"crypto/rand"
	"path/filepath"
	"testing"
)

func TestDisposableKeychainCreateSetOverwriteAndDeleteWithoutUI(t *testing.T) {
	password := make([]byte, 48)
	value := make([]byte, 48)
	if _, err := rand.Read(password); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(value); err != nil {
		t.Fatal(err)
	}
	defer func() {
		for index := range password {
			password[index] = 0
		}
		for index := range value {
			value[index] = 0
		}
	}()
	path := filepath.Join(t.TempDir(), "fixture.keychain-db")
	keychain, err := CreateDisposableKeychain(path, password)
	if err != nil {
		t.Fatal(err)
	}
	if err := keychain.Set("fixture", "hostctl-disposable-test", value, false); err != nil {
		_ = keychain.Close()
		t.Fatal(err)
	}
	if err := keychain.Set("fixture", "hostctl-disposable-test", value, false); err == nil {
		_ = keychain.Close()
		t.Fatal("overwrite without approval succeeded")
	}
	if err := keychain.Set("fixture", "hostctl-disposable-test", value, true); err != nil {
		_ = keychain.Close()
		t.Fatal(err)
	}
	if err := keychain.Close(); err != nil {
		t.Fatal(err)
	}
}
