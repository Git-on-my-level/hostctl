//go:build linux

package host

import (
	"os"

	"hostctl/internal/contract"
)

func Identity() contract.Host {
	data, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return contract.Host{ID: nil, Basis: "unknown"}
	}
	value, err := parseMachineID(data)
	if err != nil {
		return contract.Host{ID: nil, Basis: "unknown"}
	}
	id := "linux:" + value
	evidence := "etc-machine-id-v1"
	return contract.Host{ID: &id, Basis: "probe", Evidence: &evidence}
}
