package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Rebuild replays into a private sibling database. Existing readers keep their
// WAL snapshots and failed/cancelled scans never mutate the live ledger.
func (s *Store) Rebuild(ctx context.Context, replay func(*Store) error) error {
	revision, err := s.DataRevision(ctx)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(filepath.Dir(s.path), ".claude-replay-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "candidate.sqlite")
	if err = seedReplay(ctx, path, s); err != nil {
		return err
	}
	staged, err := Open(path)
	if err != nil {
		return err
	}
	err = replay(staged)
	if err = errors.Join(err, staged.Close()); err != nil {
		return err
	}
	// A dedicated connection keeps the temporary attachment out of the pool.
	db, err := sql.Open("sqlite", sqliteURI(s.path, "_txlock=immediate&_pragma=busy_timeout(5000)"))
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "ATTACH DATABASE ? AS candidate", path); err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current uint64
	if err = tx.QueryRowContext(ctx, "SELECT value FROM main.meta WHERE key='data_revision'").Scan(&current); err != nil {
		return err
	}
	if current != revision {
		return errors.New("ledger changed during rebuild, retry after scanning completes")
	}
	if err = validateReplay(ctx, tx); err != nil {
		return err
	}
	// Name columns explicitly. A database upgraded in place may have a different
	// column order. Derived counters are maintained by the normal write triggers.
	for _, table := range []string{"usage_events", "request_sources", "request_identities", "claude_requests", "file_cursors", "sessions", "scan_state", "warnings"} {
		var columns string
		if err = tx.QueryRowContext(ctx, `SELECT group_concat('"'||replace(name,'"','""')||'"',',') FROM pragma_table_info(?,'candidate')`, table).Scan(&columns); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM main."+table); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, fmt.Sprintf("INSERT INTO main.%s (%s) SELECT %s FROM candidate.%s", table, columns, columns, table)); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM main.meta WHERE key='historical_rebuild_required'"); err != nil {
		return err
	}
	return tx.Commit()
}

func seedReplay(ctx context.Context, path string, s *Store) error {
	db, err := sql.Open("sqlite", sqliteURI(path, ""))
	if err != nil {
		return err
	}
	defer db.Close()
	machine, err := json.Marshal(s.Machine())
	if err != nil {
		return err
	}
	if _, err = db.ExecContext(ctx, "CREATE TABLE meta(key TEXT PRIMARY KEY,value TEXT NOT NULL)"); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "INSERT INTO meta VALUES('machine',?),('accounting_timezone',?)", string(machine), s.Location().String())
	return err
}

func validateReplay(ctx context.Context, tx *sql.Tx) error {
	// Only previously diagnosed, explicitly approved rewrites may retire
	// records. An offline root, empty file or partial last line cannot qualify.
	for _, check := range []struct{ query, reason string }{
		{`SELECT EXISTS(SELECT 1 FROM candidate.scan_state WHERE warning<>'')`, "source unavailable"},
		{`SELECT EXISTS(SELECT 1 FROM candidate.warnings WHERE kind IN ('read_error','invalid_record','invalid_timestamp','invalid_usage','invalid_iterations','missing_identity','request_conflict'))`, "unreadable or conflicting records"},
		{`SELECT EXISTS(SELECT 1 FROM main.usage_events o
    WHERE NOT EXISTS (SELECT 1 FROM candidate.usage_events n WHERE n.id=o.id AND n.model=o.model AND n.input_tokens>=o.input_tokens
     AND n.output_tokens>=o.output_tokens AND n.cached_input_tokens>=o.cached_input_tokens AND n.cache_write_input_tokens>=o.cache_write_input_tokens
     AND n.cache_write_5m>=o.cache_write_5m AND n.cache_write_1h>=o.cache_write_1h)
    AND NOT EXISTS (SELECT 1 FROM main.warnings w JOIN candidate.file_cursors f ON f.path=w.path WHERE w.path=o.origin_path
     AND w.kind IN ('source_truncated','source_rewritten') AND f.size>0 AND f.offset=f.size))`, "missing history or reduced counters"},
	} {
		var unsafe bool
		if err := tx.QueryRowContext(ctx, check.query).Scan(&unsafe); err != nil {
			return err
		}
		if unsafe {
			return fmt.Errorf("rebuild stopped, original ledger preserved: %s", check.reason)
		}
	}
	return nil
}

type FileStamp struct{ Size, ModifiedNanos int64 }

// FileStamps amortizes SQLite reads for an unchanged directory. A changed
// file is always rechecked inside BEGIN IMMEDIATE, including its prefix hash.
func (s *Store) FileStamps(ctx context.Context, home string) (map[string]FileStamp, error) {
	rows, err := s.reader().QueryContext(ctx, "SELECT path,size,modified_nanos FROM file_cursors WHERE claude_home=?", home)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]FileStamp)
	for rows.Next() {
		var path string
		var v FileStamp
		if err = rows.Scan(&path, &v.Size, &v.ModifiedNanos); err != nil {
			return nil, err
		}
		result[path] = v
	}
	return result, rows.Err()
}
