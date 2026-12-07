package boundedfs

import (
	"errors"

	"golang.org/x/sys/unix"
)

// Bind mounts can share st_dev with the parent. Compare the mount ID too.
func directoryMount(fd int, name string) (uint64, error) {
	var stat unix.Statx_t
	if err := unix.Statx(fd, name, unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, unix.STATX_MNT_ID, &stat); err != nil {
		return 0, err
	}
	if stat.Mask&unix.STATX_MNT_ID == 0 {
		return 0, unix.EOPNOTSUPP
	}
	return stat.Mnt_id, nil
}

func chmodRemovalDirectory(fd int) error {
	err := unix.Fchmodat(fd, "", 0700, unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.EOPNOTSUPP) {
		return unix.Fchmod(fd, 0700)
	}
	return err
}

func chmodRemovalEntry(parent int, name string, expected unix.Stat_t, mount uint64, mode uint32) error {
	fd, err := unix.Openat(parent, name, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if _, err := verifyRemovalDirectory(fd, expected, mount); err != nil {
		return err
	}
	return unix.Fchmodat(fd, "", mode, unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW)
}
