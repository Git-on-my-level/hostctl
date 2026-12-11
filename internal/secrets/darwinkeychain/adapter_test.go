//go:build darwin

package darwinkeychain

import (
	"errors"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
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

func TestExistingItemAssuranceDoesNotClaimUnverifiedACL(t *testing.T) {
	ref := secretconfig.Reference{Name: "existing", Backing: "os_keychain", Item: secretconfig.Item{Account: "current_user", Service: "example"}}
	observed := New().Assurance(ref)["access_control"]
	if observed.Basis != "unknown" {
		t.Fatalf("observed access-control basis=%q want unknown", observed.Basis)
	}
	postWrite := New().WriteAssurance(ref)["access_control"]
	if postWrite.Basis != "implementation" || postWrite.Value != "any_same_user_process" {
		t.Fatalf("post-write access control=%+v", postWrite)
	}
}
