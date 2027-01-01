package cli

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/mirlum/scout/internal/central"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
)

// newCentralCmd groups the opt-in, outbound-only central commands. It never
// opens a listening socket except the explicit development simulator, which
// only binds loopback.
func newCentralCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "central",
		Short: "Enroll this node with a Scout central (opt-in, outbound only)",
	}
	cmd.AddCommand(newCentralEnrollCmd(), newCentralStatusCmd(), newCentralLeaveCmd(), newCentralSimulateCmd())
	return cmd
}

func newCentralEnrollCmd() *cobra.Command {
	var (
		url     string
		token   string
		replace bool
	)
	cmd := &cobra.Command{
		Use:   "enroll",
		Short: "Enroll this node with a central using a one-time token",
		RunE: func(cmd *cobra.Command, args []string) error {
			if url == "" {
				return errors.New("central enroll: --url is required")
			}
			if token == "" {
				return errors.New("central enroll: --token is required")
			}
			ps, err := paths.Default()
			if err != nil {
				return fmt.Errorf("central enroll: resolving user paths: %w", err)
			}
			dir := filepath.Join(ps.Datadir, central.DirName)
			if _, err := central.LoadState(dir); err == nil && !replace {
				return fmt.Errorf("central enroll: node is already enrolled (state in %s); use --replace to enroll again", dir)
			} else if err != nil && !central.IsNotEnrolled(err) {
				return fmt.Errorf("central enroll: %w", err)
			}
			id, created, err := central.LoadOrCreateIdentity(dir)
			if err != nil {
				return fmt.Errorf("central enroll: %w", err)
			}
			client, err := central.NewClient(url, id, &http.Client{Timeout: 20 * time.Second})
			if err != nil {
				return fmt.Errorf("central enroll: %w", err)
			}
			// instance_id is optional at enrollment. If a (schema 1.9) buffer
			// already exists, send its stable instance_id; otherwise the
			// central binds the instance on the first heartbeat.
			instanceID := ""
			if b, berr := store.Open(ps.Buffer, store.ModeReadOnly); berr == nil {
				if id, ierr := b.InstanceID(); ierr == nil {
					instanceID = id
				}
				_ = b.Close()
			}
			st, err := client.Enroll(cmd.Context(), central.EnrollOptions{
				Token:         token,
				InstanceID:    instanceID,
				BinaryVersion: Version,
				SchemaVersion: store.SchemaVersion,
			})
			if err != nil {
				return fmt.Errorf("central enroll: %w", withCentralHint(err))
			}
			if err := central.SaveState(dir, st); err != nil {
				return fmt.Errorf("central enroll: %w", err)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "enrolled node_id=%s tenant=%s group=%s\n", st.NodeID, st.TenantID, st.GroupID)
			fmt.Fprintf(out, "central: %s\n", st.CentralURL)
			fmt.Fprintf(out, "wire_version: %d heartbeats every %dms\n", st.WireVersion, st.HeartbeatIntervalMS)
			fmt.Fprintf(out, "node key: %s (%s)\n", central.IdentityPath(dir), keyState(created))
			fmt.Fprintf(out, "state: %s\n", central.StatePath(dir))
			return nil
		},
	}
	cmd.Flags().StringVar(&url, "url", "", "central base URL (https, or http on loopback for development)")
	cmd.Flags().StringVar(&token, "token", "", "one-time enrollment token (never stored or printed)")
	cmd.Flags().BoolVar(&replace, "replace", false, "replace an existing enrollment state (uses the same node key; the central issues a new node_id)")
	return cmd
}

func keyState(created bool) string {
	if created {
		return "new"
	}
	return "existing"
}

func newCentralSimulateCmd() *cobra.Command {
	var (
		addr     string
		token    string
		tenantID string
		groupID  string
		tokenTTL time.Duration
	)
	cmd := &cobra.Command{
		Use:   "simulate",
		Short: "Development-only fake central on loopback (enrollment + heartbeat)",
		RunE: func(cmd *cobra.Command, args []string) error {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return fmt.Errorf("central simulate: invalid --addr: %w", err)
			}
			if !isLoopbackListenHost(host) {
				return fmt.Errorf("central simulate: --addr must bind a loopback host (got %q)", host)
			}
			if token == "" {
				var b [16]byte
				if _, err := rand.Read(b[:]); err != nil {
					return fmt.Errorf("central simulate: generating token: %w", err)
				}
				token = "sim_" + hex.EncodeToString(b[:])
			}
			opts := central.SimulatorOptions{Token: token, TenantID: tenantID, GroupID: groupID}
			if tokenTTL > 0 {
				opts.TokenExpiresAtMS = time.Now().Add(tokenTTL).UnixMilli()
			}
			sim, err := central.NewSimulator(opts)
			if err != nil {
				return fmt.Errorf("central simulate: %w", err)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "simulated central listening on http://%s\n", addr)
			fmt.Fprintf(out, "enrollment token (single use): %s\n", token)
			fmt.Fprintf(out, "enroll a node with: scout central enroll --url http://%s --token %s\n", addr, token)
			srv := &http.Server{Addr: addr, Handler: sim, ReadHeaderTimeout: 10 * time.Second}
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return fmt.Errorf("central simulate: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:8787", "loopback listen address")
	cmd.Flags().StringVar(&token, "token", "", "one-time enrollment token (random if empty)")
	cmd.Flags().StringVar(&tenantID, "tenant", "tenant_sim", "tenant id returned at enrollment")
	cmd.Flags().StringVar(&groupID, "group", "group_sim", "group id returned at enrollment")
	cmd.Flags().DurationVar(&tokenTTL, "token-ttl", 0, "token lifetime (0 = no expiry)")
	return cmd
}

func isLoopbackListenHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
