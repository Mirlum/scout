// contract.go: CLI output contract (--json).
//
// contract_version declares the version of the CLI OUTPUT CONTRACT on all
// --json surfaces (status, service status, doctor,
// install/uninstall, export header and every --live event). It is
// INDEPENDENT of the buffer's schema_version: schema_version describes the
// internal storage format of the buffer (§5) and contract_version
// describes what comes out on stdout in --json. One is not read from the
// other; this value is a compile-time constant, it is not read from the
// buffer and does not travel with the samples.
//
// Versioning policy for the JSON output contract (additive by
// default):
//   - ADDITIVE change (add a key, without deleting or changing the
//     meaning of an existing one) → MINOR (e.g. 1.0 → 1.1).
//   - change of MEANING of an existing key or ELIMINATION → MAJOR
//     (e.g. 1.0 → 2.0).
package cli

// ContractVersion is the version of the CLI --json output contract.
// "1.1" (string), independent of the buffer's schema_version.
// History: 1.0 initial; 1.1 (v1.17) ADDITIVE — status gains the `agent`
// key (the agent/definition that RAN the session; empty/absent when the
// harness does not expose it).
const ContractVersion = "1.1"
