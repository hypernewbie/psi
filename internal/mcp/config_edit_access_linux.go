package mcp

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// Linux limits the name list and each extended attribute value to 64 KiB.
const maxConfigXattrBytes = 64 << 10

func configExtendedAccess(file *os.File) (string, error) {
	fd := int(file.Fd())
	names, err := readConfigXattr(func(buf []byte) (int, error) { return unix.Flistxattr(fd, buf) })
	if err != nil {
		return "", err
	}
	attributes := strings.Split(string(names), "\x00")
	slices.Sort(attributes)
	var result strings.Builder
	for _, name := range attributes {
		// System attributes can carry access ACLs; security attributes can
		// carry kernel policy labels. Ordinary user metadata is unrelated.
		if !strings.HasPrefix(name, "system.") && !strings.HasPrefix(name, "security.") {
			continue
		}
		value, err := readConfigXattr(func(buf []byte) (int, error) { return unix.Fgetxattr(fd, name, buf) })
		if err != nil {
			return "", err
		}
		if result.Len()+len(name)+len(value) > maxConfigXattrBytes {
			return "", fmt.Errorf("file access attributes exceed the supported size")
		}
		fmt.Fprintf(&result, "%s\x00%d:", name, len(value))
		result.Write(value)
	}
	return result.String(), nil
}

func readConfigXattr(read func([]byte) (int, error)) ([]byte, error) {
	n, err := read(nil)
	if err != nil || n == 0 {
		return nil, err
	}
	if n < 0 || n > maxConfigXattrBytes {
		return nil, fmt.Errorf("file access attribute exceeds the supported size")
	}
	buf := make([]byte, n)
	readSize, err := read(buf)
	if err != nil {
		return nil, err
	}
	if readSize != n {
		return nil, fmt.Errorf("file access attribute changed while reading")
	}
	return buf, nil
}
