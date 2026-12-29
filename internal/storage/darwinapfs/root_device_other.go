//go:build !darwin

package darwinapfs

import "fmt"

func statfsRootDevice(string) (string, error) {
	return "", fmt.Errorf("root mount source lookup is unavailable on this operating system")
}

func snapshotMount(string) (string, error) {
	return "", fmt.Errorf("Darwin filesystem snapshot unavailable")
}
