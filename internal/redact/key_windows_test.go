//go:build windows

// Functional verification of hash.key's DACL on Windows (§6.2): POSIX
// permissions from os.Stat mean nothing on NTFS, so the permissions test
// asserts the REAL DACL via GetNamedSecurityInfo (the same API used by
// protectKeyFile in key_windows.go): exactly 2 ACEs (SYSTEM + current user,
// FILE_ALL_ACCESS access), a protected DACL
// (PROTECTED_DACL_SECURITY_INFORMATION), and no inherited ACEs. It fails if
// someone adds an ACE (e.g. BA/Everyone), changes its mask, or removes
// protection against inheritance.
package redact

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileAllAccess = FILE_ALL_ACCESS (STANDARD_RIGHTS_ALL | file-specific rights
// 0x01FF): what the "A;;FA" SDDL in key_windows.go grants.
const fileAllAccess = windows.ACCESS_MASK(windows.STANDARD_RIGHTS_ALL | 0x01FF)

const sidSystem = "S-1-5-18"

func verificarDACLHashKey(t *testing.T, path string) {
	t.Helper()

	sidUsuario, err := currentUserSID()
	if err != nil {
		t.Fatalf("getting the current user's SID: %v", err)
	}

	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%s): %v", path, err)
	}
	if sd == nil {
		t.Fatalf("hash.key without a security descriptor: the missing DACL is not user-only (§6.2)")
	}

	// Protected DACL (P): parent inheritance CANNOT reintroduce ACEs.
	// If someone reapplies permissions without PROTECTED_DACL_SECURITY_INFORMATION
	// (e.g. icacls /reset or restoring inheritance), this fails.
	control, _, err := sd.Control()
	if err != nil {
		t.Fatalf("reading hash.key's security descriptor control: %v", err)
	}
	if control&windows.SE_DACL_PRESENT == 0 {
		t.Fatal("hash.key without a present DACL (§6.2)")
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatal("the DACL of hash.key is NOT protected: parent inheritance can reintroduce ACEs (§6.2)")
	}

	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("extracting hash.key's DACL: %v", err)
	}
	if dacl.AceCount != 2 {
		t.Fatalf("hash.key with %d ACEs, want 2 (SYSTEM + current user, §6.2): did someone add or remove an ACE?", dacl.AceCount)
	}

	// Each ACE: allow, explicit (not inherited), FILE_ALL_ACCESS, and the
	// trustee is SYSTEM or the current user — nothing else (e.g. an added
	// BA/Everyone ACE breaks the test).
	var sids []string
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil || ace == nil {
			t.Fatalf("reading hash.key's ACE %d: %v", i, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Fatalf("hash.key's ACE %d has type %d, want ACCESS_ALLOWED_ACE_TYPE (allow) — a deny/negative ACE breaks local access (§6.2)", i, ace.Header.AceType)
		}
		if ace.Header.AceFlags&windows.INHERITED_ACE != 0 {
			t.Fatalf("hash.key's ACE %d is INHERITED (INHERITED_ACE): the DACL must be explicit-only (§6.2)", i)
		}
		if ace.Mask != fileAllAccess {
			t.Fatalf("hash.key's ACE %d has mask 0x%08x, want FILE_ALL_ACCESS 0x%08x (§6.2)", i, ace.Mask, fileAllAccess)
		}
		sids = append(sids, (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String())
	}
	if !contiene(sids, sidSystem) || !contiene(sids, sidUsuario) || len(sids) != 2 {
		t.Fatalf("hash.key's ACEs grant access to %v, want exactly {SYSTEM %q, current user %q} (§6.2)", sids, sidSystem, sidUsuario)
	}
}

func contiene(s []string, v string) bool {
	for _, e := range s {
		if e == v {
			return true
		}
	}
	return false
}
