//go:build darwin

package darwinkeychain

import (
	"bytes"
	"errors"
	"sync"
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

func TestBoundedOutputAllowsExactMaxWithTrailingNewlineAndIsRaceFree(t *testing.T) {
	canceled := false
	w := &boundedOutput{limit: secrets.MaxValueBytes + 1, cancel: func() { canceled = true }}
	exact := bytes.Repeat([]byte("a"), secrets.MaxValueBytes)
	if _, err := w.Write(exact); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	data, overflow := w.snapshot()
	if overflow || canceled || len(data) != secrets.MaxValueBytes+1 {
		t.Fatalf("exact max+LF triggered overflow=%t canceled=%t len=%d", overflow, canceled, len(data))
	}
	// One more byte crosses the limit and cancels.
	if _, err := w.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, overflow := w.snapshot(); !overflow || !canceled {
		t.Fatalf("oversize write did not trigger overflow=%t canceled=%t", overflow, canceled)
	}

	// Concurrent Write / snapshot / zero must remain race-free.
	conc := &boundedOutput{limit: 64}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_, _ = conc.Write([]byte("abcd"))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_, _ = conc.snapshot()
		}
	}()
	wg.Wait()
	conc.zero()
	if got, _ := conc.snapshot(); len(got) != 0 {
		t.Fatalf("zero did not clear boundedOutput: len=%d", len(got))
	}
}
