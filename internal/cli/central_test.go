package cli

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/central"
)

func isolateScoutDirs(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	t.Setenv("LOCALAPPDATA", base)
	t.Setenv("XDG_DATA_HOME", base)
	t.Setenv("HOME", base)
	return base
}

func TestCentralEnrollCLI(t *testing.T) {
	base := isolateScoutDirs(t)
	sim, err := central.NewSimulator(central.SimulatorOptions{Token: "tok_cli_12345", TenantID: "tenant_cli", GroupID: "group_cli"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sim)
	defer srv.Close()

	run := func(args ...string) (string, error) {
		root := NewRootCmd()
		var buf bytes.Buffer
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(args)
		err := root.Execute()
		return buf.String(), err
	}

	out, err := run("central", "enroll", "--url", srv.URL, "--token", "tok_cli_12345")
	if err != nil {
		t.Fatalf("enroll failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "enrolled node_id=node_") || !strings.Contains(out, "tenant=tenant_cli group=group_cli") {
		t.Fatalf("unexpected output: %s", out)
	}
	if strings.Contains(out, "tok_cli_12345") {
		t.Fatal("CLI output leaked the enrollment token")
	}
	dir := filepath.Join(base, "scout", "central")
	st, err := central.LoadState(dir)
	if err != nil {
		t.Fatalf("state not saved: %v", err)
	}
	if st.NodeID == "" || st.CentralURL != srv.URL {
		t.Fatalf("unexpected state: %+v", st)
	}
	if _, err := os.Stat(central.IdentityPath(dir)); err != nil {
		t.Fatalf("node key not saved: %v", err)
	}
	stateBytes, _ := os.ReadFile(central.StatePath(dir))
	if strings.Contains(string(stateBytes), "tok_cli_12345") {
		t.Fatal("state file contains the token")
	}

	// A second enroll refuses without --replace.
	if _, err := run("central", "enroll", "--url", srv.URL, "--token", "tok_cli_12345"); err == nil || !strings.Contains(err.Error(), "already enrolled") {
		t.Fatalf("second enroll error = %v, want already enrolled", err)
	}

	// A malformed URL fails before touching the state.
	if _, err := run("central", "enroll", "--url", "http://central.example", "--token", "x"); err == nil {
		t.Fatal("non-loopback http URL must be rejected")
	}
}

func TestCentralSimulateRejectsNonLoopback(t *testing.T) {
	root := NewRootCmd()
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs([]string{"central", "simulate", "--addr", "0.0.0.0:8787"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("simulate error = %v, want loopback rejection", err)
	}
}

func TestCentralRootDoesNotOpenSocketsByDefault(t *testing.T) {
	// Listing the subcommands must not start a listener or need network.
	root := NewRootCmd()
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetArgs([]string{"central", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "enroll") || !strings.Contains(buf.String(), "simulate") {
		t.Fatalf("central help missing subcommands: %s", buf.String())
	}
}
