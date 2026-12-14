// Encargo 7, I5 — test del rekey de cursors heredados: si la normalización
// (winpath) cambia la clave de una fuente conocida, la fila con la clave
// HEREDADA se elimina y el primer ciclo escribe la fila NUEVA con el cursor
// correcto re-derivado (sin pérdida de datos); si el input no cambió, la
// fila sigue viva (misma clave).
package daemon

import (
	"database/sql"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/duvango/mirlum/internal/config"
	"github.com/duvango/mirlum/internal/redact"
	"github.com/duvango/mirlum/internal/store"
	"github.com/duvango/mirlum/internal/winpath"
)

func TestEncargo7CursorsHeredadosRekey(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)

	// Clave heredada: la fórmula ANTERIOR (input sin normalizar — exactamente
	// como la componía el daemon pre-I5 sobre ESTE root) pre-sembrada en el
	// buffer, como quedaría tras actualizar el binario.
	root := filepath.Join(home, ".local", "share", "opencode")
	key, err := redact.LoadOrCreate(ps.HashKey)
	if err != nil {
		t.Fatal(err)
	}
	heredada := key.HMACProject("root:" + filepath.ToSlash(root))
	nueva := key.HMACProject(winpath.Normalize("root:" + root))
	cambio := heredada != nueva

	// Pre-sembrar la fila heredada (buffer 1.3 con cursor viejo; la fuente
	// sqlite completa es <hash-root>/<db-file>).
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
		t.Fatalf("primer ciclo tras actualizar: %v", err)
	}

	st, err = store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if cambio {
		// El input cambió con la normalización: la fila heredada NO queda
		// huérfana (se elimina) y la NUEVA clave tiene el cursor correcto.
		var n int
		if err := st.DB().QueryRow(`SELECT count(*) FROM cursors WHERE fuente = ?`, heredada).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("cursor heredado %v sobrevivió (huérfano que infla doctor)", heredada)
		}
	}
	// La clave vigente existe y trae rowids re-derivados (sin pérdida de datos):
	// la fuente sqlite completa es <hash-root>/<db-file>.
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
		t.Fatalf("cursor vigente tras el ciclo: found=%d cursor=%q (want 1 fila con rowids re-derivados) heredada=%v nueva=%v", found, cursor.String, heredada, nueva)
	}
}
