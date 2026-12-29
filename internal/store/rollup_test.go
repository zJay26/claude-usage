package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/zJay26/claude-usage/internal/model"
	"github.com/zJay26/claude-usage/internal/pricing"
)

func TestDailyRollupsAgainstIndependentLedger(t *testing.T) {
	t.Setenv("CLAUDE_USAGE_TIMEZONE", "America/Los_Angeles")
	path := filepath.Join(t.TempDir(), "history.sqlite")
	ctx := context.Background()
	open := func() *Store {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := open()
	defer func() { st.Close() }()
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, st.Location())
	names := []string{"claude-haiku-5-5", "claude-opus-5-6", "claude-sonnet-4-5", "claude-unpriced", "claude-alias"}
	modes := []string{"standard", "unknown", "fast"}
	sessions := []string{"", "jsonl-unknown", "s2", "s3", "s4", "s5", "s6"}
	inputs := []int64{100000, 100001, 200000, 200001, 92000, 60000, 40, 70000}
	if err := st.Ingest(ctx, func(tx *Store) error {
		for i := range 350 {
			input := inputs[i%len(inputs)]
			ev := model.UsageEvent{ID: fmt.Sprint(i), SessionID: sessions[i%len(sessions)], Timestamp: start.Add(time.Duration(i) * 15 * time.Minute),
				Model: names[i%len(names)], ProjectPath: "/project", Source: "cli", AgentType: "main", ServiceMode: model.ServiceMode{ServiceMode: modes[i%len(modes)]},
				Usage:      model.TokenUsage{Input: input, CachedInput: 10, CacheWriteInput: 10, CacheWrite5m: 3, CacheWrite1h: int64(i % 8), Output: 15, ReasoningOutput: 9, Total: input + 15},
				Provenance: model.ProvenanceSessionJSONL, Confidence: model.ConfidenceExact}
			if ok, err := tx.InsertEvent(ctx, ev, "synthetic"); err != nil || !ok {
				return fmt.Errorf("insert %d: %v", i, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T) {
		t.Helper()
		var err error
		filters := []model.Filter{{}, {Model: names[0]}, {Mode: "regular"}, {Mode: "unknown"}, {Mode: "fast"}, {Since: start, SinceDate: "2026-11-01", Until: start.AddDate(0, 0, 1), UntilDate: "2026-11-02"}, {Since: start.Add(70 * time.Minute), Until: start.Add(149 * time.Minute)}, {Project: "/project"}, {Search: "s2"}, SessionScope(model.Filter{}, []string{SessionKey(""), "s3"})}
		for _, filter := range filters {
			for _, basis := range []string{pricing.Basis, pricing.FastWeightedBasis} {
				overrides := map[string]pricing.Override{"claude-alias": {AliasOf: "claude-haiku-5-5"}}
				want, err := pricing.NewBuilderForBasis(overrides, basis, st.Location())
				if err != nil {
					t.Fatal(err)
				}
				got, _ := pricing.NewBuilderForBasis(overrides, basis, st.Location())
				if err = st.WalkEvents(ctx, filter, want.Add); err != nil {
					t.Fatal(err)
				}
				if err = st.ReadSnapshot(ctx, func(d *Store) error { return d.WalkDailyPricing(ctx, filter, got.Add) }); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got.Report(), want.Report()) {
					t.Fatalf("pricing mismatch %+v %s %#v vs %#v", filter, basis, got.Summary(), want.Summary())
				}
			}
			raw, err := st.Timeseries(ctx, filter, "day")
			if err != nil {
				t.Fatal(err)
			}
			if err = st.ReadSnapshot(ctx, func(d *Store) error {
				got, e := d.Timeseries(ctx, filter, "day")
				if e != nil {
					return e
				}
				if !reflect.DeepEqual(raw, got) {
					return fmt.Errorf("day or mode mismatch for %+v", filter)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		rawFilter := model.Filter{Source: "cli"}
		summary, err := st.Summary(ctx, rawFilter)
		if err != nil {
			t.Fatal(err)
		}
		all, err := st.Summary(ctx, model.Filter{})
		if err != nil || !reflect.DeepEqual(all, summary) {
			t.Fatal(err, all, summary)
		}
		byModel, err := st.Breakdown(ctx, model.Filter{}, "model", 25)
		if err != nil {
			t.Fatal(err)
		}
		exact, err := st.Breakdown(ctx, rawFilter, "model", 25)
		if err != nil || !reflect.DeepEqual(byModel, exact) {
			t.Fatal(err, "model counts differ")
		}
		ranks, err := st.SessionRanks(ctx, model.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		original, err := st.SessionRanks(ctx, rawFilter)
		if err != nil || !reflect.DeepEqual(ranks, original) {
			t.Fatal(err, ranks, original)
		}
		for id := range original {
			a, err := st.Summary(ctx, model.Filter{SessionID: id})
			if err != nil {
				t.Fatal(err)
			}
			b, err := st.Summary(ctx, SessionScope(model.Filter{}, []string{id}))
			if err != nil || a.Usage != b.Usage {
				t.Fatal(id, err, a, b)
			}
		}
	}
	check(t)
	// Simulate a pre-v0.2.0 database that has only raw events.
	for _, q := range []string{"DROP TRIGGER counts_insert", "DROP TRIGGER counts_delete", "DROP TRIGGER counts_update", "DROP TABLE session_counts", "DROP TABLE daily_counts", "DELETE FROM meta WHERE key='daily_counts_version'"} {
		if _, err := st.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = open()
	check(t)
	rev := st.Revision()
	rollback := errors.New("cancel replacement")
	if err := st.Ingest(ctx, func(tx *Store) error {
		if _, e := tx.writer().ExecContext(ctx, "DELETE FROM usage_events"); e != nil {
			return e
		}
		return rollback
	}); !errors.Is(err, rollback) || st.Revision() != rev {
		t.Fatal(err, st.Revision(), rev)
	}
	for _, q := range []string{
		"DELETE FROM usage_events WHERE CAST(id AS INTEGER)>321",
		"UPDATE usage_events SET service_mode='standard',model='claude-haiku-5-5',session_id='s3' WHERE id='320'",
		"UPDATE usage_events SET usage_at=1 WHERE id='321'",
		"UPDATE usage_events SET provenance='ignored' WHERE id='307'",
	} {
		if _, err := st.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	check(t)
	if _, err := st.db.Exec("UPDATE usage_events SET cache_write_1h=40 WHERE id='3'"); err != nil {
		t.Fatal(err)
	}
	if use, err := st.dailySource(ctx, model.Filter{}); use || err != nil {
		t.Fatal("invalid row must force exact path", err)
	}
	check(t)
}

func TestNoReusingIterationOnFinalExpansion(t *testing.T) {
	a := model.UsageEvent{Model: "a", Usage: model.TokenUsage{Input: 10, Total: 10}}
	b := a
	b.Model = "b"
	if canEnrich([]model.UsageEvent{a, a}, []model.UsageEvent{a, b, b}) {
		t.Fatal("two prior iterations matched the same event")
	}
	if !canEnrich([]model.UsageEvent{a, a}, []model.UsageEvent{b, a, a}) {
		t.Fatal("valid expansion rejected")
	}
}
