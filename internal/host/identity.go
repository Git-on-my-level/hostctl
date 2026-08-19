package host

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"hostctl/internal/contract"
)

var platformUUID = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([0-9A-Fa-f-]+)"`)

func Identity() contract.Host {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
	if err != nil {
		return contract.Host{ID: nil, Basis: "unknown"}
	}
	match := platformUUID.FindSubmatch(out)
	if len(match) != 2 {
		return contract.Host{ID: nil, Basis: "unknown"}
	}
	id := "darwin:" + strings.ToUpper(string(match[1]))
	evidence := "ioreg-IOPlatformUUID-v1"
	return contract.Host{ID: &id, Basis: "probe", Evidence: &evidence}
}
