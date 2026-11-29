package mcp

import (
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/windows"
)

func configAccessMetadata(file *os.File, _ os.FileInfo) (string, error) {
	const accessInformation = windows.OWNER_SECURITY_INFORMATION | windows.GROUP_SECURITY_INFORMATION |
		windows.DACL_SECURITY_INFORMATION | windows.LABEL_SECURITY_INFORMATION
	descriptor, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, accessInformation)
	runtime.KeepAlive(file)
	if err != nil {
		return "", err
	}
	if descriptor == nil || !descriptor.IsValid() {
		return "", fmt.Errorf("missing file security descriptor")
	}
	if dacl, _, err := descriptor.DACL(); err != nil || dacl == nil {
		return "", fmt.Errorf("missing file access list")
	}
	// SDDL compares the descriptor without padding or pointer identity.
	// It also carries protection and inheritance information for the DACL.
	access := descriptor.String()
	if access == "" {
		return "", fmt.Errorf("cannot serialize file access controls")
	}
	return access, nil
}
