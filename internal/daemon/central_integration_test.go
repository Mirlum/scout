package daemon

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/mirlum/scout/internal/central"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/logging"
	"github.com/mirlum/scout/internal/store"
)

// TestResidentDaemonSendsHeartbeatAndOutbox proves that the resident daemon
// itself (not a CLI helper) starts the central sync when the node is enrolled:
// it sends a signed heartbeat and pushes the outbox rows produced by its own
// first cycle, then stops cleanly on cancellation.
func TestResidentDaemonSendsHeartbeatAndOutbox(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()
	cfg.Watcher.ReconcileInterval = config.Duration(150 * time.Millisecond)

	sim, err := central.NewSimulator(central.SimulatorOptions{Token: "tok_daemon_it", TenantID: "t_it", GroupID: "g_it"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sim)
	defer srv.Close()

	dir := filepath.Join(ps.Datadir, central.DirName)
	id, _, err := central.LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	client, err := central.NewClient(srv.URL, id, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	st, err := client.Enroll(context.Background(), central.EnrollOptions{
		Token: "tok_daemon_it", BinaryVersion: "1.21.0", SchemaVersion: store.SchemaVersion,
	})
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	if err := central.SaveState(dir, st); err != nil {
		t.Fatal(err)
	}

	logSink, err := logging.Open(filepath.Join(ps.Datadir, "scout.log"), logging.Options{Stderr: false, Level: "info"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Config: &cfg, Paths: &ps, Log: logSink, BinaryVersion: "1.21.0"})
	}()

	deadline := time.Now().Add(8 * time.Second)
	for {
		if sim.HeartbeatCount(st.NodeID) >= 1 && sim.AcceptedOutboxCount(st.NodeID) >= 1 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("daemon exited early: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("daemon did not send heartbeat+outbox in time (heartbeats=%d outbox=%d)",
				sim.HeartbeatCount(st.NodeID), sim.AcceptedOutboxCount(st.NodeID))
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("resident Run returned error after cancel: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("daemon did not shut down after cancel")
	}
}
