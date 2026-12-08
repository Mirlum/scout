// Tests de la normalización de rutas para claves (Encargo 7, I5): dos
// variantes de la MISMA ruta producen la MISMA clave hasheable; rutas
// distintas nunca colapsan.
package winpath

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNormalizeVariantesMismaRuta(t *testing.T) {
	if runtime.GOOS != "windows" {
		// En POSIX el caso ES significativo: solo el separador se canonicaliza.
		if got, want := Normalize(`C:\Users\Casa\Documents\Terapp`), `C:/Users/Casa/Documents/Terapp`; got != want {
			t.Fatalf("Normalize posix = %q, want %q (solo ToSlash)", got, want)
		}
		return
	}
	casos := [][2]string{
		{`C:\Users\Casa\Documents\Terapp`, "c:/users/casa/documents/terapp"},
		{"C:/Users/Casa/Documents/Terapp", "c:/users/casa/documents/terapp"},
		{"c:/USERS/CASA/DOCUMENTS/TERAPP", "c:/users/casa/documents/terapp"},
		{"  C:/Users/Casa/Documents/Terapp  ", "c:/users/casa/documents/terapp"},
	}
	for _, c := range casos {
		if got := Normalize(c[0]); got != c[1] {
			t.Errorf("Normalize(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	// Todas las variantes convergen en LA MISMA clave de entrada.
	salidas := map[string]bool{}
	for _, c := range casos {
		salidas[Normalize(c[0])] = true
	}
	if len(salidas) != 1 {
		t.Fatalf("variantes de la misma ruta → %d claves distintas: %v", len(salidas), salidas)
	}
}

func TestNormalizeFormasCortas83(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("8.3 es de Windows")
	}
	// Componente corto real: el TEMP del runner suele tener uno; si no hay,
	// la ruta inexistente con ~ no expande y la entrada queda estable.
	corto := filepath.Join(`C:\PROGRA~1`, "x")
	largo := Normalize(corto)
	if strings.Contains(largo, "~") {
		// Sin expansión (no existe o 8.3 deshabilitado): el resultado sigue
		// siendo canónico (ToSlash + case-fold) — la clave es ESTABLE.
		if largo != "c:/progra~1/x" {
			t.Fatalf("Normalize sin expansión = %q, want c:/progra~1/x", largo)
		}
		return
	}
	if strings.Contains(strings.ToLower(largo), "progra~1") {
		t.Fatalf("la forma corta sobrevivió: %q", largo)
	}
}

func TestNormalizeDistintasRutasNoColapsan(t *testing.T) {
	a := Normalize(`C:\Users\Casa\Documents\Terapp`)
	b := Normalize(`C:\Users\Casa\Documents\Managent`)
	if a == b {
		t.Fatalf("rutas distintas colapsaron a la misma clave: %q", a)
	}
	if got := Normalize(""); got != "" {
		t.Fatalf("Normalize(\"\") = %q, want \"\"", got)
	}
}
