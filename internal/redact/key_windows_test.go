//go:build windows

// Verificación funcional de la DACL de hash.key en Windows (§6.2): los
// permisos POSIX de os.Stat no significan nada en NTFS, así que el test de
// permisos aserciona la DACL REAL vía GetNamedSecurityInfo (la misma API que
// usa protectKeyFile en key_windows.go): exactamente 2 ACEs (SYSTEM +
// usuario actual, acceso FILE_ALL_ACCESS), DACL protegida
// (PROTECTED_DACL_SECURITY_INFORMATION) y sin ACEs heredados. Falla si
// alguien añade un ACE (p. ej. BA/Everyone), le cambia la máscara, o quita
// la protección contra herencia.
package redact

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileAllAccess = FILE_ALL_ACCESS (STANDARD_RIGHTS_ALL | derechos específicos
// de archivo 0x01FF): lo que el SDDL "A;;FA" de key_windows.go concede.
const fileAllAccess = windows.ACCESS_MASK(windows.STANDARD_RIGHTS_ALL | 0x01FF)

const sidSystem = "S-1-5-18"

func verificarDACLHashKey(t *testing.T, path string) {
	t.Helper()

	sidUsuario, err := currentUserSID()
	if err != nil {
		t.Fatalf("obteniendo el SID del usuario actual: %v", err)
	}

	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%s): %v", path, err)
	}
	if sd == nil {
		t.Fatalf("hash.key sin descriptor de seguridad: la DACL ausente no es solo-usuario (§6.2)")
	}

	// DACL protegida (P): la herencia del padre NO puede reintroducir ACEs.
	// Si alguien re-aplica permisos sin PROTECTED_DACL_SECURITY_INFORMATION
	// (p. ej. icacls /reset o restaurar la herencia), esto falla.
	control, _, err := sd.Control()
	if err != nil {
		t.Fatalf("leyendo el control del descriptor de seguridad de hash.key: %v", err)
	}
	if control&windows.SE_DACL_PRESENT == 0 {
		t.Fatal("hash.key sin DACL presente (§6.2)")
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatal("la DACL de hash.key NO está protegida: la herencia del padre puede reintroducir ACEs (§6.2)")
	}

	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("extrayendo la DACL de hash.key: %v", err)
	}
	if dacl.AceCount != 2 {
		t.Fatalf("hash.key con %d ACEs, want 2 (SYSTEM + usuario actual, §6.2): ¿alguien añadió o quitó un ACE?", dacl.AceCount)
	}

	// Cada ACE: permitir, explícito (no heredado), FILE_ALL_ACCESS, y el
	// trustee es SYSTEM o el usuario actual — nada más (p. ej. BA/Everyone
	// añadido rompe el test).
	var sids []string
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil || ace == nil {
			t.Fatalf("leyendo el ACE %d de hash.key: %v", i, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Fatalf("el ACE %d de hash.key es de tipo %d, want ACCESS_ALLOWED_ACE_TYPE (permitir) — un ACE deny/negativo rompe el acceso local (§6.2)", i, ace.Header.AceType)
		}
		if ace.Header.AceFlags&windows.INHERITED_ACE != 0 {
			t.Fatalf("el ACE %d de hash.key es HEREDADO (INHERITED_ACE): la DACL debe ser solo-explícita (§6.2)", i)
		}
		if ace.Mask != fileAllAccess {
			t.Fatalf("el ACE %d de hash.key tiene máscara 0x%08x, want FILE_ALL_ACCESS 0x%08x (§6.2)", i, ace.Mask, fileAllAccess)
		}
		sids = append(sids, (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String())
	}
	if !contiene(sids, sidSystem) || !contiene(sids, sidUsuario) || len(sids) != 2 {
		t.Fatalf("los ACEs de hash.key conceden acceso a %v, want exactamente {SYSTEM %q, usuario actual %q} (§6.2)", sids, sidSystem, sidUsuario)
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
