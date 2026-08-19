//go:build !darwin

package darwinapfs

import "fmt"

func statfsRootDevice(string) (string, error) {
	return "", fmt.Errorf("root mount source lookup is unavailable on this operating system")
}
