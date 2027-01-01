package daemon

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mirlum/scout-contract/contract"

	"github.com/mirlum/scout/internal/central"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/logging"
	"github.com/mirlum/scout/internal/store"
)

func TestResidentDaemonExecutesTasksAndReportsRevisionDrift(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfgPath := filepath.Join(ps.ConfigDir, "scout.toml")
	cfg := config.Defaults()
	cfg.Watcher.ReconcileEnabled = false
	cfg.Central.Tasks = []string{contract.TaskReconcileNow, contract.TaskConfigPatch}
	if err := config.SaveFile(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	sim, err := central.NewSimulator(central.SimulatorOptions{
		Token: "tok_tasks_it", TenantID: "t_it", GroupID: "g_it",
		HeartbeatIntervalMS: 1000,
	})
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
		Token: "tok_tasks_it", BinaryVersion: "1.21.0", SchemaVersion: store.SchemaVersion,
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
		done <- Run(ctx, Options{Config: &loaded, Paths: &ps, Log: logSink, BinaryVersion: "1.21.0", ConfigPath: cfgPath})
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
	}()

	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !cond() {
			select {
			case err := <-done:
				t.Fatalf("daemon exited early while waiting for %s: %v", what, err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	// Heartbeat advertises the enabled capabilities from the allowlist.
	waitFor("heartbeat with capabilities", func() bool {
		hb, ok := sim.LastHeartbeat(st.NodeID)
		if !ok || len(hb.Capabilities) != 2 {
			return false
		}
		return hb.ConfigRevision == 0
	})

	now := time.Now().UnixMilli()
	if _, err := sim.QueueTask("task_patch_it", contract.TaskConfigPatch, 1,
		json.RawMessage(`{"if_revision":0,"patch":{"thresholds.tokens_warn":777}}`), now, now+60_000); err != nil {
		t.Fatal(err)
	}
	waitFor("config.patch result", func() bool {
		_, ok := sim.TaskResult("task_patch_it")
		return ok
	})
	res, _ := sim.TaskResult("task_patch_it")
	if res.Status != contract.ResultSucceeded {
		t.Fatalf("config.patch result = %+v, want succeeded", res)
	}
	var pr contract.ConfigPatchResult
	if err := json.Unmarshal(res.Data, &pr); err != nil || pr.Revision != 1 {
		t.Fatalf("config.patch data = %s (%v), want revision 1", res.Data, err)
	}
	onDisk, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config after patch: %v", err)
	}
	if onDisk.Thresholds.TokensWarn != 777 || onDisk.Revision() != 1 {
		t.Fatalf("config file after patch: tokens_warn=%d revision=%d", onDisk.Thresholds.TokensWarn, onDisk.Revision())
	}
	waitFor("heartbeat with applied revision 1", func() bool {
		hb, ok := sim.LastHeartbeat(st.NodeID)
		return ok && hb.ConfigRevision == 1
	})

	// reconcile_now reaches the resident daemon and succeeds.
	if _, err := sim.QueueTask("task_reconcile_it", contract.TaskReconcileNow, 1,
		json.RawMessage(`{}`), now, now+60_000); err != nil {
		t.Fatal(err)
	}
	waitFor("reconcile_now result", func() bool {
		_, ok := sim.TaskResult("task_reconcile_it")
		return ok
	})
	res, _ = sim.TaskResult("task_reconcile_it")
	if res.Status != contract.ResultSucceeded {
		t.Fatalf("reconcile_now result = %+v, want succeeded", res)
	}
	var rr contract.ReconcileNowResult
	if err := json.Unmarshal(res.Data, &rr); err != nil {
		t.Fatalf("reconcile_now data = %s (%v)", res.Data, err)
	}

	// A manual local edit changes the effective revision (drift) and the next
	// heartbeat reports it.
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(raw), "tokens_warn = 777", "tokens_warn = 888", 1)
	if edited == string(raw) {
		t.Fatalf("test could not edit tokens_warn in config:\n%s", raw)
	}
	if err := os.WriteFile(cfgPath, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor("heartbeat reporting drift revision 2", func() bool {
		hb, ok := sim.LastHeartbeat(st.NodeID)
		return ok && hb.ConfigRevision == 2
	})

	// Removing the local enrollment (what `scout central leave` does) stops
	// the running daemon from sending heartbeats: no request after the files
	// disappear.
	if err := os.Remove(central.StatePath(dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(central.IdentityPath(dir)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond) // let any in-flight request finish
	beforeLeave := sim.HeartbeatCount(st.NodeID)
	time.Sleep(1600 * time.Millisecond)
	if after := sim.HeartbeatCount(st.NodeID); after != beforeLeave {
		t.Fatalf("heartbeats kept arriving after leave: before=%d after=%d", beforeLeave, after)
	}
}
