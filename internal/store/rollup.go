package store

import (
	"context"
	"database/sql"
	"strings"

	"github.com/zJay26/claude-usage/internal/model"
)

// Only token counts are materialized. Prices, aliases and currency never go
// into these tables. Input bands keep short prompts short even if their sum is
// over a threshold. Malformed or undated rows force the raw pricing path.
const bandSQL = `CASE
 WHEN NOT (` + pricingAggregatableEventSQL + `) OR e.input_tokens+e.output_tokens<>e.total_tokens
 OR e.cache_write_5m<0 OR e.cache_write_1h<0 OR e.cache_write_5m+e.cache_write_1h>e.cache_write_input_tokens
 OR e.usage_at<=0 OR e.local_date='' THEN -1
 WHEN e.input_tokens>200000 THEN 200001
 WHEN e.input_tokens>100000 THEN 100001 ELSE 1 END`

const rollupColumns = "input_tokens,cached_input_tokens,cache_write_input_tokens,cache_write_5m,cache_write_1h,output_tokens,reasoning_output_tokens,total_tokens"

func migrateRollup(ctx context.Context, tx *sql.Tx) error {
	var ready int
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM meta WHERE key='daily_counts_version' AND value='1')").Scan(&ready); err != nil || ready != 0 {
		return err
	}
	var fields, initial, values, plus, minus []string
	for _, col := range strings.Split(rollupColumns, ",") {
		fields = append(fields, col+" INTEGER NOT NULL")
		initial = append(initial, "sum("+col+")")
		values = append(values, "NEW."+col)
		plus = append(plus, col+"="+col+"+excluded."+col)
		minus = append(minus, col+"="+col+"-OLD."+col)
	}
	newBand := strings.ReplaceAll(bandSQL, "e.", "NEW.")
	oldBand := strings.ReplaceAll(bandSQL, "e.", "OLD.")
	add := `
 INSERT INTO daily_counts SELECT NEW.local_date,NEW.model,NEW.service_mode,` + newBand + `,1,` + strings.Join(values, ",") + ` WHERE NEW.provenance='session_jsonl'
 ON CONFLICT DO UPDATE SET events=events+1,` + strings.Join(plus, ",") + `;
 INSERT INTO session_counts SELECT NEW.session_id,NEW.model,1,NEW.usage_at WHERE NEW.provenance='session_jsonl' AND NEW.session_id<>''
 ON CONFLICT DO UPDATE SET events=events+1,last_usage=max(last_usage,excluded.last_usage);`
	key := `local_date=OLD.local_date AND model=OLD.model AND service_mode=OLD.service_mode AND band=(` + oldBand + `)`
	remove := `
 UPDATE daily_counts SET events=events-1,` + strings.Join(minus, ",") + ` WHERE OLD.provenance='session_jsonl' AND ` + key + `;
 DELETE FROM daily_counts WHERE events=0 AND ` + key + `;
 UPDATE session_counts SET events=events-1,
 last_usage=CASE WHEN last_usage<>OLD.usage_at OR events=1 THEN last_usage ELSE
  COALESCE((SELECT MAX(usage_at) FROM usage_events WHERE provenance='session_jsonl' AND session_id=OLD.session_id AND model=OLD.model),0) END
 WHERE OLD.provenance='session_jsonl' AND session_id=OLD.session_id AND model=OLD.model;
 DELETE FROM session_counts WHERE events=0 AND session_id=OLD.session_id AND model=OLD.model;`
	for _, q := range []string{
		`CREATE TABLE daily_counts(local_date TEXT,model TEXT,service_mode TEXT,band INTEGER,events INTEGER NOT NULL,` + strings.Join(fields, ",") + `,PRIMARY KEY(local_date,model,service_mode,band)) WITHOUT ROWID`,
		`CREATE TABLE session_counts(session_id TEXT,model TEXT,events INTEGER NOT NULL,last_usage INTEGER NOT NULL,PRIMARY KEY(session_id,model)) WITHOUT ROWID`,
		`INSERT INTO daily_counts SELECT local_date,model,service_mode,` + bandSQL + `,COUNT(*),` + strings.Join(initial, ",") + ` FROM usage_events e WHERE provenance='session_jsonl' GROUP BY 1,2,3,4`,
		`INSERT INTO session_counts SELECT session_id,model,COUNT(*),MAX(usage_at) FROM usage_events WHERE provenance='session_jsonl' AND session_id<>'' GROUP BY 1,2`,
		`CREATE TRIGGER counts_insert AFTER INSERT ON usage_events BEGIN ` + add + ` END`,
		`CREATE TRIGGER counts_delete AFTER DELETE ON usage_events BEGIN ` + remove + ` END`,
		`CREATE TRIGGER counts_update AFTER UPDATE OF provenance,session_id,model,local_date,usage_at,service_mode,` + rollupColumns + ` ON usage_events BEGIN ` + remove + add + ` END`,
		`INSERT INTO meta VALUES('daily_counts_version','1')`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Keep the raw ledger authoritative for partial days and attribution filters.
func dailyEligible(f model.Filter) bool {
	return (f.Since.IsZero() || f.SinceDate != "") && (f.Until.IsZero() || f.UntilDate != "") && len(f.Homes) == 0 && f.Source == "" && f.AgentType == "" && f.Project == "" && f.SessionID == "" && f.SessionScope == "" && f.Search == "" && f.Confidence == ""
}
func allHistory(f model.Filter) bool {
	return dailyEligible(f) && f.Since.IsZero() && f.Until.IsZero() && f.SinceDate == "" && f.UntilDate == "" && f.Model == "" && f.Mode == ""
}

func (s *Store) dailySource(ctx context.Context, f model.Filter) (bool, error) {
	if !dailyEligible(f) {
		return false, nil
	}
	var usable bool
	err := s.reader().QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM daily_counts WHERE band<0)").Scan(&usable)
	return usable, err
}

// The synthetic usage_at is used only to indicate that a local day exists.
// Daily rows must never be used for hour, session, timeline or export queries.
const dailyTable = `(SELECT *,1 AS usage_at,'session_jsonl' AS provenance FROM daily_counts)`

func (s *Store) WalkDailyPricing(ctx context.Context, f model.Filter, visit func(model.UsageEvent) error) error {
	use, err := s.dailySource(ctx, f)
	if err != nil {
		return err
	}
	if !use {
		return s.AnalysisRows(ctx, f, visit)
	}
	where, args := canonicalWhere(f, "e")
	rows, err := s.reader().QueryContext(ctx, `SELECT local_date,model,service_mode,band,`+rollupColumns+` FROM `+dailyTable+` e WHERE `+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e model.UsageEvent
		u := &e.Usage
		if err := rows.Scan(&e.LocalDate, &e.Model, &e.ServiceMode.ServiceMode, &e.PricingInput, &u.Input, &u.CachedInput, &u.CacheWriteInput, &u.CacheWrite5m, &u.CacheWrite1h, &u.Output, &u.ReasoningOutput, &u.Total); err != nil {
			return err
		}
		e.Timestamp = timeFromUnix(1)
		if err := visit(e); err != nil {
			return err
		}
	}
	return rows.Err()
}
