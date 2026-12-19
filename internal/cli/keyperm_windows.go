//go:build windows

// hash.key file permissions on Windows (§6.2): POSIX permissions from
// os.Stat mean NOTHING on NTFS — the check is the REAL DACL via
// GetNamedSecurityInfo (the same API redact.protectKeyFile uses at
// CREATION): protected DACL (P) with EXACTLY 2 ACEs (SYSTEM + current
// user, FILE_ALL_ACCESS), none inherited. An extra ACE (e.g.
// Everyone/BA) or the loss of protection → WARN (the project_hash values are no
// longer protected from other users of the host).
package cli

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileAllAccess = FILE_ALL_ACCESS (STANDARD_RIGHTS_ALL | file-specific
// rights 0x01FF): what redact's "A;;FA" SDDL grants.
const keyFileAllAccess = windows.ACCESS_MASK(windows.STANDARD_RIGHTS_ALL | 0x01FF)

const keySidSystem = "S-1-5-18"

func keyPermsOK(path string) (bool, string) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err != nil {
		return false, "GetNamedSecurityInfo: " + err.Error()
	}
	if sd == nil {
		return false, "no security descriptor: a missing DACL is not user-only (§6.2)"
	}
	control, _, err := sd.Control()
	if err != nil {
		return false, "reading the descriptor control: " + err.Error()
	}
	if control&windows.SE_DACL_PRESENT == 0 {
		return false, "no DACL present (§6.2)"
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		return false, "DACL NOT protected: the parent's inheritance can reintroduce ACEs (§6.2)"
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return false, "extracting the DACL: " + fmt.Sprint(err)
	}
	if dacl.AceCount != 2 {
		return false, fmt.Sprintf("%d ACEs, want 2 (SYSTEM + current user, §6.2)", dacl.AceCount)
	}
	sids := make([]string, 0, dacl.AceCount)
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil || ace == nil {
			return false, fmt.Sprintf("reading ACE %d: %v", i, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false, fmt.Sprintf("ACE %d is of type %d (deny/negative breaks local access, §6.2)", i, ace.Header.AceType)
		}
		if ace.Header.AceFlags&windows.INHERITED_ACE != 0 {
			return false, "INHERITED ACE (INHERITED_ACE): the DACL must be explicit-only (§6.2)"
		}
		if ace.Mask != keyFileAllAccess {
			return false, fmt.Sprintf("ACE %d has mask 0x%08x, want FILE_ALL_ACCESS (§6.2)", i, ace.Mask)
		}
		sids = append(sids, (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String())
	}
	userSID, err := keyCurrentUserSID()
	if err != nil {
		return false, "getting the current user's SID: " + err.Error()
	}
	if !containsSID(sids, keySidSystem) || !containsSID(sids, userSID) || len(sids) != 2 {
		return false, fmt.Sprintf("the ACEs grant access to %v, want {SYSTEM, current user} (§6.2)", sids)
	}
	return true, "protected DACL: only SYSTEM and the current user (§6.2)"
}

func keyCurrentUserSID() (string, error) {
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

func containsSID(s []string, v string) bool {
	for _, e := range s {
		if e == v {
			return true
		}
	}
	return false
}
