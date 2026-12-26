//go:build darwin

package host

import (
	"context"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/contract"
)

const (
	hostUUIDTimeout    = 10 * time.Second
	ioregProbeTimeout  = 10 * time.Second
	ioregProbeAttempts = 3
)

var platformUUID = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([0-9A-Fa-f-]+)"`)

type hostUUIDProbe func() (string, error)
type ioregRunner func(context.Context) ([]byte, error)

// IdentitySource says where this platform reads the host id from, for a
// refusal that has to tell an operator why the id is unavailable.
func IdentitySource() string {
	return "on macOS the id is the platform UUID, read with gethostuuid and then with ioreg"
}

func Identity() contract.Host {
	return identityWithProbes(nativeHostUUID, runIOReg, ioregProbeAttempts)
}

func identityWithProbes(native hostUUIDProbe, run ioregRunner, attempts int) contract.Host {
	if value, err := native(); err == nil {
		id := "darwin:" + value
		evidence := "gethostuuid-v1"
		return contract.Host{ID: &id, Basis: "probe", Evidence: &evidence}
	}
	for attempt := 0; attempt < attempts; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), ioregProbeTimeout)
		out, err := run(ctx)
		cancel()
		if err != nil {
			continue
		}
		match := platformUUID.FindSubmatch(out)
		if len(match) != 2 {
			return contract.Host{ID: nil, Basis: "unknown"}
		}
		id := "darwin:" + strings.ToUpper(string(match[1]))
		evidence := "ioreg-IOPlatformUUID-v1"
		return contract.Host{ID: &id, Basis: "probe", Evidence: &evidence}
	}
	return contract.Host{ID: nil, Basis: "unknown"}
}

func nativeHostUUID() (string, error) {
	var uuid [16]byte
	timeout := syscall.NsecToTimespec(hostUUIDTimeout.Nanoseconds())
	_, _, errno := syscall.Syscall(syscall.SYS_GETHOSTUUID, uintptr(unsafe.Pointer(&uuid[0])), uintptr(unsafe.Pointer(&timeout)), 0)
	if errno != 0 {
		return "", errno
	}
	encoded := hex.EncodeToString(uuid[:])
	return strings.ToUpper(fmt.Sprintf("%s-%s-%s-%s-%s", encoded[:8], encoded[8:12], encoded[12:16], encoded[16:20], encoded[20:])), nil
}

func runIOReg(ctx context.Context) ([]byte, error) {
	return boundedexec.Run(ctx, "", nil, ioregProbeTimeout, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice")
}
