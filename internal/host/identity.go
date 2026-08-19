package host

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	platformUUID = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([0-9A-Fa-f-]+)"`)
	machineID    = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
)

func parseMachineID(data []byte) (string, error) {
	value := strings.TrimSpace(string(data))
	if !machineID.MatchString(value) || strings.EqualFold(value, "uninitialized") {
		return "", fmt.Errorf("machine-id is not exactly 32 hexadecimal characters")
	}
	return strings.ToLower(value), nil
}
