package darwinstore

import (
	"bytes"
	"errors"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
	"github.com/Git-on-my-level/hostctl/internal/secrets/linuxstore"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type lockedKeychain struct{ secrets.Adapter }

func (lockedKeychain) Capabilities(now time.Time) contract.CapabilitySet {
	set := linuxstore.NewFileStore().Capabilities(now)
	for k, c := range set {
		c.Status = "unavailable"
		c.Executable = false
		c.ProbeState = "failed"
		set[k] = c
	}
	return set
}
func (lockedKeychain) Get(secretconfig.Reference) (*secrets.Value, error) {
	return nil, secrets.ErrInteractionDenied
}
func (lockedKeychain) Set(secretconfig.Reference, *secrets.Value, bool) error {
	return secrets.ErrInteractionDenied
}

func TestHeadlessFileDoesNotAuthorizeKeychainOrSealed(t *testing.T) {
	a := New()
	a.Keychain = lockedKeychain{}
	now := time.Now()
	file := secretconfig.Reference{Name: "fixture", Backing: "file", Item: secretconfig.Item{Path: filepath.Join(t.TempDir(), "value")}}
	if err := os.Chmod(filepath.Dir(file.Item.Path), 0700); err != nil {
		t.Fatal(err)
	}
	value := secrets.NewValue([]byte("synthetic-headless-fixture"))
	defer value.Destroy()
	if err := a.Set(file, value, false); err != nil {
		t.Fatal(err)
	}
	got, err := a.Get(file)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Destroy()
	if !bytes.Equal(got.Bytes(), value.Bytes()) {
		t.Fatal("readback mismatch")
	}
	if err := a.Set(file, value, false); !errors.Is(err, secrets.ErrOverwriteRequired) {
		t.Fatal("overwrite gate lost")
	}
	if !secrets.CapabilitiesFor(a, file, now)["secret_get"].Executable {
		t.Fatal("file unavailable")
	}
	keychain := secretconfig.Reference{Backing: "os_keychain"}
	if secrets.CapabilitiesFor(a, keychain, now)["secret_get"].Executable {
		t.Fatal("file availability leaked into keychain")
	}
	if err := a.Set(keychain, value, false); !errors.Is(err, secrets.ErrInteractionDenied) {
		t.Fatal("keychain session gate lost")
	}
	sealed := file
	sealed.Backing = "hardware_sealed"
	if _, err := a.Get(sealed); !errors.Is(err, secrets.ErrBackingUnsupported) {
		t.Fatal("Darwin attempted sealed backing")
	}
	if err := a.Set(sealed, value, false); !errors.Is(err, secrets.ErrBackingUnsupported) {
		t.Fatal("Darwin attempted sealed write")
	}
	if err := contract.ValidateCapabilities(a.Capabilities(now), contract.SecretBaselines, now); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file.Item.Path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Get(file); !errors.Is(err, secrets.ErrInsecureStore) {
		t.Fatal("insecure file accepted")
	}
}
