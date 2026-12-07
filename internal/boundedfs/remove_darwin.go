package boundedfs

import "golang.org/x/sys/unix"

// The Darwin device check already distinguishes mounted filesystems.
func directoryMount(_ int, _ string) (uint64, error) { return 0, nil }

func chmodRemovalDirectory(fd int) error {
	err := unix.Fchmodat(fd, ".", 0700, unix.AT_SYMLINK_NOFOLLOW)
	if permissionError(err) {
		// The directory can lack search permission even though the fd is open.
		return unix.Fchmod(fd, 0700)
	}
	return err
}

func chmodRemovalEntry(parent int, name string, expected unix.Stat_t, _ uint64, mode uint32) error {
	var stat unix.Stat_t
	if err := unix.Fstatat(parent, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if !sameEntry(expected, stat) || expected.Uid != stat.Uid {
		return unix.ESTALE
	}
	return chmodDirectoryAt(parent, name, mode)
}

func chmodDirectoryAt(parent int, name string, mode uint32) error {
	// <sys/fcntl.h> defines AT_SYMLINK_NOFOLLOW_ANY. A trailing slash
	// requires a directory, while this flag also rejects a symlink in
	// that position. A swapped regular hard link cannot be chmodded.
	const atSymlinkNoFollowAny = 0x0800
	return unix.Fchmodat(parent, name+"/", mode, unix.AT_SYMLINK_NOFOLLOW|atSymlinkNoFollowAny)
}
