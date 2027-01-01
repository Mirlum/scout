package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout-contract/contract"

	"github.com/mirlum/scout/internal/central"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
)

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := NewRootCmd()
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs(args)
	err := root.Execute()
	return buf.String(), err
}

func TestCentralStatusAndLeaveCLI(t *testing.T) {
	base := isolateScoutDirs(t)
	sim, err := central.NewSimulator(central.SimulatorOptions{Token: "tok_p4_status", TenantID: "tenant_p4", GroupID: "group_p4"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sim)
	defer srv.Close()

	ps, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ps.Datadir, 0o700); err != nil {
		t.Fatal(err)
	}
	buf, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	instanceID, _ := buf.InstanceID()
	if err := buf.Close(); err != nil {
		t.Fatal(err)
	}

	out, err := runCLI(t, "central", "enroll", "--url", srv.URL, "--token", "tok_p4_status")
	if err != nil {
		t.Fatalf("enroll: %v\n%s", err, out)
	}
	stateDir := filepath.Join(base, "scout", "central")
	st, err := central.LoadState(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "tok_p4_status") {
		t.Fatal("enroll output leaked the token")
	}

	out, err = runCLI(t, "central", "status")
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	for _, want := range []string{"central: " + srv.URL, "node_id: " + st.NodeID, "group: group_p4", "buffer instance_id: " + instanceID, "task allowlist: none"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "tok_p4_status") {
		t.Fatal("status output leaked the token")
	}

	out, err = runCLI(t, "central", "status", "--json")
	if err != nil {
		t.Fatalf("status --json: %v\n%s", err, out)
	}
	var info centralStatusInfo
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		t.Fatalf("status --json output is not JSON: %v\n%s", err, out)
	}
	if !info.Enrolled || info.NodeID != st.NodeID || info.CentralURL != srv.URL || info.InstanceID != instanceID || len(info.EnabledTasks) != 0 {
		t.Fatalf("status json = %+v", info)
	}
	if info.NodeKeyID == "" || info.ConfigRevision != 0 {
		t.Fatalf("status json key/revision missing: %+v", info)
	}

	// Leave removes state and key, keeps the buffer, and stops being enrolled.
	out, err = runCLI(t, "central", "leave")
	if err != nil {
		t.Fatalf("leave: %v\n%s", err, out)
	}
	if !strings.Contains(out, "left central") || !strings.Contains(out, ps.Buffer) {
		t.Fatalf("leave output unexpected:\n%s", out)
	}
	if _, err := os.Stat(central.StatePath(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("enrollment state still present after leave: %v", err)
	}
	if _, err := os.Stat(central.IdentityPath(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("node key still present after leave: %v", err)
	}
	if _, err := os.Stat(ps.Buffer); err != nil {
		t.Fatalf("buffer was deleted by leave: %v", err)
	}
	out, err = runCLI(t, "central", "status")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "not enrolled") {
		t.Fatalf("status after leave = %s, want not enrolled", out)
	}
	out, err = runCLI(t, "central", "leave")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "not enrolled (nothing to remove)") {
		t.Fatalf("second leave = %s", out)
	}
}

func TestCentralEnrollExpiredTokenHint(t *testing.T) {
	isolateScoutDirs(t)
	sim, err := central.NewSimulator(central.SimulatorOptions{
		Token: "tok_p4_old", TokenExpiresAtMS: time.Now().Add(-time.Minute).UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sim)
	defer srv.Close()
	_, err = runCLI(t, "central", "enroll", "--url", srv.URL, "--token", "tok_p4_old")
	if err == nil {
		t.Fatal("expired token enrollment succeeded")
	}
	if !strings.Contains(err.Error(), "enrollment token has expired") {
		t.Fatalf("expired token error lacks actionable hint: %v", err)
	}
	if strings.Contains(err.Error(), "tok_p4_old") {
		t.Fatalf("error leaked the token: %v", err)
	}
}

func setupDoctorEnrolled(t *testing.T, nowRef *func() time.Time) (paths.PathSet, config.Config, *central.Simulator, *httptest.Server, string) {
	t.Helper()
	ps := tmpPathSet(t)
	setTestHome(t, filepath.Join(ps.Datadir, "home"))
	cfg := defaultCfg()
	cfg.Central.Tasks = []string{contract.TaskReconcileNow}
	opts := central.SimulatorOptions{Token: "tok_p4_doc"}
	if nowRef != nil {
		opts.Now = func() time.Time { return (*nowRef)() }
	}
	sim, err := central.NewSimulator(opts)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sim)
	t.Cleanup(srv.Close)
	cdir := filepath.Join(ps.Datadir, central.DirName)
	id, _, err := central.LoadOrCreateIdentity(cdir)
	if err != nil {
		t.Fatal(err)
	}
	client, err := central.NewClient(srv.URL, id, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	st, err := client.Enroll(context.Background(), central.EnrollOptions{
		Token: "tok_p4_doc", BinaryVersion: "0.0.21", SchemaVersion: store.SchemaVersion,
	})
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	if err := central.SaveState(cdir, st); err != nil {
		t.Fatal(err)
	}
	buf, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if err := buf.Close(); err != nil {
		t.Fatal(err)
	}
	return ps, cfg, sim, srv, cdir
}

func TestDoctorCentralEnrolledOKAndDiagnostics(t *testing.T) {
	ps, cfg, _, srv, _ := setupDoctorEnrolled(t, nil)
	checks, exit, err := runDoctor(context.Background(), ps, cfg, DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if exit != 0 {
		t.Fatalf("doctor exit=%d on an enrolled fresh host (want 0): %+v", exit, filterGroup(checks, "central"))
	}
	for _, name := range []string{"enrollment", "task allowlist", "node key", "node key permissions", "instance", "connectivity", "clock skew"} {
		c, ok := findCheck(checks, "central", name)
		if !ok {
			t.Errorf("missing central check %q", name)
			continue
		}
		if c.State != CheckOK {
			t.Errorf("central check %q = %s (%s), want OK", name, c.State, c.Detail)
		}
	}
	if c, _ := findCheck(checks, "central", "connectivity"); strings.Contains(c.Detail, "tok_p4_doc") {
		t.Error("doctor leaked the token")
	}

	// Central unreachable: clear FAIL with the URL, exit 3.
	srv.Close()
	checks, exit, err = runDoctor(context.Background(), ps, cfg, DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if exit != 3 {
		t.Fatalf("doctor exit=%d with unreachable central, want 3", exit)
	}
	c, ok := findCheck(checks, "central", "connectivity")
	if !ok || c.State != CheckFAIL || !strings.Contains(c.Detail, "central") {
		t.Fatalf("unreachable central check = %+v, want FAIL with diagnostic", c)
	}
	if c, ok := findCheck(checks, "central", "clock skew"); !ok || c.State != CheckINFO {
		t.Fatalf("clock skew check without response = %+v, want INFO", c)
	}
}

func TestDoctorCentralClockSkewDiagnostic(t *testing.T) {
	now := time.Now
	nowRef := &now
	ps, cfg, _, _, _ := setupDoctorEnrolled(t, nowRef)
	// After enrollment, make the simulator clock 10 minutes behind the local
	// clock: the central rejects the signed request as outside the window.
	*nowRef = func() time.Time { return time.Now().Add(-10 * time.Minute) }
	checks, exit, err := runDoctor(context.Background(), ps, cfg, DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if exit != 3 {
		t.Fatalf("doctor exit=%d with clock skew, want 3", exit)
	}
	c, ok := findCheck(checks, "central", "connectivity")
	if !ok || c.State != CheckFAIL {
		t.Fatalf("clock skew connectivity check = %+v, want FAIL", c)
	}
	if !strings.Contains(strings.ToLower(c.Detail), "clock") && !strings.Contains(strings.ToLower(c.Detail), "signing window") {
		t.Fatalf("clock skew diagnostic not actionable: %s", c.Detail)
	}
}

func TestUninstallKeepsCentralIdentityByDefaultAndPurgesIt(t *testing.T) {
	dir := t.TempDir()
	ps := paths.PathSet{
		Datadir:   filepath.Join(dir, "data"),
		ConfigDir: filepath.Join(dir, "config"),
		HashKey:   filepath.Join(dir, "data", "hash.key"),
	}
	cdir := filepath.Join(ps.Datadir, central.DirName)
	if err := os.MkdirAll(cdir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{central.StatePath(cdir), central.IdentityPath(cdir)} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var b checkBuilder
	var out bytes.Buffer
	if err := dataStep(&b, UninstallOptions{}, nil, &out, ps); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{central.StatePath(cdir), central.IdentityPath(cdir)} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("default uninstall removed %s: %v", p, err)
		}
	}
	if detail := b.checks[len(b.checks)-1].Detail; !strings.Contains(detail, "node key and central enrollment") {
		t.Fatalf("default uninstall detail does not mention central identity: %s", detail)
	}

	b = checkBuilder{}
	out.Reset()
	if err := dataStep(&b, UninstallOptions{PurgeData: true, Yes: true}, nil, &out, ps); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ps.Datadir); !os.IsNotExist(err) {
		t.Fatalf("purge-data kept datadir: %v", err)
	}
	if !strings.Contains(out.String(), "NEW node") {
		t.Fatalf("purge-data output does not warn about a new node: %s", out.String())
	}
}

func filterGroup(checks []Check, group string) []Check {
	var out []Check
	for _, c := range checks {
		if c.Group == group {
			out = append(out, c)
		}
	}
	return out
}
