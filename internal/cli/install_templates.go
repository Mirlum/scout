package cli

// PURE templates and helpers for the per-user autostart (§1.4):
// `systemd --user` unit (Linux), LaunchAgent plist (macOS) and PATH lines
// in the shell's rc (POSIX). No build tag: the golden tests run on the
// three platforms (the real EXECUTION of systemctl/launchctl lives in the
// per-platform files and is verified by CI — [TO BE VERIFIED by CI]).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// systemdUnitContent generates the systemd --user unit (the README's
// template): ExecStart with %h (the USER's home when the unit is loaded)
// when the binary lives under home, literal path otherwise.
// Restart=on-failure + RestartSec (Task 6, req 4: SUPERVISION — if the
// daemon dies abruptly, systemd relaunches it: up to 3 retries, 5 s between
// attempts; RestartSec avoids the closed loop in the 100 ms default) +
// WantedBy default.target (the USER's session, never the system's).
func systemdUnitContent(exe, home string) string {
	ref := exeRefForUnit(exe, home)
	return fmt.Sprintf(`[Unit]
Description=Local observer for AI agents (scout)

[Service]
ExecStart=%s watch
Restart=on-failure
RestartSec=5s

[Install]
WantedBy=default.target
`, ref)
}

// exeRefForUnit: if exe hangs off home → "%h/<rel>" with POSIX slashes;
// otherwise the literal path.
func exeRefForUnit(exe, home string) string {
	if home == "" {
		return exe
	}
	rel, err := filepath.Rel(home, exe)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return exe
	}
	return "%h/" + filepath.ToSlash(rel)
}

// launchdPlistContent generates the LaunchAgent (the README's skeleton;
// Label com.scout — the plist lives in ~/Library/LaunchAgents/com.scout.plist).
// Task 6 (req 4, verified and ADJUSTED semantics): the scaffold had
// KeepAlive=<true/> — THAT repeats the job ALWAYS (even after a CLEAN
// exit: shutdown via SIGTERM), which is not restart-on-failure. The correct
// semantics is KeepAlive={SuccessfulExit=false}: launchd relaunches the daemon
// ONLY if it exited with ≠ 0 (crash, panic → exit 70) — a clean exit
// (SIGTERM/uninstall) is NOT repeated. RunAtLoad is kept (start on session
// login).
func launchdPlistContent(exe string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.scout</string>
  <key>ProgramArguments</key>
  <array>
    <string>` + xmlEscape(exe) + `</string>
    <string>watch</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key><false/>
  </dict>
</dict>
</plist>
`
}

// xmlEscape escapes the five basic XML characters (paths with & or <).
func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

// ---------------------------------------------------------------- shell rc (POSIX)

// rcLineFor: the line `install` writes into the shell's rc (POSIX) for the
// user's PATH. It carries the LITERAL directory and a "# scout" marker so
// uninstall deletes ONLY that line (never cleans the whole rc).
func rcLineFor(dir string) string {
	return fmt.Sprintf("export PATH=\"%s:$PATH\"  # scout (install)", dir)
}

// Marker accompanying EVERY line written by install (and only them): the
// deletion and detection match on MARKER + dir, never on mere containment of
// the dir (a user line mentioning the dir — alias, comment, another export
// PATH — NEVER matches).
const rcMarker = "# scout (install)"

// rcLineAnnotated: is l ONE line written by install for dir? It must carry
// the marker AND the dir.
func rcLineAnnotated(l, dir string) bool {
	return strings.Contains(l, rcMarker) && strings.Contains(l, dir)
}

// rcHasDir: is there any line written by install (marker + dir)? A user
// line mentioning the dir WITHOUT the marker does not count: install
// ignores it and adds its own (it does not treat it as already written).
func rcHasDir(lines []string, dir string) bool {
	for _, l := range lines {
		if rcLineAnnotated(l, dir) {
			return true
		}
	}
	return false
}

// rcWithLine adds the PATH line if it is not there (returns the slice and
// whether it changed). A SINGLE line with the dir + "# scout" marker: that
// way uninstall finds it and reverts it exactly (mutation-reversion).
func rcWithLine(lines []string, dir string) ([]string, bool) {
	if rcHasDir(lines, dir) {
		return lines, false
	}
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines...)
	out = append(out, rcLineFor(dir))
	return out, true
}

// rcWithoutDir removes ONLY the lines written by install (marker
// "# scout (install)" + dir; never the rest of the rc — a user line
// mentioning the dir without the marker is never deleted); returns the
// resulting slice and whether it changed.
func rcWithoutDir(lines []string, dir string) ([]string, bool) {
	if !rcHasDir(lines, dir) {
		return lines, false
	}
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if rcLineAnnotated(l, dir) {
			continue
		}
		out = append(out, l)
	}
	return out, true
}

// pathContainsDir: does the session's PATH (OS separator) already contain
// dir?
func pathContainsDir(pathEnv, dir string) bool {
	for _, e := range strings.Split(pathEnv, string(os.PathListSeparator)) {
		if samePathFold(e, dir) {
			return true
		}
	}
	return false
}
