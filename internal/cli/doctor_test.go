package cli

// Tests de `mirlum doctor` (paso 5, §7 + riesgos): cada check con caso
// OK/WARN/FAIL — hash_key_id alterado → FAIL R8, -wal sin -shm → WARN (G2),
// claude-code schema_unverified (ORD), DACL/permisos, exit 3 con FAILs y
// estructura --json.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/duvango/mirlum/internal/harness/model"
	"github.com/duvango/mirlum/internal/redact"
	"github.com/duvango/mirlum/internal/store"
)

// findCheck busca el primer check de group+name (prefijo).
func findCheck(checks []Check, group, name string) (Check, bool) {
	for _, c := range checks {
		if c.Group == group && strings.HasPrefix(c.Name, name) {
			return c, true
		}
	}
	return Check{}, false
}

// TestDoctorHostFresco: sin buffer, sin clave, sin datos de harnesses →
// nada FAIL (WARN/INFO honestos) y exit 0.
func TestDoctorHostFresco(t *testing.T) {
	ps := tmpPathSet(t)
	home := filepath.Join(ps.Datadir, "home")
	setTestHome(t, home)
	checks, exit, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatalf("runDoctor: %v", err)
	}
	if exit != 0 {
		t.Fatalf("exit=%d en un host fresco (want 0: solo WARN/INFO): %v", exit, checks)
	}
	if c, ok := findCheck(checks, "hash.key", "existencia/longitud"); !ok || c.State != CheckWARN {
		t.Fatalf("hash.key ausente = %+v, want WARN", c)
	}
	if c, ok := findCheck(checks, "rutas", "datadir"); !ok {
		t.Fatalf("check datadir ausente: %+v", checks)
	} else if c.State != CheckOK {
		// t.TempDir() YA crea el datadir del PathSet sintético → el check
		// verifica existencia + escritura real y da OK (el caso WARN "no
		// existe" es del host real, no de este PathSet).
		t.Fatalf("datadir resuelta y escribible = %+v, want OK", c)
	}
}

// TestDoctorDatadirEscribible: datadir existente → OK con prueba de
// escritura real (principio 1: solo dentro del datadir propio).
func TestDoctorDatadirEscribible(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := findCheck(checks, "rutas", "datadir"); !ok || c.State != CheckOK {
		t.Fatalf("datadir creado = %+v, want OK", c)
	}
	if _, err := os.Stat(filepath.Join(ps.Datadir, ".doctor-write-probe")); !os.IsNotExist(err) {
		t.Fatalf("la sonda de escritura quedó en el datadir (debe autolimpiarse): %v", err)
	}
}

// TestDoctorHashKeyMismatchFAILR8: la huella de hash.key alterada a propósito
// vs meta.hash_key_id → FAIL con la explicación de pérdida de correlación
// (R8) y exit 3.
func TestDoctorHashKeyMismatchFAILR8(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	key, err := redact.LoadOrCreate(ps.HashKey)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta("hash_key_id", "00000000000000000000000000000000"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	_ = key.Fingerprint()

	checks, exit, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := findCheck(checks, "hash.key", "huella (R8)")
	if !ok || c.State != CheckFAIL {
		t.Fatalf("huella alterada = %+v, want FAIL (R8)", c)
	}
	for _, palabra := range []string{"correlacionables", "irrecuperable", "hash.key"} {
		if !strings.Contains(c.Detail, palabra) {
			t.Fatalf("FAIL R8 sin la explicación de %q: %q", palabra, c.Detail)
		}
	}
	if exit != 3 {
		t.Fatalf("exit=%d con FAIL, want 3 (§7)", exit)
	}
}

// TestDoctorHashKeyHuellaOK: clave + buffer SIN alterar → OK.
func TestDoctorHashKeyHuellaOK(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	key, err := redact.LoadOrCreate(ps.HashKey)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta("hash_key_id", key.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	st.Close()
	checks, exit, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := findCheck(checks, "hash.key", "huella (R8)"); !ok || c.State != CheckOK {
		t.Fatalf("huella correcta = %+v, want OK", c)
	}
	if exit == 3 {
		for _, c := range checks {
			if c.State == CheckFAIL {
				t.Fatalf("FAIL inesperado: %+v", c)
			}
		}
	}
}

// TestDoctorHashKeyPermisos: la clave creada por redact (0600/DACL solo-
// usuario) pasa el check; en POSIX, un chmod laxo lo rompe (en Windows la
// verificación es la DACL real, keyperm_windows.go).
func TestDoctorHashKeyPermisos(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	if _, err := redact.LoadOrCreate(ps.HashKey); err != nil {
		t.Fatal(err)
	}
	if ok, detail := keyPermsOK(ps.HashKey); !ok {
		t.Fatalf("hash.key creada por redact NO pasa el check: %s", detail)
	}
}

// TestDoctorWalSinShmWARN (G2/D2): fixture harness-cerrado (BD con -wal SIN
// -shm) instalado como data dir de opencode → WARN con la explicación del
// harness cerrado, jamás FAIL.
func TestDoctorWalSinShmWARN(t *testing.T) {
	ps := tmpPathSet(t)
	home := filepath.Join(ps.Datadir, "home")
	setTestHome(t, home)
	dst := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "opencode", "2.4.3", "harness-cerrado")
	for _, suf := range []string{"", "-wal"} { // SIN -shm: el fixture del caso G2
		b, err := os.ReadFile(filepath.Join(src, "opencode.db"+suf))
		if err != nil {
			t.Fatalf("fixture harness-cerrado no instalable: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dst, "opencode.db"+suf), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, c := range checks {
		if c.Group == "fuentes" && strings.Contains(c.Name, "sidecars") {
			found = true
			if c.State != CheckWARN {
				t.Fatalf("-wal sin -shm = %+v, want WARN (G2)", c)
			}
			for _, palabra := range []string{"-shm", "harness cerrado"} {
				if !strings.Contains(c.Detail, palabra) {
					t.Fatalf("WARN G2 sin la explicación de %q: %q", palabra, c.Detail)
				}
			}
		}
	}
	if !found {
		t.Fatalf("sin check de sidecars sobre el fixture G2: %+v", checks)
	}
}

// TestDoctorBDVivaSidecarsOK: fixture bd-viva (.db/-wal/-shm reales) → OK
// "los tres archivos accesibles" (D2/O7).
func TestDoctorBDVivaSidecarsOK(t *testing.T) {
	ps := tmpPathSet(t)
	home := filepath.Join(ps.Datadir, "home")
	setTestHome(t, home)
	dst := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "opencode", "2.4.3", "bd-viva")
	for _, suf := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(filepath.Join(src, "opencode.db"+suf))
		if err != nil {
			t.Fatalf("fixture bd-viva no instalable: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dst, "opencode.db"+suf), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range checks {
		if c.Group == "fuentes" && strings.Contains(c.Name, "sidecars") {
			if c.State != CheckOK {
				t.Fatalf("bd-viva con los 3 sidecars = %+v, want OK (D2)", c)
			}
			return
		}
	}
	t.Fatalf("sin check de sidecars: %+v", checks)
}

// TestDoctorManifestosA1: con observación de schema del fixture REAL del
// host → OK "verificado"; claude-code lleva la nota HONESTA de verificado con
// captura real (ORD); hermes placeholder.
func TestDoctorManifestosA1(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PersistCycle(context.Background(), nil, nil, nil, nil,
		[]store.SchemaObsRow{{
			Harness: "opencode", Strategy: "sqlite_table_scan",
			SchemaHash: "57a786e2ae52bf725b0c645a2141a71c151d89bedbad7f0632889ceff8c7c98a",
			FirstSeen:  timeNowMS(), LastSeen: timeNowMS(), SampleOK: 57,
		}}, nil); err != nil {
		t.Fatal(err)
	}
	st.Close()
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var okObs, notaClaude, notaHermes bool
	for _, c := range checks {
		if c.Group != "manifiestos" {
			continue
		}
		if strings.HasPrefix(c.Name, "opencode (") && c.State == CheckOK && strings.Contains(c.Detail, "verificado") {
			okObs = true
		}
		if c.Name == "claude-code nota" && c.State == CheckWARN && strings.Contains(c.Detail, "verificado con captura real 2.1.347") {
			notaClaude = true
		}
		if c.Name == "hermes nota" && c.State == CheckWARN {
			notaHermes = true
		}
	}
	if !okObs {
		t.Fatalf("opencode sin check OK de schema verificado (A1): %+v", checks)
	}
	if !notaClaude {
		t.Fatal("sin la nota honesta de claude-code verificado con captura real 2.1.347")
	}
	if !notaHermes {
		t.Fatal("sin la nota de hermes placeholder (§2.3)")
	}
}

// TestDoctorDaemonChecks: liveness C2 y frescura C1 también aquí.
func TestDoctorDaemonChecks(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	st := writeBuffer(t, ps,
		[]store.AgentRow{agentRow("a:root:d1", "opencode", "", timeNowMS())},
		[]model.Sample{sampleOf("a:root:d1", timeNowMS(), model.EstadoOK, "actividad", 1, nil)})
	_ = st
	// Sin lock: daemon_not_running en doctor (C1).
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := findCheck(checks, "daemon", "lock/liveness"); !ok || c.State != CheckWARN || !strings.Contains(c.Detail, "daemon_not_running") {
		t.Fatalf("daemon sin lock = %+v, want WARN daemon_not_running (C1)", c)
	}
	// Con lock y muestra fresca: OK.
	release := holdLockFile(t, ps.DaemonLock)
	defer release()
	checks, _, err = runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := findCheck(checks, "daemon", "lock/liveness"); !ok || c.State != CheckOK {
		t.Fatalf("daemon con lock = %+v, want OK (C2)", c)
	}
	if c, ok := findCheck(checks, "daemon", "frescura"); !ok || c.State != CheckOK {
		t.Fatalf("frescura con muestra fresca = %+v, want OK (C1)", c)
	}
}

// TestDoctorDoctorJSON: --json parseable.
func TestDoctorDoctorJSON(t *testing.T) {
	ps := tmpPathSet(t)
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{JSON: true})
	if err != nil {
		t.Fatal(err)
	}
	// El render JSON es del comando; aquí se valida la serialización del tipo.
	if len(checks) == 0 {
		t.Fatal("sin checks")
	}
	raw, err := json.Marshal(map[string]any{"checks": checks})
	if err != nil {
		t.Fatalf("checks no serializables: %v", err)
	}
	var parsed struct {
		Checks []Check `json:"checks"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Checks) != len(checks) {
		t.Fatalf("json perdió checks: %d vs %d", len(parsed.Checks), len(checks))
	}
}

// TestDoctorRLIMITNoAplica: en Windows el check reporta N/A (§2.5); en POSIX
// reporta soft/hard reales.
func TestDoctorRLIMITNoAplica(t *testing.T) {
	ps := tmpPathSet(t)
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := findCheck(checks, "rlimit (§2.5)", "RLIMIT_NOFILE")
	if !ok {
		t.Fatal("sin check rlimit")
	}
	if c.State != CheckINFO && c.State != CheckOK && c.State != CheckWARN {
		t.Fatalf("rlimit = %+v, estado fuera del vocabulario", c)
	}
}

// TestDoctorBufferVersionFuturaFAIL: buffer de una versión futura → FAIL de
// apertura readonly (D2) y el resto de checks de buffer se omiten honestos.
func TestDoctorBufferVersionFuturaFAIL(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta("schema_version", "9.9.9"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	checks, exit, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatalf("runDoctor: %v (el FAIL va en checks, no en error)", err)
	}
	c, ok := findCheck(checks, "buffer", "apertura readonly (D5)")
	if !ok || c.State != CheckFAIL {
		t.Fatalf("apertura de versión futura = %+v, want FAIL", c)
	}
	if exit != 3 {
		t.Fatalf("exit=%d con FAIL, want 3 (§7)", exit)
	}
}

// TestDoctorIdentidadI6 (Encargo 7): el doctor REPORTA el contrato de
// identidad del buffer (identity_version/identity_migrated — hoy solo los
// escriben la migración y los tests). Buffer nuevo → OK (sin migración);
// identity_version no-1 → WARN.
func TestDoctorIdentidadI6(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	// Buffer FRESCO: identity_version='1' existe sin migración (I6).
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := findCheck(checks, "buffer", "identidad (I6)")
	if !ok || c.State != CheckOK {
		t.Fatalf("buffer nuevo identidad = %+v, want OK (I6: identity_version existe también en buffers frescos)", c)
	}
	if !strings.Contains(c.Detail, "sin migración") {
		t.Fatalf("detalle del buffer nuevo = %q, want 'sin migración'", c.Detail)
	}

	// identity_version no-1 → WARN.
	st2, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if err := st2.SetMeta("identity_version", "2"); err != nil {
		t.Fatal(err)
	}
	st2.Close()
	checks2, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c2, ok := findCheck(checks2, "buffer", "identidad (I6)")
	if !ok || c2.State != CheckWARN {
		t.Fatalf("identity_version = '2' → %+v, want WARN (I6)", c2)
	}
}

// TestDoctorManifiestoInvalidoFAIL: un override manifests.d inválido → FAIL
// del override (§3.1: deshabilita solo ese harness) y exit 3.
func TestDoctorManifiestoInvalidoFAIL(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	roto := filepath.Join(ps.ManifestsD, "roto.yaml")
	if err := os.WriteFile(roto, []byte("harness: [sin cerrar\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checks, exit, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := findCheck(checks, "manifiestos", "override roto.yaml")
	if !ok || c.State != CheckFAIL {
		t.Fatalf("override inválido = %+v, want FAIL", c)
	}
	if exit != 3 {
		t.Fatalf("exit=%d con FAIL, want 3 (§7)", exit)
	}
}
