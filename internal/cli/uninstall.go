// `scout uninstall` (Option A: the binary IS the installer — and also
// its uninstaller). Reverts exactly what `install` did, in order:
// daemon (ProbeLock C2 WITHOUT taking the lock; holder validation — never
// kill an arbitrary PID) → user autostart → user PATH (ONLY the binary's
// folder) → copied binary → data. Idempotent (no previous install → clear
// message, exit 0) and by default KEEPS datadir+config (and hash.key, R8);
// with --purge-data it deletes them after printing the R8 warning and
// requiring confirmation.
package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/mirlum/scout/internal/central"
	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/daemon"
	"github.com/mirlum/scout/internal/paths"
	"github.com/spf13/cobra"
)

// UninstallOptions parameterizes `scout uninstall`.
type UninstallOptions struct {
	PurgeData bool   // delete datadir+config (hash.key included) — requires confirmation or --yes
	Yes       bool   // confirmation for scripts (non-interactive)
	TaskName  string // the scheduled task's name (Windows; hidden: tests)
	JSON      bool
}

func newUninstallCmd() *cobra.Command {
	var opts UninstallOptions
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Uninstall scout: stops the daemon, removes autostart/PATH/binary; data kept unless --purge-data",
		Long: `Uninstalls scout in order (idempotent: no previous install → clear message, exit 0):

  1. Stops the daemon if it runs (ProbeLock C2 WITHOUT taking the lock; it
     validates that the holder is a scout process before signaling — never
     kills an arbitrary PID).
  2. Removes the user's autostart (task / systemd unit / LaunchAgent).
  3. Removes from the user's PATH ONLY the binary's folder.
  4. Deletes the copied binary (scout-bin folder / ~/.local/bin/scout).
     If the uninstall runs FROM that same binary on Windows, it moves it aside
     to <binary>.old (Windows does not allow deleting the running image); the
     residue is unlocked when the process ends and the next
     install/uninstall deletes it.
  5. Data: by default KEEPS datadir+config (and hash.key) and prints the path.
     With --purge-data it deletes them: it prints the R8 warning FIRST
     (deleting hash.key breaks project_hash correlation IRREVERSIBLY) and
     requires interactive confirmation ('y') or --yes for scripts.`,
		RunE: func(c *cobra.Command, args []string) error {
			opts.JSON, _ = c.Flags().GetBool("json")
			// uninstall does not load config (D8): auto mode with the root's
			// --color flag (the UNIQUE color mechanism, color.go).
			setupColorMode(c, config.Config{}, os.Stdout)
			steps, err := runUninstall(opts, c.InOrStdin(), os.Stdout)
			renderSteps(os.Stdout, "uninstall", steps, opts.JSON, err != nil)
			return err
		},
	}
	cmd.Flags().BoolVar(&opts.PurgeData, "purge-data", false, "also delete datadir+config (hash.key included — R8 warning; requires confirmation or --yes)")
	cmd.Flags().BoolVar(&opts.Yes, "yes", false, "confirm --purge-data without a prompt (for scripts)")
	cmd.Flags().StringVar(&opts.TaskName, "task-name", "scout", "the scheduled task's name (hidden; for tests)")
	_ = cmd.Flags().MarkHidden("task-name")
	return cmd
}

// runUninstall reverts the installation (exit 3 if something critical was
// left unresolved, §7; the steps are idempotent).
func runUninstall(opts UninstallOptions, in io.Reader, out io.Writer) ([]Check, error) {
	b := &checkBuilder{}
	g := "uninstall"

	ps, err := paths.Default()
	if err != nil {
		return nil, fmt.Errorf("uninstall: resolving user paths: %w", err)
	}
	dir, dest, err := installDest()
	if err != nil {
		return nil, err
	}

	// Residue of a previous self-delete (Windows: the uninstall run from
	// the binary itself moves it aside as <dest>.old): the process that
	// locked it already ended, so here it CAN be deleted.
	if cleaned := cleanStaleBinary(dest); cleaned != "" {
		b.add(g, "binary (residue)", CheckOK, cleaned)
	}

	// Idempotent: no previous install → clear message, exit 0 (not an error).
	if nothingInstalled(ps, dest, dir, opts.TaskName) {
		b.add(g, "install", CheckINFO, "no scout install for this user: nothing to uninstall (exit 0)")
		b.add(g, "data", CheckINFO, fmt.Sprintf("datadir %s and config %s left undeleted (use --purge-data if you want to clean them)", ps.Datadir, ps.ConfigDir))
		return b.checks, nil
	}

	// 1) running daemon → graceful shutdown (with holder validation).
	stopDaemonStep(b, ps, dest)

	// 2) the user's autostart.
	autostartRemove(b, opts.TaskName)

	// 3) the user's PATH: ONLY the binary's folder.
	removed, detail, err := userPathRemove(dir)
	if err != nil {
		// checkBuilder.add ALREADY increments b.fails on CheckFAIL (doctor.go):
		// do not duplicate the count (exit 3 does not change).
		b.add(g, "user PATH", CheckFAIL, err.Error())
	} else if removed {
		b.add(g, "user PATH", CheckOK, detail)
	} else {
		b.add(g, "user PATH", CheckINFO, detail)
	}

	// 4) the copied binary.
	removeBinaryStep(b, dest)

	// 5) data (default: keep; --purge-data: R8 + confirmation).
	if err := dataStep(b, opts, in, out, ps); err != nil {
		return b.checks, err
	}

	// §7: exit 3 only if something critical was left unresolved.
	if b.fails > 0 {
		return b.checks, ErrExit3
	}
	return b.checks, nil
}

// nothingInstalled reports whether there is NO scout installed for this
// user (lock, autostart, PATH, binary, data) — idempotent uninstall.
func nothingInstalled(ps paths.PathSet, dest, dir, taskName string) bool {
	if fileExists(dest) || dirExists(ps.Datadir) || dirExists(ps.ConfigDir) {
		return false
	}
	if probe, err := daemon.ProbeLock(ps.DaemonLock); err != nil || probe.Exists {
		return false
	}
	if autostartPresent(taskName) {
		return false
	}
	if userPathHas(dir) {
		return false
	}
	return true
}

// ---------------------------------------------------------------- daemon stop

// stopDaemonStep stops the daemon if it runs: ProbeLock WITHOUT taking the
// lock (C2), holder validation (NEVER kill an arbitrary PID) and graceful
// shutdown with verification that the lock was released.
func stopDaemonStep(b *checkBuilder, ps paths.PathSet, dest string) {
	g := "uninstall"
	probe, err := daemon.ProbeLock(ps.DaemonLock)
	if err != nil {
		b.add(g, "daemon (C2)", CheckWARN, "lock probe not available: "+err.Error()+" — check by hand with `scout status`")
		return
	}
	if !probe.Running() {
		if probe.Exists {
			b.add(g, "daemon (C2)", CheckOK, "lock with no live holder (orphan): the kernel already released it — nothing to stop")
		} else {
			b.add(g, "daemon (C2)", CheckOK, "the daemon was not running")
		}
		return
	}
	pid := probe.HolderPID
	if pid <= 0 || !holderIsScout(pid, probe.HolderCreateMS, dest) {
		b.add(g, "daemon (C2)", CheckFAIL, fmt.Sprintf(
			"PID %d holds the lock but could NOT be validated as a scout process: NOT signaled (never an arbitrary PID) — stop it manually and retry", pid))
		return
	}
	// Graceful shutdown first; force only if it did not release the lock.
	_ = stopDaemonPID(pid) // the lock's poll decides the result, not the call
	if pollLockReleased(ps.DaemonLock, 3*time.Second) {
		b.add(g, "daemon (C2)", CheckOK, fmt.Sprintf("daemon stopped with graceful shutdown (PID %d; lock released, verified by the C2 probe)", pid))
		return
	}
	if err := forceKillDaemonPID(pid); err != nil {
		b.add(g, "daemon (C2)", CheckFAIL, fmt.Sprintf("the daemon (PID %d) did not release the lock after the forced retry: %v", pid, err))
		return
	}
	if pollLockReleased(ps.DaemonLock, 5*time.Second) {
		b.add(g, "daemon (C2)", CheckOK, fmt.Sprintf("daemon stopped (PID %d; graceful was not enough → forced signal; lock released and verified)", pid))
		return
	}
	b.add(g, "daemon (C2)", CheckFAIL, fmt.Sprintf("PID %d still holds the lock after the signal: stop it manually", pid))
}

// pollLockReleased probes until the lock becomes free (the kernel releases
// it when the process dies, C2) or the timeout runs out.
func pollLockReleased(path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		probe, err := daemon.ProbeLock(path)
		if err == nil && !probe.Running() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// holderIsScout validates that the lock's holder IS a scout
// process — Task 6 (req 2): holder's name/exe + the lock's create_time
// (a PID reused by another program does NOT pass the creation-time
// comparison) — without positive verification NEVER signal (never kill
// an arbitrary PID). dest is the installed exe ("" = name + current exe only).
func holderIsScout(pid int, createMS int64, dest string) bool {
	if dest != "" {
		if ok, _ := daemon.HolderMatches(pid, createMS, dest); ok {
			return true
		}
	}
	if self, err := selfExePath(); err == nil {
		if ok, _ := daemon.HolderMatches(pid, createMS, self); ok {
			return true
		}
	}
	if ok, _ := daemon.HolderMatches(pid, createMS, ""); ok {
		return true
	}
	return false
}

// ---------------------------------------------------------------- binary

// removeBinaryFile is os.Remove, injectable for tests: on Windows the OS
// denies deleting the running image ("Access is denied") and the mutation
// test simulates that semantics without needing a real process running from
// the file.
var removeBinaryFile = os.Remove

// staleSelfSuffix names the moved-aside binary when the uninstall runs FROM
// the installed binary itself (Windows does not allow deleting the running image).
const staleSelfSuffix = ".old"

// renameBinaryFile is os.Rename, injectable for tests (the failure path of
// renaming the running binary).
var renameBinaryFile = os.Rename

// selfRunningFrom reports whether the binary installed at dest IS this
// process (os.Executable resolved). Without this, `uninstall` executed from
// the installed binary tried to delete itself and failed with "Access is
// denied". Requires dest to EXIST: without a file it cannot be the running
// image.
func selfRunningFrom(dest string) bool {
	if dest == "" || !fileExists(dest) {
		return false
	}
	self, err := selfExePath()
	if err != nil || self == "" {
		return false
	}
	if same, err := sameResolvedPath(self, dest); err == nil && same {
		return true
	}
	return samePathFold(self, dest)
}

// removeBinaryStep deletes the copied binary (and its folder if it ended up
// empty AND is scout's EXCLUSIVE folder — NEVER a shared folder like
// ~/.local/bin with other tools). If the uninstall runs FROM that same
// binary on Windows, it moves it aside with rename and leaves the deletion
// deferred (see removeRunningBinaryWindows).
func removeBinaryStep(b *checkBuilder, dest string) {
	g := "uninstall"
	if !fileExists(dest) {
		b.add(g, "binary", CheckINFO, "no binary at "+dest+" (idempotent)")
		return
	}
	if runtime.GOOS == "windows" && selfRunningFrom(dest) {
		removeRunningBinaryWindows(b, dest)
		return
	}
	if err := removeBinaryFile(dest); err != nil {
		b.add(g, "binary", CheckFAIL, fmt.Sprintf("could not delete %s: %v — another process has it open: close it and retry", dest, err))
		return
	}
	b.add(g, "binary", CheckOK, "binary deleted: "+dest+removeEmptyOwnedInstallDir(dest))
}

// removeRunningBinaryWindows resolves the self-delete on Windows: the OS does
// not allow deleting the running process's image but DOES allow renaming it.
// It is moved aside to <dest>.old and the deletion is deferred (the file
// stays locked until this process ends; the next install/uninstall cleans
// it). Windows does NOT overwrite on rename: if <dest>.old still exists
// (residue locked by another process) a unique per-PID name is used instead
// of failing.
func removeRunningBinaryWindows(b *checkBuilder, dest string) {
	g := "uninstall"
	// Residues of previous attempts (those files are NO LONGER the running
	// image; if any is still locked it is left for the next start).
	if detail := cleanStaleBinary(dest); detail != "" {
		b.add(g, "binary (residue)", CheckOK, detail)
	}
	stale := dest + staleSelfSuffix
	if fileExists(stale) {
		stale = fmt.Sprintf("%s%s-%d", dest, staleSelfSuffix, os.Getpid())
	}
	if err := renameBinaryFile(dest, stale); err != nil {
		b.add(g, "binary", CheckFAIL, fmt.Sprintf("could not move aside the running binary %s: %v — run `scout uninstall` from ANOTHER copy of the binary", dest, err))
		return
	}
	if err := removeBinaryFile(stale); err == nil {
		b.add(g, "binary", CheckOK, "binary deleted: "+dest+removeEmptyOwnedInstallDir(dest)+" (the running image was moved aside before deleting)")
		return
	}
	// Windows keeps the renamed image locked until the process exits.
	b.add(g, "binary", CheckOK, fmt.Sprintf("binary moved aside to %s: Windows does not allow deleting the running image; it is unlocked when this process ends and the next `install`/`uninstall` deletes it", stale))
}

// removeEmptyOwnedInstallDir removes the binary's folder ONLY if it ended
// up empty AND it is scout's EXCLUSIVE folder: %LOCALAPPDATA%\scout-bin
// on Windows. On POSIX dest lives in ~/.local/bin, shared with other
// tools: it is NEVER deleted (§1.4).
func removeEmptyOwnedInstallDir(dest string) string {
	if runtime.GOOS != "windows" {
		return ""
	}
	installDir, _, err := installDest()
	if err != nil {
		return ""
	}
	dir := filepath.Dir(dest)
	if !samePathFold(dir, installDir) {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		return ""
	}
	if err := os.Remove(dir); err != nil {
		return ""
	}
	return "; folder " + dir + " deleted (it was empty)"
}

// cleanStaleBinary deletes the residues of a previous self-delete
// (<dest>.old and <dest>.old-<pid>). It is called when install/uninstall
// starts: by then the process that locked them has already ended. Returns
// the detail if it deleted something ("" if nothing, including if they are
// still locked).
func cleanStaleBinary(dest string) string {
	dir := filepath.Dir(dest)
	prefix := filepath.Base(dest) + staleSelfSuffix
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var removed []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if err := removeBinaryFile(p); err == nil {
			removed = append(removed, p)
		}
	}
	if len(removed) == 0 {
		return ""
	}
	detail := "residue of a previous uninstall deleted: " + strings.Join(removed, ", ")
	return detail + removeEmptyOwnedInstallDir(dest)
}

// ---------------------------------------------------------------- data (R8)

// dataStep applies the uninstall's data policy: by default KEEPS
// datadir+config (and hash.key); with --purge-data it prints the R8
// warning FIRST and requires interactive confirmation or --yes.
func dataStep(b *checkBuilder, opts UninstallOptions, in io.Reader, out io.Writer, ps paths.PathSet) error {
	g := "uninstall"
	if !opts.PurgeData {
		b.add(g, "data", CheckINFO, fmt.Sprintf("KEPT (default): datadir=%s · config=%s — hash.key is kept (R8: project_hash correlation stays intact); node key and central enrollment (if any) are kept too, so reinstalling keeps the same node identity", ps.Datadir, ps.ConfigDir))
		return nil
	}
	// R8 warning BEFORE deleting (always, even with --yes).
	fmt.Fprintln(out, "WARNING (R8): deleting hash.key breaks project_hash correlation IRREVERSIBLY — the already-persisted hashes will never correlate again with a future key (by design, the key never leaves the host).")
	if fileExists(ps.HashKey) {
		fmt.Fprintf(out, "WARNING: about to delete %s (local hash private key; never copy nor share it, §6.2).\n", ps.HashKey)
	}
	centralDir := filepath.Join(ps.Datadir, central.DirName)
	if fileExists(central.IdentityPath(centralDir)) || fileExists(central.StatePath(centralDir)) {
		fmt.Fprintln(out, "WARNING: deleting the datadir also deletes the central credential and node key — a later enrollment creates a NEW node (the previous node's history stays in the central).")
	}
	if !opts.Yes {
		if !isTTYReader(in) {
			return errors.New("uninstall: --purge-data requires interactive confirmation ('y') or the --yes flag for scripts (R8)")
		}
		fmt.Fprint(out, "Delete datadir + config dir (irreversible)? type y/N: ")
		line, _ := bufio.NewReader(in).ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			// confirmed
		default:
			b.add(g, "data", CheckINFO, "purge-data cancelled: datadir and config KEPT")
			return nil
		}
	}
	var failures []string
	for _, dir := range []string{ps.Datadir, ps.ConfigDir} {
		if err := os.RemoveAll(dir); err != nil {
			failures = append(failures, fmt.Sprintf("deleting %s: %v", dir, err))
		}
	}
	if len(failures) > 0 {
		b.add(g, "data", CheckFAIL, strings.Join(failures, "; "))
		return nil
	}
	b.add(g, "data", CheckOK, "datadir and config dir deleted (hash.key included — R8: the previous project_hash correlation became irreversible; central node key/credential deleted too: a later enrollment creates a NEW node)")
	return nil
}
