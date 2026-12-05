//go:build windows

// Permiso del archivo hash.key en Windows (§6.2): los permisos POSIX de
// os.Stat NO significan nada en NTFS — la verificación es la DACL REAL vía
// GetNamedSecurityInfo (la misma API que usa redact.protectKeyFile en la
// CREACIÓN): DACL protegida (P) con EXACTAMENTE 2 ACEs (SYSTEM + usuario
// actual, FILE_ALL_ACCESS), ninguna heredada. Un ACE extra (p. ej.
// Everyone/BA) o la pérdida de la protección → WARN (los project_hash ya no
// están protegidos de otros usuarios del host).
package cli

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileAllAccess = FILE_ALL_ACCESS (STANDARD_RIGHTS_ALL | derechos específicos
// de archivo 0x01FF): lo que el SDDL "A;;FA" de redact concede.
const keyFileAllAccess = windows.ACCESS_MASK(windows.STANDARD_RIGHTS_ALL | 0x01FF)

const keySidSystem = "S-1-5-18"

func keyPermsOK(path string) (bool, string) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err != nil {
		return false, "GetNamedSecurityInfo: " + err.Error()
	}
	if sd == nil {
		return false, "sin descriptor de seguridad: la DACL ausente no es solo-usuario (§6.2)"
	}
	control, _, err := sd.Control()
	if err != nil {
		return false, "leyendo el control del descriptor: " + err.Error()
	}
	if control&windows.SE_DACL_PRESENT == 0 {
		return false, "sin DACL presente (§6.2)"
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		return false, "DACL NO protegida: la herencia del padre puede reintroducir ACEs (§6.2)"
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return false, "extrayendo la DACL: " + fmt.Sprint(err)
	}
	if dacl.AceCount != 2 {
		return false, fmt.Sprintf("%d ACEs, want 2 (SYSTEM + usuario actual, §6.2)", dacl.AceCount)
	}
	sids := make([]string, 0, dacl.AceCount)
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil || ace == nil {
			return false, fmt.Sprintf("leyendo el ACE %d: %v", i, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false, fmt.Sprintf("el ACE %d es de tipo %d (deny/negativo rompe el acceso local, §6.2)", i, ace.Header.AceType)
		}
		if ace.Header.AceFlags&windows.INHERITED_ACE != 0 {
			return false, "ACE HEREDADO (INHERITED_ACE): la DACL debe ser solo-explícita (§6.2)"
		}
		if ace.Mask != keyFileAllAccess {
			return false, fmt.Sprintf("el ACE %d tiene máscara 0x%08x, want FILE_ALL_ACCESS (§6.2)", i, ace.Mask)
		}
		sids = append(sids, (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String())
	}
	sidUsuario, err := keyCurrentUserSID()
	if err != nil {
		return false, "obteniendo el SID del usuario actual: " + err.Error()
	}
	if !containsSID(sids, keySidSystem) || !containsSID(sids, sidUsuario) || len(sids) != 2 {
		return false, fmt.Sprintf("los ACEs conceden acceso a %v, want {SYSTEM, usuario actual} (§6.2)", sids)
	}
	return true, "DACL protegida: solo SYSTEM y el usuario actual (§6.2)"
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
