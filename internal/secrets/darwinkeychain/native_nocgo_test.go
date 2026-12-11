//go:build !darwin || !cgo

package darwinkeychain

import (
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
)

func TestReducedBuildNeverAdvertisesNativeKeychain(t *testing.T) {
	if NativeAvailable {
		t.Fatal("non-native artifact advertises Security.framework")
	}
	now := time.Now()
	set := New().Capabilities(now)
	if err := contract.ValidateCapabilities(set, contract.SecretBaselines, now); err != nil {
		t.Fatal(err)
	}
	for name, c := range set {
		if c.Executable || c.Status != "unavailable" {
			t.Fatal(name, c)
		}
	}
}
