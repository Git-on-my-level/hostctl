//go:build linux

package host

import (
	"os"

	"github.com/Git-on-my-level/hostctl/internal/contract"
)

// IdentitySource says where this platform reads the host id from, for a
// refusal that has to tell an operator why the id is unavailable. A container
// image commonly ships without the file.
func IdentitySource() string {
	return "on Linux the id is read from /etc/machine-id, which must hold exactly 32 hexadecimal characters"
}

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
