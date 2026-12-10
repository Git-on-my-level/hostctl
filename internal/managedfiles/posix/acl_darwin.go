//go:build darwin

package posix

import (
	"bytes"
	"encoding/binary"
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ACL inspection on Darwin reads ATTR_CMN_EXTENDED_SECURITY, the kernel's
// kauth_filesec for the object, through getattrlist without following a
// final-component symlink. It needs no cgo and no privilege beyond search
// access to the parent. Mode bits do not bound Darwin ACLs, so an allow entry
// can grant write to a principal the owner and mode never show.
const aclInspection = "darwin_getattrlist_extended_security_nofollow"

const (
	attrCmnExtendedSecurity = 0x00400000 // sys/attr.h
	fsoptNoFollow           = 0x00000001 // sys/attr.h
	attrBitMapCount         = 5          // ATTR_BIT_MAP_COUNT
	kauthFilesecMagic       = 0x012cc16d // sys/kauth.h
	kauthFilesecNoACL       = 0xffffffff
	kauthACLMaxEntries      = 128
	kauthACEKindMask        = 0xf
	kauthACEPermit          = 1
	// Write-class rights from sys/kauth.h: WRITE_DATA/ADD_FILE, DELETE,
	// APPEND_DATA/ADD_SUBDIRECTORY, DELETE_CHILD, WRITE_ATTRIBUTES,
	// WRITE_EXTATTRIBUTES, WRITE_SECURITY, TAKE_OWNERSHIP, GENERIC_ALL and
	// GENERIC_WRITE. Any of them lets the grantee replace, rewrite, re-permission
	// or remove the object or, on a directory, its entries.
	unsafeRights       = 1<<2 | 1<<4 | 1<<5 | 1<<6 | 1<<8 | 1<<10 | 1<<12 | 1<<13 | 1<<21 | 1<<23
	filesecHeaderBytes = 4 + 16 + 16 + 8
	aceBytes           = 16 + 4 + 4
)

// rootUserGUID is the directory-services GUID of uid 0 (dsmemberutil getuuid
// -u 0). It is the only principal exempt from the write-grant check: wheel and
// admin are groups whose membership hostctl does not resolve, so a grant to
// either is unsafe.
var rootUserGUID = [16]byte{0xff, 0xff, 0xee, 0xee, 0xdd, 0xdd, 0xcc, 0xcc, 0xbb, 0xbb, 0xaa, 0xaa, 0, 0, 0, 0}

type attrList struct {
	bitmapCount uint16
	reserved    uint16
	commonAttr  uint32
	volAttr     uint32
	dirAttr     uint32
	fileAttr    uint32
	forkAttr    uint32
}

// aclFd classifies the ACL of an open directory.
func aclFd(fd int) (string, error) {
	list := attrList{bitmapCount: attrBitMapCount, commonAttr: attrCmnExtendedSecurity}
	buffer := make([]byte, 4096)
	//lint:ignore SA1019 x/sys/unix exports no fgetattrlist wrapper on Darwin
	_, _, errno := syscall.Syscall6(unix.SYS_FGETATTRLIST, uintptr(fd), uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), 0, 0)
	if errno != 0 {
		return "", errno
	}
	return classifyExtendedSecurity(buffer)
}

// aclAt classifies the ACL of name relative to an open directory, without
// following a final-component symlink and without opening the object.
func aclAt(dirFD int, name string) (string, error) {
	path, err := unix.BytePtrFromString(name)
	if err != nil {
		return "", err
	}
	list := attrList{bitmapCount: attrBitMapCount, commonAttr: attrCmnExtendedSecurity}
	buffer := make([]byte, 4096)
	//lint:ignore SA1019 x/sys/unix exports no getattrlistat wrapper on Darwin
	_, _, errno := syscall.Syscall6(unix.SYS_GETATTRLISTAT, uintptr(dirFD), uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), fsoptNoFollow)
	if errno != 0 {
		return "", errno
	}
	return classifyExtendedSecurity(buffer)
}

var errMalformedFilesec = errors.New("malformed extended security attribute")

// classifyExtendedSecurity decodes a getattrlist reply carrying one
// attrreference_t to a kauth_filesec in host byte order. No attribute, or an
// ACL marked absent, is "none"; any allow entry granting write-class rights to
// a principal other than the root user is "unsafe_grant". A reply that does
// not decode exactly is an error, never "none".
func classifyExtendedSecurity(buffer []byte) (string, error) {
	order := binary.LittleEndian
	if !isLittleEndian() {
		return "", errMalformedFilesec
	}
	if len(buffer) < 12 {
		return "", errMalformedFilesec
	}
	total := order.Uint32(buffer[0:4])
	if total < 12 || int(total) > len(buffer) {
		return "", errMalformedFilesec
	}
	offset := int32(order.Uint32(buffer[4:8]))
	length := order.Uint32(buffer[8:12])
	if length == 0 {
		return "none", nil
	}
	start := 4 + int(offset)
	if offset < 0 || start < 12 || start+int(length) > int(total) || length < filesecHeaderBytes {
		return "", errMalformedFilesec
	}
	filesec := buffer[start : start+int(length)]
	if order.Uint32(filesec[0:4]) != kauthFilesecMagic {
		return "", errMalformedFilesec
	}
	count := order.Uint32(filesec[36:40])
	if count == kauthFilesecNoACL || count == 0 {
		return "none", nil
	}
	if count > kauthACLMaxEntries || filesecHeaderBytes+int(count)*aceBytes > len(filesec) {
		return "", errMalformedFilesec
	}
	for i := 0; i < int(count); i++ {
		entry := filesec[filesecHeaderBytes+i*aceBytes : filesecHeaderBytes+(i+1)*aceBytes]
		flags := order.Uint32(entry[16:20])
		rights := order.Uint32(entry[20:24])
		if flags&kauthACEKindMask == kauthACEPermit && rights&unsafeRights != 0 && !bytes.Equal(entry[0:16], rootUserGUID[:]) {
			return "unsafe_grant", nil
		}
	}
	return "no_unsafe_grant", nil
}

func isLittleEndian() bool {
	value := uint16(1)
	return *(*byte)(unsafe.Pointer(&value)) == 1
}
