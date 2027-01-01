package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/mirlum/scout-contract/contract"

	"github.com/mirlum/scout/internal/central"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
)

func centralDiagnostic(err error, centralURL string) string {
	var apiErr *central.APIError
	if errors.As(err, &apiErr) {
		msg := fmt.Sprintf("central rejected the signed request (HTTP %d", apiErr.StatusCode)
		if apiErr.Code != "" {
			msg += ", " + string(apiErr.Code)
		}
		msg += ")"
		if hint := centralErrorHint(err); hint != "" {
			msg += ": " + hint
		} else if apiErr.Message != "" {
			msg += ": " + apiErr.Message
		}
		return msg
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("central did not respond at %s within the probe timeout", centralURL)
	}
	return fmt.Sprintf("central unreachable at %s: %v", centralURL, err)
}

func buildDoctorHeartbeat(ctx context.Context, st *store.Store, cfg config.Config, now time.Time) (contract.HeartbeatRequest, error) {
	var summary store.OutboxSummary
	var lastSample *int64
	if st != nil {
		var err error
		summary, err = st.OutboxSummary(ctx)
		if err != nil {
			return contract.HeartbeatRequest{}, err
		}
		lastSample, _ = st.LastSampleAt(ctx)
	}
	outbox := contract.OutboxState{
		OldestPendingID: summary.OldestPendingID, NewestAssignedID: summary.NewestAssignedID,
		PendingCount: summary.PendingCount,
	}
	for _, g := range summary.Discarded {
		outbox.Discarded = append(outbox.Discarded, contract.DiscardedRange{
			From: g.From, To: g.To, Reason: g.Reason, DiscardedAtMS: g.DiscardedAt,
		})
	}
	caps := cfg.Capabilities()
	if caps == nil {
		caps = []contract.TaskCapability{}
	}
	hb := contract.HeartbeatRequest{
		BinaryVersion: Version, SchemaVersion: store.SchemaVersion, WireVersion: contract.WireVersion,
		DaemonStartedAtMS: now.UnixMilli(), LastSampleAtMS: lastSample, Outbox: outbox,
		Capabilities: caps, ConfigRevision: cfg.Revision(),
	}
	if err := hb.Validate(); err != nil {
		return contract.HeartbeatRequest{}, err
	}
	return hb, nil
}

// checkCentral reports enrollment, key, allowlist, backlog and a signed
// connectivity/auth probe against the central. It never prints credentials
// (there is no token stored; the node key never leaves its file).
func checkCentral(ctx context.Context, b *checkBuilder, ps paths.PathSet, cfg config.Config, st *store.Store, now time.Time) {
	g := "central"
	dir := filepath.Join(ps.Datadir, central.DirName)

	state, err := central.LoadState(dir)
	if err != nil {
		if central.IsNotEnrolled(err) {
			b.add(g, "enrollment", CheckINFO, "not enrolled (optional: `scout central enroll --url <url> --token <token>`)")
			if len(cfg.Central.Tasks) == 0 {
				b.add(g, "task allowlist", CheckINFO, "empty (no remote tasks enabled)")
			} else {
				b.add(g, "task allowlist", CheckINFO, fmt.Sprintf("%d task capability(ies) configured; remote execution waits for enrollment", len(cfg.Capabilities())))
			}
			return
		}
		b.add(g, "enrollment", CheckFAIL, "enrollment state unreadable: "+err.Error())
		return
	}
	b.add(g, "enrollment", CheckOK, fmt.Sprintf("node_id=%s tenant=%s group=%s central=%s (wire v%d)",
		state.NodeID, state.TenantID, state.GroupID, state.CentralURL, state.WireVersion))

	if len(cfg.Central.Tasks) == 0 {
		b.add(g, "task allowlist", CheckINFO, "empty (no remote tasks enabled; heartbeat advertises none)")
	} else {
		parts := make([]string, 0, len(cfg.Capabilities()))
		for _, c := range cfg.Capabilities() {
			parts = append(parts, fmt.Sprintf("%s@%d", c.Type, c.Version))
		}
		b.add(g, "task allowlist", CheckOK, "enabled: "+strings.Join(parts, ", "))
	}

	id, idErr := central.LoadIdentity(dir)
	if idErr != nil {
		b.add(g, "node key", CheckFAIL, "node key unreadable: "+idErr.Error())
	} else {
		b.add(g, "node key", CheckOK, fmt.Sprintf("Ed25519 key %s present at %s", id.KeyID, central.IdentityPath(dir)))
		if ok, detail := keyPermsOK(central.IdentityPath(dir)); ok {
			b.add(g, "node key permissions", CheckOK, detail)
		} else {
			b.add(g, "node key permissions", CheckWARN, detail)
		}
	}

	// Buffer-side backlog and instance, when a current buffer exists.
	instanceID := ""
	if st == nil {
		b.add(g, "buffer", CheckINFO, "no buffer yet: instance/outbox/task stats and the connectivity probe wait for the first `scout watch`")
	} else {
		if iid, ierr := st.InstanceID(); ierr == nil {
			instanceID = iid
			b.add(g, "instance", CheckOK, "buffer instance_id="+iid)
		} else {
			b.add(g, "instance", CheckWARN, "buffer has no instance_id: "+ierr.Error())
		}
		if sum, serr := st.OutboxSummary(ctx); serr != nil {
			b.add(g, "outbox", CheckWARN, serr.Error())
		} else {
			detail := fmt.Sprintf("%d pending item(s), newest assigned %s", sum.PendingCount, fmtOptionalID(sum.NewestAssignedID))
			if len(sum.Discarded) > 0 {
				b.add(g, "outbox", CheckWARN, detail+fmt.Sprintf("; %d discarded range(s) not yet confirmed by the central (reported in every heartbeat)",
					len(sum.Discarded)))
			} else {
				b.add(g, "outbox", CheckOK, detail+"; no unconfirmed discarded ranges")
			}
		}
		if ts, terr := st.TaskInboxStats(ctx); terr != nil {
			b.add(g, "task inbox", CheckINFO, "no task inbox statistics available: "+terr.Error())
		} else {
			state := CheckOK
			if ts.PendingUpload > 0 || ts.Received+ts.Executing > 0 {
				state = CheckWARN
			}
			b.add(g, "task inbox", state, fmt.Sprintf("%d runnable, %d result(s) pending upload, %d done, %d rejected",
				ts.Received+ts.Executing, ts.PendingUpload, ts.Done, ts.Rejected))
		}
	}

	if idErr != nil {
		b.add(g, "connectivity", CheckINFO, "not probed (node key unreadable)")
		return
	}
	if instanceID == "" {
		b.add(g, "connectivity", CheckINFO, "not probed yet: no buffer instance_id (start `scout watch` once)")
		return
	}
	hb, herr := buildDoctorHeartbeat(ctx, st, cfg, now)
	if herr != nil {
		b.add(g, "connectivity", CheckWARN, "could not build the signed heartbeat probe: "+herr.Error())
		return
	}
	client, cerr := central.NewClient(state.CentralURL, id, httpClientForCentral(6*time.Second))
	if cerr != nil {
		b.add(g, "connectivity", CheckFAIL, cerr.Error())
		return
	}
	stateCopy := state
	resp, herr := client.Heartbeat(ctx, &stateCopy, hb, instanceID)
	if herr != nil {
		b.add(g, "connectivity", CheckFAIL, centralDiagnostic(herr, state.CentralURL))
		b.add(g, "clock skew", CheckINFO, "not measured (no valid response)")
		return
	}
	b.add(g, "connectivity", CheckOK, fmt.Sprintf("central reachable at %s; signed heartbeat accepted", state.CentralURL))
	skewMS := resp.ServerTimeMS - time.Now().UnixMilli()
	abs := skewMS
	sign := ""
	if abs < 0 {
		abs = -abs
		sign = "-"
	}
	detail := fmt.Sprintf("local clock differs from central by %s%dms (signing window +/-%dms)", sign, abs, contract.SignatureWindowMS)
	switch {
	case abs > contract.SignatureWindowMS:
		b.add(g, "clock skew", CheckFAIL, detail+" — outside the signing window: fix the system clock")
	case abs > 60_000:
		b.add(g, "clock skew", CheckWARN, detail+" — acceptable but close to the window; consider fixing the clock")
	default:
		b.add(g, "clock skew", CheckOK, detail)
	}
}

func fmtOptionalID(p *uint64) string {
	if p == nil {
		return "—"
	}
	return fmt.Sprint(*p)
}
