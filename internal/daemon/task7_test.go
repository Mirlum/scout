// Task 7 — regression test of the agent count: counting the agents before and
// after RESTARTING the daemon with the SAME tree — the figure does NOT
// change and the agent_ids are EXACTLY the same (identity v1: one session,
// one row; no new rows nor re-key on every startup).
package daemon

import (
	"runtime"
	"strings"
	"testing"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/paths"
	"github.com/mirlum/scout/internal/store"
)

func idsAgentsDelBuffer(t *testing.T, ps paths.PathSet) (total, roots int, ids map[string]bool) {
	t.Helper()
	st, err := store.Open(ps.Buffer, store.ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.DB().QueryRow(`SELECT count(*) FROM agents`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().QueryRow(`SELECT count(*) FROM agents WHERE parent_agent_id IS NULL`).Scan(&roots); err != nil {
		t.Fatal(err)
	}
	rows, err := st.DB().Query(`SELECT agent_id FROM agents`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids = map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return total, roots, ids
}

func TestTask7StableCountAfterDaemonRestart(t *testing.T) {
	home := t.TempDir()
	installFixtureOpenCode(t, home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv("HOME", home)
	ps := tmpPathSet(t)
	cfg := config.Defaults()

	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatalf("primer arranque: %v", err)
	}
	total1, roots1, ids1 := idsAgentsDelBuffer(t, ps)
	if total1 == 0 {
		t.Fatal("first cycle without agents (the fixture was not scanned)")
	}

	// RESTART of the daemon over the SAME tree: the count does NOT change.
	if err := daemonRunOnce(t, ps, &cfg); err != nil {
		t.Fatalf("second startup (restart): %v", err)
	}
	total2, roots2, ids2 := idsAgentsDelBuffer(t, ps)
	if total2 != total1 {
		t.Fatalf("agents after the restart = %d, want %d (the same tree does NOT create new rows)", total2, total1)
	}
	if roots2 != roots1 {
		t.Fatalf("roots after the restart = %d, want %d (the header == the table, Task 7)", roots2, roots1)
	}
	for id := range ids1 {
		if !ids2[id] {
			t.Fatalf("the agent_id %q disappeared in the restart (identity v1: the id is stable)", id)
		}
	}
	if len(ids2) != len(ids1) {
		t.Fatalf("agent_ids after the restart = %d, want %d", len(ids2), len(ids1))
	}
	// The identity v1 contract (I1): the composition 'harness:<native-id>' —
	// EXACTLY one ':' per id (nothing derived from a path in the middle).
	for id := range ids2 {
		if strings.Count(id, ":") != 1 {
			t.Fatalf("agent_id %q violates the v1 composition harness:<native-id> (I1)", id)
		}
	}
}
