//go:build !darwin && !linux

package host

import "github.com/Git-on-my-level/hostctl/internal/contract"

// IdentitySource says why no host id exists on this platform.
func IdentitySource() string {
	return "host identity is implemented for macOS and Linux only"
}

func Identity() contract.Host { return contract.Host{ID: nil, Basis: "unknown"} }
