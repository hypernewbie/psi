//go:build windows

package mcp

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func checkOAuthStoreDirectory(path string, info os.FileInfo) error {
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return configErr("access", "MCP OAuth store directory is not private")
	}
	file, err := os.Open(path)
	if err != nil {
		return configErr("access", "cannot verify MCP OAuth store directory access controls")
	}
	defer file.Close()
	if !privateOAuthDACL(file, true) {
		return configErr("access", "MCP OAuth store directory DACL is not private")
	}
	return nil
}

func checkOAuthStoreFile(file *os.File, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return configErr("access", "MCP OAuth store target is not a regular file")
	}
	if !privateOAuthDACL(file, false) {
		return configErr("access", "MCP OAuth store file DACL is not private")
	}
	return nil
}

func prepareOAuthStoreStage(file *os.File) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return configErr("access", "cannot identify the MCP OAuth store owner")
	}
	sddl := "D:P(A;;FA;;;" + user.User.Sid.String() + ")"
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return configErr("access", "cannot create a private MCP OAuth store DACL")
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return configErr("access", "cannot create a private MCP OAuth store DACL")
	}
	// An elevated Windows process can create a file owned by the built-in
	// Administrators group. Protect the DACL and set the user as owner before
	// the stage receives any secrets.
	const accessInformation = windows.OWNER_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	if err := windows.SetNamedSecurityInfo(file.Name(), windows.SE_FILE_OBJECT,
		accessInformation, user.User.Sid, nil, dacl, nil); err != nil {
		return configErr("access", "cannot secure the MCP OAuth store stage")
	}
	info, err := file.Stat()
	if err != nil {
		return configErr("access", "cannot inspect the MCP OAuth store stage")
	}
	return checkOAuthStoreFile(file, info)
}

func verifyOAuthStoreStage(file *os.File, info os.FileInfo) error {
	return checkOAuthStoreFile(file, info)
}

func privateOAuthDACL(file *os.File, directory bool) bool {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	runtime.KeepAlive(file)
	if err != nil || sd == nil || !sd.IsValid() {
		return false
	}
	if !directory {
		// Even a user-only DACL is not private if it can inherit other
		// permissions from the parent after this check.
		control, _, err := sd.Control()
		if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
			return false
		}
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return false
	}
	// The directory can have Windows' default Administrators owner; the
	// directory ACE checks below already trust that group. The grant file
	// itself must still be owned by the current user.
	if !owner.Equals(user.User.Sid) && !(directory && owner.IsWellKnown(windows.WinBuiltinAdministratorsSid)) {
		return false
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return false
	}
	userAllowed := false
	for i := uint16(0); i < dacl.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, uint32(i), &ace) != nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		// ACCESS_ALLOWED_ACE ends in a variable-length SID, starting at SidStart.
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if sid.Equals(user.User.Sid) {
			userAllowed = true
		} else if !directory || !(sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid)) {
			return false
		}
	}
	return userAllowed
}
