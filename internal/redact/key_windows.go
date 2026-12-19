//go:build windows

// Protection of hash.key on Windows (§6.2): restrictive ACL — a protected
// DACL that grants access only to the current user and SYSTEM. chmod
// permissions are not effective on Windows NTFS.
package redact

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

func protectKeyFile(path string) error {
	sid, err := currentUserSID()
	if err != nil {
		return fmt.Errorf("getting the current user's SID: %w", err)
	}
	// Protected DACL (P): no inheritance or inheritable ACEs;
	// A;;FA = full access only to SYSTEM and the owning user.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;" + sid + ")")
	if err != nil {
		return fmt.Errorf("building the user-only DACL: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("extracting the DACL: %w", err)
	}
	if dacl == nil {
		return errors.New("redact: SDDL without a DACL")
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("applying the DACL to %s: %w", path, err)
	}
	return nil
}

func currentUserSID() (string, error) {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return "", err
	}
	defer token.Close()
	tu, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return tu.User.Sid.String(), nil
}
