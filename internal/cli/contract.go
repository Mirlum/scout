// contract.go: contrato de salida de la CLI (--json).
//
// contract_version declara la versión del CONTRATO DE SALIDA de la CLI en
// todas las superficies --json (status, service status, doctor,
// install/uninstall, cabecera del export y cada evento de --live). Es
// INDEPENDIENTE de schema_version del buffer: el schema_version describe el
// formato de almacenamiento interno del buffer (§5) y contract_version
// describe lo que sale por stdout en --json. Uno no se lee del otro; este
// valor es una constante de compilación, no se lee del buffer y no viaja
// con los samples.
//
// Política de versiones sobre el contrato de salida JSON (aditivo por
// defecto):
//   - cambio ADITIVO (añadir una clave, sin eliminar ni cambiar el
//     significado de una existente) → MINOR (ej. 1.0 → 1.1).
//   - cambio de SIGNIFICADO de una clave existente o ELIMINACIÓN → MAJOR
//     (ej. 1.0 → 2.0).
package cli

// ContractVersion es la versión del contrato de salida --json de la CLI.
// Valor inicial "1.0" (string), independiente del schema_version del buffer.
const ContractVersion = "1.0"
