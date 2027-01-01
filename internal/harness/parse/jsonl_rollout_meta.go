package parse

// Codex side metadata (capture 2026-12-31, Codex CLI 0.180.0): the rollout
// JSONL carries cwd/model/tokens/turn events, but the session TITLE lives only
// in Codex's own state DB (`~/.codex/state_5.sqlite`, table `threads`):
//
//	threads(id, rollout_path, cwd, model, title, tokens_used, cli_version, ...)
//
// The title is CONTENT-DERIVED (Codex derives it from the first user prompt):
// it is returned ONLY as LOCAL-ONLY metadata (never enters sample/attrs) and
// the daemon pattern-redacts it before persisting to agent_locations.title —
// the exact same rule as Antigravity's summaries title (AG-2). cwd/model are
// fallbacks when the rollout itself does not carry them.
//
// The DB is OPTIONAL and READ-ONLY (mode=ro, busy_timeout; never checkpoint):
// missing/unreadable/malformed state DB yields empty metadata (the rollout
// sample is still valid). No content from the DB is ever returned.

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
)

// codexThreadMeta is the LOCAL-ONLY metadata of ONE Codex thread from the
// state DB. Title is content-derived text (LOCAL-ONLY, redacted by daemon);
// Cwd/Model are fallbacks; RolloutPath identifies the current rollout file
// (thread/revert leaves older rollout files behind).
type codexThreadMeta struct {
	Title       string
	Cwd         string
	Model       string
	RolloutPath string
}

// readCodexState reads the optional Codex state DB (params.state_db, relative
// to the root). Best effort: any failure yields nil (never fails the scan,
// never logs values).
func (s *JSONLRolloutScan) readCodexState(root string) map[string]codexThreadMeta {
	if strings.TrimSpace(s.params.StateDB) == "" {
		return nil
	}
	dbPath := filepath.Join(root, filepath.FromSlash(s.params.StateDB))
	if st, err := os.Stat(dbPath); err != nil || st.IsDir() {
		return nil
	}
	db, _, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return nil
	}
	defer db.Close()

	// Introspect `threads` tolerantly: only the columns that exist are read.
	pragma := "PRAGMA table_info(threads)"
	if assertReadOnlySQL(pragma) != nil {
		return nil
	}
	rows, err := db.Query(pragma)
	if err != nil {
		return nil
	}
	cols := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk) == nil {
			cols[strings.ToLower(name)] = true
		}
	}
	rows.Close()
	if !cols["id"] {
		return nil
	}
	expr := func(c string) string {
		if cols[c] {
			return "COALESCE(" + c + ", '')"
		}
		return "''"
	}
	query := "SELECT " + expr("id") + ", " + expr("title") + ", " + expr("cwd") + ", " + expr("model") + ", " + expr("rollout_path") + " FROM threads"
	if assertReadOnlySQL(query) != nil {
		return nil
	}
	r, err := db.Query(query)
	if err != nil {
		return nil
	}
	defer r.Close()
	out := map[string]codexThreadMeta{}
	for r.Next() {
		var id, title, cwd, model, rp string
		if err := r.Scan(&id, &title, &cwd, &model, &rp); err != nil {
			continue
		}
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		out[id] = codexThreadMeta{
			Title:       strings.TrimSpace(title),
			Cwd:         strings.TrimSpace(cwd),
			Model:       strings.TrimSpace(model),
			RolloutPath: strings.TrimSpace(rp),
		}
	}
	if r.Err() != nil {
		return nil
	}
	return out
}
