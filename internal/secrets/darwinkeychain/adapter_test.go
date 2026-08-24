//go:build darwin

package darwinkeychain

import (
	"errors"
	"testing"

	"hostctl/internal/secrets"
	secretconfig "hostctl/internal/secrets/config"
)

func TestNonAquaWriteFailsBeforeKeychainAccess(t *testing.T) {
	original := sessionProbe
	sessionProbe = func() (bool, bool, error) { return false, true, nil }
	t.Cleanup(func() { sessionProbe = original })
	ref := secretconfig.Reference{Name: "never-written", Backing: "os_keychain", Item: secretconfig.Item{Account: "nobody", Service: "hostctl-test-never-written"}}
	value := secrets.NewValue([]byte("must-not-be-written"))
	defer value.Destroy()
	if err := New().Set(ref, value, false); !errors.Is(err, secrets.ErrInteractionDenied) {
		t.Fatalf("Set error=%v", err)
	}
}

func TestSetRejectsValuesTheVerifiedTransportCannotRoundTrip(t *testing.T) {
	ref := secretconfig.Reference{Name: "never-written", Backing: "os_keychain", Item: secretconfig.Item{Account: "nobody", Service: "hostctl-test-never-written"}}
	for _, raw := range [][]byte{[]byte("line\nbreak"), {0xff}} {
		value := secrets.NewValue(raw)
		err := New().Set(ref, value, false)
		value.Destroy()
		if err == nil {
			t.Fatalf("Set accepted unsupported value encoding %x", raw)
		}
	}
}
