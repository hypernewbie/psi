package mcp

import (
	"encoding/binary"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func configExtendedAccess(file *os.File) (string, error) {
	attributes := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
	// fgetattrlist returns a length followed by an attrreference_t (signed
	// relative offset and length, both 32 bits) to the ACL data. Ask for the
	// full size so a truncated ACL cannot be mistaken for a complete one.
	const lengthSize, referenceSize = 4, 8
	const maxAccessBytes = 64 << 10
	var buf [maxAccessBytes]byte
	_, _, errno := syscall.Syscall6(unix.SYS_FGETATTRLIST, file.Fd(), uintptr(unsafe.Pointer(&attributes)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), unix.FSOPT_REPORT_FULLSIZE, 0)
	runtime.KeepAlive(file)
	if errno != 0 {
		return "", errno
	}
	size := int(binary.NativeEndian.Uint32(buf[:lengthSize]))
	if size < lengthSize+referenceSize || size > len(buf) {
		return "", fmt.Errorf("invalid size of file access attributes")
	}
	ref := buf[lengthSize : lengthSize+referenceSize]
	length := int(binary.NativeEndian.Uint32(ref[4:]))
	if length == 0 {
		return "", nil
	}
	start := lengthSize + int(int32(binary.NativeEndian.Uint32(ref[:4])))
	if start < lengthSize+referenceSize || start > size || length > size-start {
		return "", fmt.Errorf("invalid reference to file access attributes")
	}
	return string(buf[start : start+length]), nil
}
