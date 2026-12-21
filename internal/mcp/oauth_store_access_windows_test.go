//go:build windows

package mcp

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func setOAuthUnsafeDACL(t *testing.T, path string) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	// Make the owner valid so the Everyone ACE is the reason for rejection.
	setOAuthTestDACL(t, path, "D:P(A;;FA;;;"+user.User.Sid.String()+")(A;;FA;;;WD)", user.User.Sid)
}

func setOAuthTestDACL(t *testing.T, path, sddl string, owner *windows.SID) {
	t.Helper()
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	var accessInformation windows.SECURITY_INFORMATION = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	if owner != nil {
		accessInformation |= windows.OWNER_SECURITY_INFORMATION
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		accessInformation, owner, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

func TestOAuthStoreWindowsDefaultOwner(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("private directory", func(t *testing.T) {
		directory := t.TempDir()
		// Keep the Windows default owner, which can be the Administrators
		// group. Grant access only to SYSTEM (SY), Administrators (BA),
		// and the current user, independent of the temp parent's ACL.
		setOAuthTestDACL(t, directory, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;"+user.User.Sid.String()+")", nil)
		info, err := os.Stat(directory)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkOAuthStoreDirectory(directory, info); err != nil {
			t.Fatalf("private directory with the Windows default owner: %v", err)
		}
	})
	t.Run("staging file becomes user-owned", func(t *testing.T) {
		stage, err := os.CreateTemp(t.TempDir(), ".oauth-stage-")
		if err != nil {
			t.Fatal(err)
		}
		defer stage.Close()
		if err := prepareOAuthStoreStage(stage); err != nil {
			t.Fatalf("secure stage with the Windows default owner: %v", err)
		}
		descriptor, err := windows.GetSecurityInfo(windows.Handle(stage.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		owner, _, err := descriptor.Owner()
		if err != nil || owner == nil || !owner.Equals(user.User.Sid) {
			t.Fatal("secured stage was not owned by the current user")
		}
	})
}

func TestOAuthStoreDACLProtection(t *testing.T) {
	directory := t.TempDir()
	directoryInfo, err := os.Stat(directory)
	if err != nil {
		t.Fatal(err)
	}
	setOAuthUnsafeDACL(t, directory)
	if err := checkOAuthStoreDirectory(directory, directoryInfo); ErrorClass(err) != "access" {
		t.Fatalf("directory with an Everyone ACE returned %v", err)
	}

	unsafePath := filepath.Join(directory, "unsafe.json")
	if err := os.WriteFile(unsafePath, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	setOAuthUnsafeDACL(t, unsafePath)
	unsafe, info, err := OpenManagementFile(unsafePath)
	if err != nil || unsafe == nil {
		t.Fatalf("open unsafe fixture: %v", err)
	}
	if err := checkOAuthStoreFile(unsafe, info); ErrorClass(err) != "access" {
		unsafe.Close()
		t.Fatalf("target with an Everyone ACE returned %v", err)
	}
	unsafe.Close()

	stage, err := os.CreateTemp(directory, ".oauth-stage-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(stage.Name())
	defer stage.Close()
	if err := prepareOAuthStoreStage(stage); err != nil {
		t.Fatalf("secure stage before writing: %v", err)
	}
	stageInfo, err := stage.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyOAuthStoreStage(stage, stageInfo); err != nil {
		t.Fatalf("verify private stage: %v", err)
	}
}

func TestOAuthStoreWindowsRejectsUnprotectedFile(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	userOnly := "D:P(A;;FA;;;" + user.User.Sid.String() + ")"
	setOAuthTestDACL(t, dir, userOnly, user.User.Sid)
	path := filepath.Join(dir, "mcp-auth.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"servers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	setOAuthTestDACL(t, path, userOnly, user.User.Sid)
	if _, _, err := readOAuthStore(path); err != nil {
		t.Fatalf("protected user-only store: %v", err)
	}

	sd, err := windows.SecurityDescriptorFromString(userOnly)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	// Keep exactly the same user ACE but let the file inherit later changes.
	const unprotect = windows.DACL_SECURITY_INFORMATION | windows.UNPROTECTED_DACL_SECURITY_INFORMATION
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, unprotect, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readOAuthStore(path); ErrorClass(err) != "access" {
		t.Fatalf("unprotected user-only store returned %v, want access refusal", err)
	}
}
