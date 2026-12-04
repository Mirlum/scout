//go:build windows

// Protección de hash.key en Windows (§6.2): ACL restrictiva — DACL protegida
// que solo concede acceso al usuario actual y a SYSTEM. Los permisos por
// chmod no son efectivos en Windows NTFS.
package redact

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

func protectKeyFile(path string) error {
	sid, err := currentUserSID()
	if err != nil {
		return fmt.Errorf("obteniendo SID del usuario actual: %w", err)
	}
	// DACL protegida (P): sin herencia ni ACEs heredables;
	// A;;FA = acceso total solo a SYSTEM y al usuario dueño.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;" + sid + ")")
	if err != nil {
		return fmt.Errorf("construyendo DACL solo-usuario: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("extrayendo DACL: %w", err)
	}
	if dacl == nil {
		return errors.New("redact: SDDL sin DACL")
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("aplicando DACL a %s: %w", path, err)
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
