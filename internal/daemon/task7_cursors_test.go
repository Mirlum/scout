// Task 7, I5 — test of the rekey of the inherited cursors: if the
// normalization (winpath) changes the key of a known source, the row with
// the INHERITED key is deleted and the first cycle writes the NEW row with
// the correctly re-derived cursor (without data loss); if the input did not
// change, the row stays alive (the same key).
package daemon

import (
	"database/sql"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/store"
	"github.com/mirlum/scout/internal/winpath"
)

func TestTask7LegacyCursorsRekey(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)

	// The inherited key: the PREVIOUS formula (the input without normalization
	// — exactly as the pre-I5 daemon composed it over THIS root) pre-seeded in
	// the buffer, as it would be after updating the binary.
	root := filepath.Join(home, ".local", "share", "opencode")
	key, err := redact.LoadOrCreate(ps.HashKey)
	if err != nil {
		t.Fatal(err)
	}
	heredada := key.HMACProject("root:" + filepath.ToSlash(root))
	nueva := key.HMACProject(winpath.Normalize("root:" + root))
	cambio := heredada != nueva

	// Pre-seed the inherited row (buffer 1.3 with the old cursor; the complete
	// sqlite source is <hash-root>/<db-file>).
	cfg := config.Defaults()
	st, err := store.Open(ps.Buffer, store.ModeWriter)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO cursors (fuente, cursor, updated_at) VALUES (?, '{"session_v2":1}', 1)`, heredada+"/opencode.db"); err != nil {
		t.Fatal(err)
	}
	st.Close()

	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatalf("first cycle after the update: %v", err)
	}

	st, err = store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if cambio {
		// The input changed with the normalization: the inherited row does NOT
		// stay orphaned (it is deleted) and the NEW key has the correct cursor.
		var n int
		if err := st.DB().QueryRow(`SELECT count(*) FROM cursors WHERE fuente = ?`, heredada).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("the inherited cursor %v survived (an orphan that inflates doctor)", heredada)
		}
	}
	// The current key exists and brings the re-derived rowids (without data
	// loss): the complete sqlite source is <hash-root>/<db-file>.
	var cursor sql.NullString
	var found int
	if err := st.DB().QueryRow(`SELECT count(*), (SELECT cursor FROM cursors WHERE fuente LIKE ? LIMIT 1) FROM cursors WHERE fuente LIKE ?`, nueva+`/%`, nueva+`/%`).Scan(&found, &cursor); err != nil {
		t.Fatal(err)
	}
	if found != 1 || !strings.Contains(cursor.String, "session_message") {
		rows, qerr := st.DB().Query(`SELECT fuente, cursor FROM cursors`)
		if qerr == nil {
			for rows.Next() {
				var f, c string
				rows.Scan(&f, &c)
				t.Logf("DEBUG cursor: %v", f)
			}
			rows.Close()
		}
		t.Fatalf("current cursor after the cycle: found=%d cursor=%q (want 1 row with the re-derived rowids) inherited=%v new=%v", found, cursor.String, heredada, nueva)
	}
}
