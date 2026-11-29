package mcp

import (
	"encoding/binary"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func setConfigTestACL(t *testing.T, path string) {
	t.Helper()
	// Linux's POSIX ACL xattr is a version followed by ordered entries,
	// each with a tag, permissions, and uid/gid (undefined for base entries).
	const (
		version            uint32 = 2
		ownerEntry         uint16 = 0x01
		namedUserEntry     uint16 = 0x02
		owningGroupEntry   uint16 = 0x04
		maskEntry          uint16 = 0x10
		otherEntry         uint16 = 0x20
		readPermission     uint16 = 0x04
		writePermission    uint16 = 0x02
		undefinedPrincipal uint32 = ^uint32(0)
		fixtureUID         uint32 = 65534
	)
	principal := fixtureUID
	if principal == uint32(os.Geteuid()) {
		principal--
	}
	acl := binary.LittleEndian.AppendUint32(nil, version)
	for _, e := range []struct {
		tag, permission uint16
		id              uint32
	}{
		{ownerEntry, readPermission | writePermission, undefinedPrincipal},
		{namedUserEntry, readPermission, principal},
		{owningGroupEntry, 0, undefinedPrincipal},
		{maskEntry, readPermission, undefinedPrincipal},
		{otherEntry, 0, undefinedPrincipal},
	} {
		acl = binary.LittleEndian.AppendUint16(acl, e.tag)
		acl = binary.LittleEndian.AppendUint16(acl, e.permission)
		acl = binary.LittleEndian.AppendUint32(acl, e.id)
	}
	if err := unix.Setxattr(path, "system.posix_acl_access", acl, 0); err != nil {
		t.Fatalf("set file-specific ACL: %v", err)
	}
}
