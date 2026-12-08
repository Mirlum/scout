// Package winpath: normalización de rutas para USO COMO CLAVE (Encargo 7,
// §5 I5). Una ruta de Windows puede llegar en variantes que el FS considera
// LA MISMA pero que, hasheadas en crudo, producen claves DISTINTAS:
//
//   - separadores: `C:\a\b` vs `C:/a/b` (backslash vs forward-slash);
//   - mayúsculas: `C:\Users\Casa` vs `c:\users\casa` (FS case-insensitive);
//   - formas cortas 8.3: `RUNNER~1` vs el nombre largo real.
//
// Normalize canonicaliza ANTES de hashear: dos variantes de la misma ruta
// producen la MISMA clave (cursors.fuente C4 — el upsert jamás crea filas
// distintas por la forma de la ruta). La normalización es SOLO-LECTURA: la
// expansión 8.3 consulta el FS (GetLongPathName) pero jamás escribe.
//
// Alcance documentado (DESIGN §6.2 v1.7): aplica a las CLAVES derivadas de
// rutas; los VALORES hash-eados (cwd/directory → project_hash) conservan el
// valor que la fuente dio (normalizarlos cambiaría en bloque todos los
// project_hash históricos por una variación que la identidad v1 ya no puede
// producir: dos filas del mismo agente).
package winpath

// Normalize devuelve la forma canónica de p para uso como clave hasheable.
// Vacío → vacío. Nunca falla: si la expansión 8.3 no está disponible, la
// entrada normalizada sigue siendo estable (ToSlash + plegado de mayúsculas
// en Windows; solo ToSlash en POSIX, donde el FS SÍ distingue mayúsculas).
func Normalize(p string) string {
	return normalize(p)
}
