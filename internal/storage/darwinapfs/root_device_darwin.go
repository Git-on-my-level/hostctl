//go:build darwin

package darwinapfs

import (
	"fmt"
	"syscall"
)

func statfsRootDevice(path string) (string, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return "", err
	}
	device := make([]byte, 0, len(stat.Mntfromname))
	for _, character := range stat.Mntfromname {
		if character == 0 {
			break
		}
		device = append(device, byte(character))
	}
	if len(device) == 0 {
		return "", fmt.Errorf("statfs returned an empty mount source")
	}
	return string(device), nil
}

func snapshotMount(path string) (string, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return "", err
	}
	var name []byte
	for _, ch := range stat.Mntonname {
		if ch == 0 {
			break
		}
		name = append(name, byte(ch))
	}
	return string(name), nil
}
