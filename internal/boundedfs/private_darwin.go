//go:build darwin

package boundedfs

import (
	"encoding/binary"
	"unsafe"

	"golang.org/x/sys/unix"
)

// attrCmnextPrivateSize is ATTR_CMNEXT_PRIVATESIZE from <sys/attr.h>: the
// bytes of a file that no clone shares. x/sys/unix does not export it.
const attrCmnextPrivateSize = 0x00000008

// PrivateSize asks the filesystem how many of path's bytes no other file
// shares. ok is false when the volume does not return the attribute (non-APFS),
// so callers can tell "not answered" from zero private bytes.
func PrivateSize(path string) (size int64, ok bool, err error) {
	attrs := unix.Attrlist{
		Bitmapcount: unix.ATTR_BIT_MAP_COUNT,
		Commonattr:  unix.ATTR_CMN_RETURNED_ATTRS,
		Forkattr:    attrCmnextPrivateSize,
	}
	// u_int32_t length, attribute_set_t (five u_int32_t), off_t.
	var buf [64]byte
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return 0, false, err
	}
	//lint:ignore SA1019 x/sys/unix exports no getattrlist wrapper on Darwin
	_, _, errno := unix.Syscall6(unix.SYS_GETATTRLIST,
		uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&attrs)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)),
		uintptr(unix.FSOPT_NOFOLLOW|unix.FSOPT_ATTR_CMN_EXTENDED), 0)
	if errno != 0 {
		return 0, false, errno
	}
	length := binary.LittleEndian.Uint32(buf[0:4])
	returnedFork := binary.LittleEndian.Uint32(buf[20:24])
	if returnedFork&attrCmnextPrivateSize == 0 {
		return 0, false, nil
	}
	if length < 32 {
		return 0, false, nil
	}
	value := int64(binary.LittleEndian.Uint64(buf[24:32]))
	if value < 0 {
		return 0, false, nil
	}
	return value, true, nil
}
