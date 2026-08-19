//go:build !darwin && !linux

package host

import "hostctl/internal/contract"

func Identity() contract.Host { return contract.Host{ID: nil, Basis: "unknown"} }
