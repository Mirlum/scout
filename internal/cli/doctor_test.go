package cli

// Tests for `scout doctor` (step 5, §7 + risks): each check with an
// OK/WARN/FAIL case — altered hash_key_id → FAIL R8, -wal without -shm → WARN
// (G2), claude-code schema_unverified (ORD), DACL/permissions, exit 3 with
// FAILs and --json structure.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/harness/model"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/store"
)

// findCheck finds the first check of group+name (prefix).
func findCheck(checks []Check, group, name string) (Check, bool) {
	for _, c := range checks {
		if c.Group == group && strings.HasPrefix(c.Name, name) {
			return c, true
		}
	}
	return Check{}, false
}

// TestDoctorFreshHost: no buffer, no key, no harness data → nothing FAIL
// (honest WARN/INFO) and exit 0.
func TestDoctorFreshHost(t *testing.T) {
	ps := tmpPathSet(t)
	home := filepath.Join(ps.Datadir, "home")
	setTestHome(t, home)
	checks, exit, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatalf("runDoctor: %v", err)
	}
	if exit != 0 {
		t.Fatalf("exit=%d on a fresh host (want 0: only WARN/INFO): %v", exit, checks)
	}
	if c, ok := findCheck(checks, "hash.key", "existence/length"); !ok || c.State != CheckWARN {
		t.Fatalf("missing hash.key = %+v, want WARN", c)
	}
	if c, ok := findCheck(checks, "paths", "datadir"); !ok {
		t.Fatalf("datadir check missing: %+v", checks)
	} else if c.State != CheckOK {
		// t.TempDir() ALREADY creates the synthetic PathSet's datadir → the
		// check verifies existence + real write and gives OK (the WARN
		// "does not exist" case is from a real host, not this PathSet).
		t.Fatalf("datadir resolved and writable = %+v, want OK", c)
	}
}

// TestDoctorWritableDatadir: existing datadir → OK with a real write probe
// (principle 1: only inside the own datadir).
func TestDoctorWritableDatadir(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := findCheck(checks, "paths", "datadir"); !ok || c.State != CheckOK {
		t.Fatalf("datadir created = %+v, want OK", c)
	}
	if _, err := os.Stat(filepath.Join(ps.Datadir, ".doctor-write-probe")); !os.IsNotExist(err) {
		t.Fatalf("the write probe stayed in the datadir (must self-clean): %v", err)
	}
}

// TestDoctorHashKeyMismatchFAILR8: hash.key's fingerprint altered on purpose
// vs meta.hash_key_id → FAIL with the correlation-loss explanation (R8) and
// exit 3.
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
	c, ok := findCheck(checks, "hash.key", "fingerprint (R8)")
	if !ok || c.State != CheckFAIL {
		t.Fatalf("altered fingerprint = %+v, want FAIL (R8)", c)
	}
	for _, word := range []string{"no longer correlatable", "irrecoverable", "hash.key"} {
		if !strings.Contains(c.Detail, word) {
			t.Fatalf("FAIL R8 without the explanation of %q: %q", word, c.Detail)
		}
	}
	if exit != 3 {
		t.Fatalf("exit=%d with FAIL, want 3 (§7)", exit)
	}
}

// TestDoctorHashKeyFingerprintOK: key + buffer UNALTERED → OK.
func TestDoctorHashKeyFingerprintOK(t *testing.T) {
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
	if c, ok := findCheck(checks, "hash.key", "fingerprint (R8)"); !ok || c.State != CheckOK {
		t.Fatalf("correct fingerprint = %+v, want OK", c)
	}
	if exit == 3 {
		for _, c := range checks {
			if c.State == CheckFAIL {
				t.Fatalf("unexpected FAIL: %+v", c)
			}
		}
	}
}

// TestDoctorHashKeyPermissions: the key created by redact (0600/DACL
// single-user) passes the check; on POSIX a lax chmod breaks it (on Windows
// the verification is the real DACL, keyperm_windows.go).
func TestDoctorHashKeyPermissions(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	if _, err := redact.LoadOrCreate(ps.HashKey); err != nil {
		t.Fatal(err)
	}
	if ok, detail := keyPermsOK(ps.HashKey); !ok {
		t.Fatalf("redact-created hash.key does NOT pass the check: %s", detail)
	}
}

// TestDoctorWalWithoutShmWARN (G2/D2): closed-harness fixture (DB with -wal
// WITHOUT -shm) installed as opencode's data dir → WARN with the
// closed-harness explanation, never FAIL.
func TestDoctorWalWithoutShmWARN(t *testing.T) {
	ps := tmpPathSet(t)
	home := filepath.Join(ps.Datadir, "home")
	setTestHome(t, home)
	dst := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "opencode", "2.4.3", "harness-cerrado")
	for _, suffix := range []string{"", "-wal"} { // WITHOUT -shm: the G2 case's fixture
		b, err := os.ReadFile(filepath.Join(src, "opencode.db"+suffix))
		if err != nil {
			t.Fatalf("harness-cerrado fixture not installable: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dst, "opencode.db"+suffix), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, c := range checks {
		if c.Group == "sources" && strings.Contains(c.Name, "sidecars") {
			found = true
			if c.State != CheckWARN {
				t.Fatalf("-wal without -shm = %+v, want WARN (G2)", c)
			}
			for _, word := range []string{"-shm", "harness closed"} {
				if !strings.Contains(c.Detail, word) {
					t.Fatalf("WARN G2 without the explanation of %q: %q", word, c.Detail)
				}
			}
		}
	}
	if !found {
		t.Fatalf("no sidecars check over the G2 fixture: %+v", checks)
	}
}

// TestDoctorLiveDBSidecarsOK: live-db fixture (.db/-wal/-shm real) → OK
// "the three files are accessible" (D2/O7).
func TestDoctorLiveDBSidecarsOK(t *testing.T) {
	ps := tmpPathSet(t)
	home := filepath.Join(ps.Datadir, "home")
	setTestHome(t, home)
	dst := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "testdata", "fixtures", "opencode", "2.4.3", "bd-viva")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(filepath.Join(src, "opencode.db"+suffix))
		if err != nil {
			t.Fatalf("bd-viva fixture not installable: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dst, "opencode.db"+suffix), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range checks {
		if c.Group == "sources" && strings.Contains(c.Name, "sidecars") {
			if c.State != CheckOK {
				t.Fatalf("bd-viva with the 3 sidecars = %+v, want OK (D2)", c)
			}
			return
		}
	}
	t.Fatalf("no sidecars check: %+v", checks)
}

// TestDoctorManifestsA1: with a schema observation from the REAL host
// fixture → OK "verified"; claude-code carries the HONEST verified-with-real-
// capture note (ORD); hermes placeholder.
func TestDoctorManifestsA1(t *testing.T) {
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
	var observedOK, claudeNote, hermesNote bool
	for _, c := range checks {
		if c.Group != "manifests" {
			continue
		}
		if strings.HasPrefix(c.Name, "opencode (") && c.State == CheckOK && strings.Contains(c.Detail, "verified") {
			observedOK = true
		}
		if c.Name == "claude-code note" && c.State == CheckWARN && strings.Contains(c.Detail, "verified with real capture 2.1.347") {
			claudeNote = true
		}
		if c.Name == "hermes note" && c.State == CheckWARN {
			hermesNote = true
		}
	}
	if !observedOK {
		t.Fatalf("opencode without an OK verified-schema check (A1): %+v", checks)
	}
	if !claudeNote {
		t.Fatal("without the honest claude-code note verified with real capture 2.1.347")
	}
	if !hermesNote {
		t.Fatal("without the hermes placeholder note (§2.3)")
	}
}

// TestDoctorDaemonChecks: liveness C2 and freshness C1 are here too.
func TestDoctorDaemonChecks(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	st := writeBuffer(t, ps,
		[]store.AgentRow{agentRow("a:root:d1", "opencode", "", timeNowMS())},
		[]model.Sample{sampleOf("a:root:d1", timeNowMS(), model.EstadoOK, "actividad", 1, nil)})
	_ = st
	// No lock: daemon_not_running in doctor (C1).
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := findCheck(checks, "daemon", "lock/liveness"); !ok || c.State != CheckWARN || !strings.Contains(c.Detail, "daemon_not_running") {
		t.Fatalf("daemon without lock = %+v, want WARN daemon_not_running (C1)", c)
	}
	// With lock and fresh sample: OK.
	release := holdLockFile(t, ps.DaemonLock)
	defer release()
	checks, _, err = runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := findCheck(checks, "daemon", "lock/liveness"); !ok || c.State != CheckOK {
		t.Fatalf("daemon with lock = %+v, want OK (C2)", c)
	}
	if c, ok := findCheck(checks, "daemon", "freshness"); !ok || c.State != CheckOK {
		t.Fatalf("freshness with a fresh sample = %+v, want OK (C1)", c)
	}
}

// TestDoctorJSON: --json parseable.
func TestDoctorJSON(t *testing.T) {
	ps := tmpPathSet(t)
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{JSON: true})
	if err != nil {
		t.Fatal(err)
	}
	// The JSON render belongs to the command; here the type's serialization
	// is validated.
	if len(checks) == 0 {
		t.Fatal("no checks")
	}
	raw, err := json.Marshal(map[string]any{"checks": checks})
	if err != nil {
		t.Fatalf("checks not serializable: %v", err)
	}
	var parsed struct {
		Checks []Check `json:"checks"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Checks) != len(checks) {
		t.Fatalf("json lost checks: %d vs %d", len(parsed.Checks), len(checks))
	}
}

// TestDoctorRLIMITDoesNotApply: on Windows the check reports N/A (§2.5); on
// POSIX it reports the real soft/hard values.
func TestDoctorRLIMITDoesNotApply(t *testing.T) {
	ps := tmpPathSet(t)
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := findCheck(checks, "rlimit (§2.5)", "RLIMIT_NOFILE")
	if !ok {
		t.Fatal("no rlimit check")
	}
	if c.State != CheckINFO && c.State != CheckOK && c.State != CheckWARN {
		t.Fatalf("rlimit = %+v, state outside the vocabulary", c)
	}
}

// TestDoctorBufferFutureVersionFAIL: buffer from a future version → FAIL on
// readonly open (D2) and the rest of the buffer checks are honestly skipped.
func TestDoctorBufferFutureVersionFAIL(t *testing.T) {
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
		t.Fatalf("runDoctor: %v (the FAIL goes in checks, not in the error)", err)
	}
	c, ok := findCheck(checks, "buffer", "readonly open (D5)")
	if !ok || c.State != CheckFAIL {
		t.Fatalf("future-version open = %+v, want FAIL", c)
	}
	if exit != 3 {
		t.Fatalf("exit=%d with FAIL, want 3 (§7)", exit)
	}
}

// TestDoctorIdentityI6 (Task 7): doctor REPORTS the buffer's identity
// contract (identity_version/identity_migrated — today only the migration
// and the tests write them). New buffer → OK (no migration);
// identity_version != 1 → WARN.
func TestDoctorIdentityI6(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	// FRESH buffer: identity_version='1' exists without migration (I6).
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	checks, _, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := findCheck(checks, "buffer", "identity (I6)")
	if !ok || c.State != CheckOK {
		t.Fatalf("new buffer identity = %+v, want OK (I6: identity_version also exists in fresh buffers)", c)
	}
	if !strings.Contains(c.Detail, "no migration") {
		t.Fatalf("new buffer detail = %q, want 'no migration'", c.Detail)
	}

	// identity_version != 1 → WARN.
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
	c2, ok := findCheck(checks2, "buffer", "identity (I6)")
	if !ok || c2.State != CheckWARN {
		t.Fatalf("identity_version = '2' → %+v, want WARN (I6)", c2)
	}
}

// TestDoctorInvalidManifestFAIL: an invalid manifests.d override → FAIL on
// the override (§3.1: disables only that harness) and exit 3.
func TestDoctorInvalidManifestFAIL(t *testing.T) {
	ps := tmpPathSet(t)
	if err := ps.Ensure(); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(ps.ManifestsD, "roto.yaml")
	if err := os.WriteFile(broken, []byte("harness: [sin cerrar\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checks, exit, err := runDoctor(context.Background(), ps, defaultCfg(), DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := findCheck(checks, "manifests", "override roto.yaml")
	if !ok || c.State != CheckFAIL {
		t.Fatalf("invalid override = %+v, want FAIL", c)
	}
	if exit != 3 {
		t.Fatalf("exit=%d with FAIL, want 3 (§7)", exit)
	}
}
