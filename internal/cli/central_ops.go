package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mirlum/scout-contract/contract"

	"github.com/mirlum/scout/internal/central"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
)

type centralStatusInfo struct {
	Enrolled            bool                      `json:"enrolled"`
	CentralURL          string                    `json:"central_url,omitempty"`
	NodeID              string                    `json:"node_id,omitempty"`
	TenantID            string                    `json:"tenant_id,omitempty"`
	GroupID             string                    `json:"group_id,omitempty"`
	WireVersion         int                       `json:"wire_version,omitempty"`
	EnrolledAtMS        int64                     `json:"enrolled_at_ms,omitempty"`
	HeartbeatIntervalMS int64                     `json:"heartbeat_interval_ms,omitempty"`
	DedupeWindowMS      int64                     `json:"dedupe_window_ms,omitempty"`
	MinScoutVersion     string                    `json:"min_scout_version,omitempty"`
	NodeKeyID           string                    `json:"node_key_id,omitempty"`
	InstanceID          string                    `json:"instance_id,omitempty"`
	ConfigRevision      uint64                    `json:"config_revision"`
	EnabledTasks        []contract.TaskCapability `json:"enabled_tasks"`
	OutboxPending       int                       `json:"outbox_pending"`
	DiscardedRanges     int                       `json:"discarded_ranges_unconfirmed"`
	TasksRunnable       int                       `json:"tasks_runnable"`
	TasksPendingUpload  int                       `json:"task_results_pending_upload"`
}

func gatherCentralStatus(ctx context.Context, ps paths.PathSet, cfg config.Config) centralStatusInfo {
	info := centralStatusInfo{
		ConfigRevision: cfg.Revision(),
		EnabledTasks:   cfg.Capabilities(),
	}
	if info.EnabledTasks == nil {
		info.EnabledTasks = []contract.TaskCapability{}
	}
	dir := filepath.Join(ps.Datadir, central.DirName)
	if st, err := central.LoadState(dir); err == nil {
		info.Enrolled = true
		info.CentralURL = st.CentralURL
		info.NodeID = st.NodeID
		info.TenantID = st.TenantID
		info.GroupID = st.GroupID
		info.WireVersion = st.WireVersion
		info.EnrolledAtMS = st.EnrolledAtMS
		info.HeartbeatIntervalMS = st.HeartbeatIntervalMS
		info.DedupeWindowMS = st.DedupeWindowMS
		info.MinScoutVersion = st.MinScoutVersion
	}
	if id, err := central.LoadIdentity(dir); err == nil {
		info.NodeKeyID = id.KeyID
	}
	if b, err := store.Open(ps.Buffer, store.ModeReadOnly); err == nil {
		defer b.Close()
		if iid, err := b.InstanceID(); err == nil {
			info.InstanceID = iid
		}
		if sum, err := b.OutboxSummary(ctx); err == nil {
			info.OutboxPending = sum.PendingCount
			info.DiscardedRanges = len(sum.Discarded)
		}
		if ts, err := b.TaskInboxStats(ctx); err == nil {
			info.TasksRunnable = ts.Received + ts.Executing
			info.TasksPendingUpload = ts.PendingUpload
		}
	}
	return info
}

func writeCentralStatusText(w io.Writer, s centralStatusInfo) {
	if !s.Enrolled {
		fmt.Fprintln(w, "central: not enrolled (run `scout central enroll --url <url> --token <token>`)")
	} else {
		fmt.Fprintf(w, "central: %s (wire v%d)\n", s.CentralURL, s.WireVersion)
		fmt.Fprintf(w, "node_id: %s tenant: %s group: %s\n", s.NodeID, s.TenantID, s.GroupID)
		if s.EnrolledAtMS > 0 {
			fmt.Fprintf(w, "enrolled_at: %s\n", time.UnixMilli(s.EnrolledAtMS).UTC().Format(time.RFC3339))
		}
		fmt.Fprintf(w, "heartbeat: every %dms; min Scout version: %s; dedupe window: %d day(s)\n",
			s.HeartbeatIntervalMS, s.MinScoutVersion, s.DedupeWindowMS/(24*3600*1000))
	}
	if s.NodeKeyID != "" {
		fmt.Fprintf(w, "node key_id: %s\n", s.NodeKeyID)
	}
	if s.InstanceID != "" {
		fmt.Fprintf(w, "buffer instance_id: %s\n", s.InstanceID)
	} else if s.Enrolled {
		fmt.Fprintln(w, "buffer instance_id: (no buffer yet)")
	}
	taskList := "none"
	if len(s.EnabledTasks) > 0 {
		parts := make([]string, 0, len(s.EnabledTasks))
		for _, c := range s.EnabledTasks {
			parts = append(parts, fmt.Sprintf("%s@%d", c.Type, c.Version))
		}
		taskList = strings.Join(parts, ", ")
	}
	fmt.Fprintf(w, "task allowlist: %s (config revision %d)\n", taskList, s.ConfigRevision)
	if s.Enrolled {
		fmt.Fprintf(w, "outbox: %d pending, %d discarded range(s) unconfirmed; task inbox: %d runnable, %d result(s) pending upload\n",
			s.OutboxPending, s.DiscardedRanges, s.TasksRunnable, s.TasksPendingUpload)
	}
}

func newCentralStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show local central enrollment, allowlist and sync backlog",
		RunE: func(cmd *cobra.Command, args []string) error {
			ps, cfg, err := resolvePathsAndConfig(cmd)
			if err != nil {
				return fmt.Errorf("central status: %w", err)
			}
			info := gatherCentralStatus(cmd.Context(), ps, cfg)
			out := cmd.OutOrStdout()
			if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(info)
			}
			writeCentralStatusText(out, info)
			return nil
		},
	}
	return cmd
}

func newCentralLeaveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "leave",
		Short: "Remove this node's central credential and node key (buffer is kept)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ps, err := paths.Default()
			if err != nil {
				return fmt.Errorf("central leave: resolving user paths: %w", err)
			}
			dir := filepath.Join(ps.Datadir, central.DirName)
			// State first: a running daemon's sync loops check the state file
			// and stop before sending anything else.
			pathsToRemove := []string{central.StatePath(dir), central.IdentityPath(dir)}
			var removed []string
			for _, p := range pathsToRemove {
				if _, statErr := os.Stat(p); errors.Is(statErr, os.ErrNotExist) {
					continue
				} else if statErr != nil {
					return fmt.Errorf("central leave: inspecting %s: %w", p, statErr)
				}
				if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("central leave: removing %s: %w", p, err)
				}
				removed = append(removed, filepath.Base(p))
			}
			out := cmd.OutOrStdout()
			if len(removed) == 0 {
				fmt.Fprintln(out, "central: not enrolled (nothing to remove)")
				return nil
			}
			fmt.Fprintf(out, "left central: removed %s (enrollment state and node key)\n", strings.Join(removed, ", "))
			fmt.Fprintf(out, "buffer preserved: %s\n", ps.Buffer)
			fmt.Fprintln(out, "note: the central may still list this node; revoke/remove it there if needed (leaving locally does not revoke it).")
			return nil
		},
	}
}

// centralErrorHint turns a central API error into an actionable hint. The
// message never includes tokens or secrets.
func centralErrorHint(err error) string {
	var apiErr *central.APIError
	if !errors.As(err, &apiErr) {
		if errors.Is(err, context.DeadlineExceeded) {
			return "the central did not respond in time; check connectivity and retry"
		}
		return ""
	}
	switch apiErr.Code {
	case contract.CodeEnrollTokenExpired:
		return "the enrollment token has expired: ask the central operator for a new one"
	case contract.CodeEnrollTokenUsed:
		return "the enrollment token was already used: request a new one"
	case contract.CodeEnrollTokenInvalid:
		return "the enrollment token is not valid for this central: check the URL and token"
	case contract.CodeTimestampOutOfWindow:
		return "local clock differs from the central by more than the +/-300s signing window: fix the system clock"
	case contract.CodeNonceReused:
		return "the central rejected a replayed request: retry; if it persists, check the system clock"
	case contract.CodeSignatureInvalid:
		return "the central rejected the request signature: check the node key/time; re-enroll if it persists"
	case contract.CodeWireVersionUnsupported:
		return "this Scout binary does not speak the central's wire version: update Scout (or the central)"
	case contract.CodeNodeRevoked, contract.CodeKeyRevoked, contract.CodeKeyUnknown:
		return "the node or its key is revoked/unknown in the central: request a new enrollment token and run `scout central enroll --replace`"
	case contract.CodeInstanceSuperseded:
		return "another buffer instance superseded this one: this instance stops syncing"
	case contract.CodeRateLimited:
		return "the central is rate limiting this node: retry later"
	case contract.CodeUnavailable, contract.CodeInternalError:
		return "the central is temporarily unavailable: retry later"
	}
	return ""
}

func withCentralHint(err error) error {
	if hint := centralErrorHint(err); hint != "" {
		return fmt.Errorf("%w (%s)", err, hint)
	}
	return err
}

// httpClientForCentral is shared by the CLI commands that contact the central.
func httpClientForCentral(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout}
}
