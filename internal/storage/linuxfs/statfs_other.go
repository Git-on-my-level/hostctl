//go:build !linux

package linuxfs

import "fmt"

func statFilesystem(string) (FSStat, error) {
	return FSStat{}, fmt.Errorf("Linux statfs probe is unavailable on this operating system")
}
