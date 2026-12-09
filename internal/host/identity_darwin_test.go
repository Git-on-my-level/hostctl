//go:build darwin

package host

import (
	"context"
	"errors"
	"testing"
	"time"
)

const fixtureHostUUID = "ABFC1ACA-A76D-5562-9415-025BE5D9E2B9"

func TestIdentityPrefersInProcessHostUUID(t *testing.T) {
	called := false
	identity := identityWithProbes(func() (string, error) {
		return fixtureHostUUID, nil
	}, func(context.Context) ([]byte, error) {
		called = true
		return nil, errors.New("ioreg must not run")
	}, ioregProbeAttempts)
	if identity.ID == nil || *identity.ID != "darwin:"+fixtureHostUUID || identity.Evidence == nil || *identity.Evidence != "gethostuuid-v1" || called {
		t.Fatalf("identity=%+v ioreg_called=%v", identity, called)
	}
}

func TestIdentityRetriesIORegAfterTimeout(t *testing.T) {
	calls := 0
	identity := identityWithProbes(func() (string, error) {
		return "", errors.New("native probe unavailable")
	}, func(ctx context.Context) ([]byte, error) {
		calls++
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > ioregProbeTimeout {
			t.Fatalf("probe deadline=%v ok=%v", deadline, ok)
		}
		if calls < 3 {
			return nil, context.DeadlineExceeded
		}
		return []byte(`"IOPlatformUUID" = "` + fixtureHostUUID + `"`), nil
	}, ioregProbeAttempts)
	if calls != 3 || identity.ID == nil || *identity.ID != "darwin:"+fixtureHostUUID || identity.Evidence == nil || *identity.Evidence != "ioreg-IOPlatformUUID-v1" {
		t.Fatalf("calls=%d identity=%+v", calls, identity)
	}
}

func TestIdentityIORegRetryExhaustionFailsClosed(t *testing.T) {
	calls := 0
	identity := identityWithProbes(func() (string, error) {
		return "", errors.New("native probe unavailable")
	}, func(context.Context) ([]byte, error) {
		calls++
		return nil, context.DeadlineExceeded
	}, ioregProbeAttempts)
	if calls != ioregProbeAttempts || identity.ID != nil || identity.Basis != "unknown" || identity.Evidence != nil {
		t.Fatalf("calls=%d identity=%+v", calls, identity)
	}
}

func TestIdentityIORegMalformedOutputDoesNotInventIdentity(t *testing.T) {
	identity := identityWithProbes(func() (string, error) {
		return "", errors.New("native probe unavailable")
	}, func(context.Context) ([]byte, error) {
		return []byte("not a platform UUID"), nil
	}, ioregProbeAttempts)
	if identity.ID != nil || identity.Basis != "unknown" || identity.Evidence != nil {
		t.Fatalf("identity=%+v", identity)
	}
}
