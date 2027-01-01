package daemon

import (
	"context"
	"net/http"
	"path/filepath"
	"time"

	"github.com/mirlum/scout-contract/contract"

	"github.com/mirlum/scout/internal/central"
	"github.com/mirlum/scout/internal/store"
)

// startCentralSync starts the node-side sync runner (heartbeat + outbox push)
// if this node has an enrollment state. It returns nil when the node is not
// enrolled (the product remains fully local, opt-in). The returned stop
// function cancels both loops and waits for them to finish; the daemon calls
// it before cleanup closes the store.
func (d *Daemon) startCentralSync(ctx context.Context) func() {
	dir := filepath.Join(d.ps.Datadir, central.DirName)
	st, err := central.LoadState(dir)
	if err != nil {
		if !central.IsNotEnrolled(err) {
			d.log.Logger().Warn("central: enrollment state is unreadable; sync disabled", "err", err.Error())
		}
		return nil
	}
	id, err := central.LoadIdentity(dir)
	if err != nil {
		d.log.Logger().Warn("central: node key is unreadable; sync disabled", "err", err.Error())
		return nil
	}
	// 45 s covers the 30 s task long-poll plus transport margin.
	client, err := central.NewClient(st.CentralURL, id, &http.Client{Timeout: 45 * time.Second})
	if err != nil {
		d.log.Logger().Warn("central: invalid enrollment state; sync disabled", "err", err.Error())
		return nil
	}
	instanceID, err := d.store.InstanceID()
	if err != nil {
		d.log.Logger().Warn("central: buffer has no instance_id; sync disabled", "err", err.Error())
		return nil
	}
	rec := newReconciler(d)
	recCtx, recCancel := context.WithCancel(ctx)
	recDone := make(chan struct{})
	go d.conRecover("reconcile scheduler", func() {
		defer close(recDone)
		rec.run(recCtx)
	})
	runner, err := central.NewRunner(central.RunnerOptions{
		Store:             d.store,
		Client:            client,
		State:             st,
		StateDir:          dir,
		InstanceID:        instanceID,
		BinaryVersion:     d.binaryVersion,
		SchemaVersion:     store.SchemaVersion,
		DaemonStartedAtMS: time.Now().UnixMilli(),
		Logger:            d.log.Logger(),
		Capabilities:      d.capabilities,
		ConfigRevision:    d.configRevision,
		ExecuteTask: func(tctx context.Context, task contract.Task) contract.TaskResult {
			return d.executeTask(tctx, task, rec)
		},
		StillEnrolled: func() bool {
			if _, err := central.LoadState(dir); err != nil {
				return false
			}
			_, err := central.LoadIdentity(dir)
			return err == nil
		},
	})
	if err != nil {
		recCancel()
		<-recDone
		d.log.Logger().Warn("central: could not start sync", "err", err.Error())
		return nil
	}
	syncCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go d.conRecover("central sync", func() {
		defer close(done)
		runner.Run(syncCtx)
	})
	d.log.Logger().Info("central: sync started", "central", st.CentralURL, "node_id", st.NodeID)
	return func() {
		cancel()
		<-done
		recCancel()
		<-recDone
	}
}
