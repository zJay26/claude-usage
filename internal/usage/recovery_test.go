package usage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zJay26/claude-usage/internal/model"
	"github.com/zJay26/claude-usage/internal/store"
)

func TestReplayRefusesPartialSourcesAndCleansUp(t *testing.T) {
	for _, problem := range []string{"offline", "malformed", "tail", "unreadable", "cancel"} {
		t.Run(problem, func(t *testing.T) {
			s, st, home := openTest(t)
			other := filepath.Join(t.TempDir(), "external")
			appendRecords(t, home, "live.jsonl", message("live", counters(10, 1, 0, 9)))
			file := appendRecords(t, other, "secondary.jsonl", message("secondary", counters(20, 2, 0, 8)))
			scan(t, s, home, other)
			revision := st.Revision()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch problem {
			case "offline":
				if err := os.Rename(other, other+".offline"); err != nil {
					t.Fatal(err)
				}
			case "malformed":
				f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0600)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteString("{invalid\n")
				f.Close()
				if err != nil {
					t.Fatal(err)
				}
			case "tail":
				if err := os.WriteFile(file, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				if err := os.WriteFile(file, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "cancel":
				s.Now = func() time.Time { cancel(); return time.Now() }
			}
			result, err := s.Scan(ctx, []string{home, other}, true)
			if err == nil || result.EventsInserted != 0 || st.Revision() != revision || total(t, st).GrandTotal != 50 {
				t.Fatalf("unsafe replay: %v %+v", err, result)
			}
			left, err := filepath.Glob(filepath.Join(filepath.Dir(st.DBPath()), ".claude-replay-*"))
			if err != nil || len(left) > 0 {
				t.Fatal(left, err)
			}
		})
	}
}

func TestReplayKeepsMachineTimezoneAndConcurrentWrite(t *testing.T) {
	t.Setenv("CLAUDE_USAGE_TIMEZONE", "Asia/Shanghai")
	s, st, home := openTest(t)
	appendRecords(t, home, "a.jsonl", message("first", counters(10, 0, 0, 1)))
	scan(t, s, home)
	ctx := context.Background()
	t.Setenv("CLAUDE_USAGE_TIMEZONE", "America/New_York")
	if _, err := s.Scan(ctx, []string{home}, true); err != nil {
		t.Fatal(err)
	}
	rows, err := st.Events(ctx, store.EventQuery{})
	if err != nil || len(rows) != 1 || rows[0].MachineID != st.Machine().ID || rows[0].LocalDate != "2026-09-23" {
		t.Fatal(err, rows)
	}
	err = st.Rebuild(ctx, func(candidate *store.Store) error {
		shadow := Scanner{Store: candidate}
		if _, e := shadow.Scan(ctx, []string{home}, false); e != nil {
			return e
		}
		appendRecords(t, home, "a.jsonl", message("second", counters(5, 0, 0, 2)))
		scan(t, s, home)
		return nil
	})
	if err == nil || total(t, st).GrandTotal != 18 {
		t.Fatalf("lost parallel scan: %v", err)
	}
}

func TestLateIdentityConflictAndSeparateHome(t *testing.T) {
	s, st, home := openTest(t)
	other := t.TempDir()
	a, b := message("final-a", counters(13, 0, 0, 2)), message("final-b", counters(10, 0, 0, 2))
	for _, r := range []map[string]any{a, b} {
		r["message"].(map[string]any)["stop_reason"] = "end_turn"
	}
	delete(b, "requestId")
	appendRecords(t, home, "old.jsonl", a, b)
	scan(t, s, home)
	b["requestId"] = a["requestId"]
	appendRecords(t, other, "mirror.jsonl", b)
	result := scan(t, s, home, other)
	if result.Warnings != 1 || total(t, st).GrandTotal != 27 {
		t.Fatal(result, total(t, st))
	}
	count, err := st.RequestCount(context.Background())
	if err != nil || count != 2 {
		t.Fatal(count, err)
	}
	filtered, err := st.Summary(context.Background(), model.Filter{Homes: []string{other}})
	if err != nil || filtered.GrandTotal != 0 {
		t.Fatal(filtered, err)
	}
}

func TestSidechainSupersededAndTTLOnly(t *testing.T) {
	s, st, home := openTest(t)
	u := counters(1, 2, 0, 3)
	delete(u, "cache_creation_input_tokens")
	u["cache_creation"] = map[string]int{"ephemeral_5m_input_tokens": 5, "ephemeral_1h_input_tokens": 7}
	a := message("x", u)
	a["isSidechain"], a["agentId"] = true, "worker"
	appendRecords(t, home, "root.jsonl", a)
	appendRecords(t, home, "session/subagents/agent-worker.jsonl.superseded-1", message("y", u))
	scan(t, s, home)
	rels, err := st.SessionRelationships(context.Background())
	if err != nil || len(rels) != 1 || rels["session/agent:worker"].ParentSessionID != "session" {
		t.Fatal(rels, err)
	}
	summary := total(t, st)
	if summary.Usage.Total != 36 || summary.Usage.CacheWrite5m != 10 || summary.Usage.CacheWrite1h != 14 {
		t.Fatal(summary)
	}
}

func TestPartialFinalKeepsKnownModeAndWriteLifetime(t *testing.T) {
	s, st, home := openTest(t)
	u := counters(1, 1, 3, 2)
	u["speed"] = "fast"
	r := message("stream", u)
	appendRecords(t, home, "a.jsonl", r)
	scan(t, s, home)
	delete(u, "speed")
	delete(u, "cache_creation")
	u["output_tokens"] = 8
	r["message"].(map[string]any)["stop_reason"] = "end_turn"
	appendRecords(t, home, "a.jsonl", r)
	scan(t, s, home)
	got := total(t, st)
	if got.Modes.Fast.Total != 13 || got.Usage.CacheWrite5m != 3 {
		t.Fatal(got)
	}
}

func TestFailedReplayCallbackReturnsOriginalError(t *testing.T) {
	_, st, _ := openTest(t)
	sentinel := errors.New("worker timed out")
	err := st.Rebuild(context.Background(), func(*store.Store) error { return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
}

func TestSessionBatchPreservesMetadataAcrossFlush(t *testing.T) {
	s, st, home := openTest(t)
	first := message("start", counters(1, 0, 0, 1))
	first["version"] = "2.0.0"
	first["timestamp"] = "2026-10-01T10:01:00Z"
	next := message("end", counters(10, 0, 0, 1))
	delete(next, "cwd")
	next["timestamp"] = "2026-10-01T10:03:00Z"
	oldest := message("older", counters(1, 0, 0, 1))
	oldest["timestamp"] = "2026-10-01T09:58:00Z"
	appendRecords(t, home, "history.jsonl", first, map[string]any{"type": "custom-title", "sessionId": "session", "customTitle": "Title"}, next, oldest)
	scan(t, s, home)
	m, err := st.Session(context.Background(), "session")
	if err != nil || m.Title != "Title" || m.ProjectPath != "/fixture/project" || m.CLIValue != "2.0.0" || m.UpdatedAt.Sub(m.CreatedAt) != 5*time.Minute {
		t.Fatal(err, m)
	}
	appendRecords(t, home, "history.jsonl", message("oldest", counters(1, 0, 0, 2)))
	scan(t, s, home)
	latest, err := st.Session(context.Background(), "session")
	if err != nil || latest.Title != m.Title || !latest.UpdatedAt.Equal(m.UpdatedAt) || !latest.CreatedAt.Before(m.CreatedAt) {
		t.Fatal(err, latest)
	}
}
