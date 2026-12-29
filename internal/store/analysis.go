package store

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/zJay26/claude-usage/internal/model"
)

// Keep anonymous rows distinct even if a literal ID uses the historical
// missing-value label. Escape just the reserved prefix, reversibly.
func SessionKey(id string) string {
	if id == "" {
		return "jsonl-unknown"
	}
	if strings.HasPrefix(id, "jsonl-unknown") {
		return "jsonl-unknown:" + id
	}
	return id
}
func rawSessionID(key string) string {
	if key == "jsonl-unknown" {
		return ""
	}
	return strings.TrimPrefix(key, "jsonl-unknown:")
}

// SessionScope is internal only: HTTP clients cannot supply SQL, IDs are bound
// as one JSON array so arbitrarily large subtrees need no variable-limit hacks.
func SessionScope(f model.Filter, ids []string) model.Filter {
	values := append([]string{}, ids...)
	for i, id := range values {
		values[i] = rawSessionID(id)
	}
	encoded, _ := json.Marshal(values)
	f.SessionScope = string(encoded)
	return f
}

// SessionRanks reads just the index keys needed for tree pagination.
func (s *Store) SessionRanks(ctx context.Context, f model.Filter) (map[string]int64, error) {
	where, args := canonicalWhere(f, "e")
	query := `SELECT e.session_id,MAX(e.usage_at) FROM usage_events e WHERE ` + where + ` GROUP BY e.session_id`
	if allHistory(f) {
		// Separate anonymous events so they never count as a distinct session.
		query = `SELECT session_id,MAX(last_usage) FROM session_counts GROUP BY session_id
            UNION ALL SELECT '',MAX(usage_at) FROM usage_events WHERE provenance='session_jsonl' AND session_id='' HAVING COUNT(*)>0`
	}
	rows, err := s.reader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ranks := map[string]int64{}
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		id = SessionKey(id)
		ranks[id] = at
	}
	return ranks, rows.Err()
}

// AnalysisRows keeps request boundaries for weighted pricing. Only the fields
// needed for local attribution are read, never prompts, output or source paths.
func (s *Store) AnalysisRows(ctx context.Context, f model.Filter, visit func(model.UsageEvent) error) error {
	return s.walkAnalysis(ctx, f, false, visit)
}

func (s *Store) walkAnalysis(ctx context.Context, f model.Filter, details bool, visit func(model.UsageEvent) error) error {
	where, args := canonicalWhere(f, "e")
	extra := ""
	if details {
		extra = ",source,claude_home"
	}
	rows, err := s.reader().QueryContext(ctx, `SELECT session_id,turn_id,model,service_mode,local_date,usage_at,agent_type,project_path,thread_title,confidence,
 input_tokens,cached_input_tokens,cache_write_input_tokens,cache_write_5m,cache_write_1h,iteration_type,output_tokens,reasoning_output_tokens,total_tokens`+extra+` FROM usage_events e WHERE `+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e model.UsageEvent
		var at int64
		dest := []any{&e.SessionID, &e.TurnID, &e.Model, &e.ServiceMode.ServiceMode, &e.LocalDate, &at, &e.AgentType, &e.ProjectPath, &e.ThreadTitle, &e.Confidence,
			&e.Usage.Input, &e.Usage.CachedInput, &e.Usage.CacheWriteInput, &e.Usage.CacheWrite5m, &e.Usage.CacheWrite1h, &e.IterationType, &e.Usage.Output, &e.Usage.ReasoningOutput, &e.Usage.Total, &e.Source, &e.ClaudeHome}
		if !details {
			dest = dest[:len(dest)-2]
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		e.Timestamp = timeFromUnix(at)
		e.SessionID = SessionKey(e.SessionID)
		if err := visit(e); err != nil {
			return err
		}
	}
	return rows.Err()
}

// TreePage folds counts and pricing over the same stream. Sorting large rows
// for a second SQL GROUP BY would dominate the cost of a bounded page.
func (s *Store) TreePage(ctx context.Context, f model.Filter, ids []string, visit func(model.UsageEvent) error) ([]SessionRow, error) {
	f = SessionScope(f, ids)
	records := make(map[string]*SessionRow, len(ids))
	names := make(map[string]map[string]bool, len(ids))
	err := s.walkAnalysis(ctx, f, true, func(e model.UsageEvent) error {
		row := records[e.SessionID]
		if row == nil {
			row = &SessionRow{SessionInfo: model.SessionInfo{SessionID: e.SessionID}}
			records[e.SessionID] = row
			names[e.SessionID] = make(map[string]bool)
		}
		row.Usage = row.Usage.Add(e.Usage)
		row.Modes.Add(e.Usage, e.ServiceMode.ServiceMode)
		row.EventCount++
		if row.EventCount == 1 || e.Timestamp.After(row.LastUsage) {
			row.LastUsage = e.Timestamp
		}
		if !names[e.SessionID][e.Model] {
			names[e.SessionID][e.Model] = true
			row.Models = append(row.Models, e.Model)
		}
		row.Model = max(row.Model, e.Model)
		row.Title = max(row.Title, e.ThreadTitle)
		row.ProjectPath = max(row.ProjectPath, e.ProjectPath)
		row.Source = max(row.Source, e.Source)
		row.AgentType = max(row.AgentType, e.AgentType)
		row.ClaudeHome = max(row.ClaudeHome, e.ClaudeHome)
		if row.Confidence == "" || e.Confidence == model.ConfidenceAggregateOnly || (e.Confidence == model.ConfidenceGapFallback && row.Confidence != model.ConfidenceAggregateOnly) {
			row.Confidence = e.Confidence
		}
		return visit(e)
	})
	if err != nil {
		return nil, err
	}
	rows, err := s.reader().QueryContext(ctx, `SELECT session_id,rollout_path,claude_home,title,project_path,source,thread_source,agent_type,cli_version,tokens_used,created_at,updated_at,archived
     FROM sessions WHERE session_id IN (SELECT value FROM json_each(?))`, f.SessionScope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m model.SessionInfo
		var created, updated int64
		if err = rows.Scan(&m.SessionID, &m.RolloutPath, &m.ClaudeHome, &m.Title, &m.ProjectPath, &m.Source, &m.ThreadSource, &m.AgentType, &m.CLIValue, &m.TokensUsed, &created, &updated, &m.Archived); err != nil {
			return nil, err
		}
		m.SessionID = SessionKey(m.SessionID)
		r := records[m.SessionID]
		if r == nil {
			continue
		}
		m.CreatedAt, m.UpdatedAt = timeFromUnix(created), timeFromUnix(updated)
		m.Model = r.Model
		if m.Title == "" {
			m.Title = r.Title
		}
		if m.ClaudeHome == "" {
			m.ClaudeHome = r.ClaudeHome
		}
		if m.ProjectPath == "" {
			m.ProjectPath = r.ProjectPath
		}
		if m.Source == "" {
			m.Source = r.Source
		}
		if m.AgentType == "" {
			m.AgentType = r.AgentType
		}
		r.SessionInfo = m
	}
	out := make([]SessionRow, 0, len(records))
	for _, r := range records {
		sort.Strings(r.Models)
		out = append(out, *r)
	}
	return out, rows.Err()
}
