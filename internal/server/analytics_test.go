package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zJay26/claude-usage/internal/model"
	"github.com/zJay26/claude-usage/internal/pricing"
	"github.com/zJay26/claude-usage/internal/store"
)

func TestAnalysisRequestsReferencesAndExports(t *testing.T) {
	ctx := context.Background()
	t.Setenv("CLAUDE_USAGE_TIMEZONE", "Asia/Shanghai")
	st, err := store.Open(filepath.Join(t.TempDir(), "stats.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	overrides := map[string]pricing.Override{}
	srv := &Server{Store: st, LoadPricingOverrides: func() (map[string]pricing.Override, error) { return overrides, nil }}
	handler := srv.Handler()
	for _, m := range []model.SessionInfo{{SessionID: "A", Title: "Parent"}, {SessionID: "B", ParentSessionID: "A"}, {SessionID: "C", ParentSessionID: "B"}, {SessionID: "fork", ForkedFromID: "A"}} {
		if err = st.UpsertSession(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, st.Location())
	add := func(id, session, name, speed string, days int, input, cached int64) {
		t.Helper()
		ok, e := st.InsertEvent(ctx, model.UsageEvent{ID: id, TurnID: "shared", SessionID: session, Model: name,
			Timestamp: now.AddDate(0, 0, -days), ProjectPath: "/mock", ServiceMode: model.ServiceMode{ServiceMode: speed}, Usage: model.TokenUsage{Input: input, Total: input, CachedInput: cached},
			Provenance: model.ProvenanceSessionJSONL, Confidence: model.ConfidenceExact}, "fixture.jsonl")
		if e != nil || !ok {
			t.Fatal(id, e)
		}
	}
	for i := 1; i <= 7; i++ {
		add(fmt.Sprint(i), "A", "claude-opus-5-5", "standard", i, 10000, 8500)
	}
	for i := range 31 {
		add(fmt.Sprint(100+i), "C", "claude-opus-5-6", "fast", 0, 1000, 0)
	}
	add("main", "A", "claude-custom", "unknown", 0, 500, 0)
	add("fork", "fork", "claude-opus-5-5", "standard", 0, 800, 0)
	get := func(path string, status int, v any) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/"+path, nil))
		if w.Code != status {
			t.Fatalf("%s: %d %.250s", path, w.Code, w.Body.String())
		}
		if v != nil {
			if e := json.Unmarshal(w.Body.Bytes(), v); e != nil {
				t.Fatal(path, e)
			}
		}
		return w
	}
	const filter = "?date=2026-10-11&task=B"
	var report analysisReport
	first := get("analytics"+filter, 200, &report)
	if report.Selected != "A" || report.Summary.Usage.Total != 31500 || report.Summary.Estimate.UnpricedTokens != 500 || report.Summary.Children != 31000 || report.Summary.Events != 32 || len(report.Members) != 3 || !report.Members[1].ContextOnly || report.Members[1].Usage.Total != 0 || !reflect.DeepEqual(report.Members[0].SubtreeEstimate, report.Summary.Estimate) {
		t.Fatalf("invalid task aggregation: %+v", report.Summary)
	}
	if len(report.Timeline) != 30 || report.BaselineDays != 7 || len(report.Findings) != 4 || len(report.Activity) != 1 || report.Activity[0].Total != 31500 {
		t.Fatal(report.BaselineDays, len(report.Timeline), report.Findings, report.Activity)
	}
	for _, finding := range report.Findings {
		if finding.Samples != 7 || len(finding.Drivers) == 0 || finding.Drivers[0].Key != "A" || finding.Drivers[0].Delta <= 0 || finding.Drivers[0].Share != (finding.Kind != "volume") {
			t.Fatal(finding)
		}
	}
	for _, e := range report.Timeline {
		if e.SessionID == "C" && e.Turn.Usage.Total != 31000 {
			t.Fatal("clipped or mixed request")
		}
		if e.SessionID == "A" && e.Turn.Usage.Total != 500 {
			t.Fatal("other session included")
		}
	}
	var page analysisReport
	get("analytics"+filter+"&events_offset=30", 200, &page)
	if len(page.Timeline) != 2 || page.Summary.Usage != report.Summary.Usage {
		t.Fatal("pagination changed accounting")
	}
	var rows []model.UsageEvent
	get("export"+filter, 200, &rows)
	if len(rows) != 32 {
		t.Fatal("reference days or sibling leaked", len(rows))
	}
	for _, e := range rows {
		if e.SessionID == "fork" || e.LocalDate != "2026-10-11" {
			t.Fatal(e)
		}
	}
	get("export?task=missing", 404, nil)
	get("analytics?mode=invalid", 400, nil)
	get("analytics?cost_basis=unknown", 400, nil)
	hit := get("analytics"+filter, 200, nil)
	if !strings.Contains(hit.Header().Get("Server-Timing"), "hit") || first.Body.String() != hit.Body.String() {
		t.Fatal("response cache missed")
	}
	overrides["claude-custom"] = pricing.Override{AliasOf: "claude-opus-5-6"}
	var repriced analysisReport
	get("analytics"+filter, 200, &repriced)
	if repriced.Summary.Estimate.UnpricedTokens != 0 || repriced.Summary.Estimate.USD == report.Summary.Estimate.USD {
		t.Fatal("stale rates")
	}
	add("extra", "C", "claude-opus-5-6", "standard", 0, 100, 0)
	var updated analysisReport
	get("analytics"+filter, 200, &updated)
	if updated.Summary.Usage.Total != 31600 || updated.Revision == report.Revision {
		t.Fatal("stale ledger")
	}
	var fast analysisReport
	get("analytics"+filter+"&mode=fast", 200, &fast)
	if fast.Summary.Usage.Total != 31000 || !fast.Members[0].ContextOnly || len(fast.Findings) > 0 {
		t.Fatal("filter scope")
	}
	var tree struct {
		Items []taskNode `json:"items"`
	}
	get("session-tree?date=2026-10-11&limit=1&cost_basis=claude_fast_weighted", 200, &tree)
	if len(tree.Items) != 3 || tree.Items[0].SubtreeUsage != updated.Summary.Usage || !reflect.DeepEqual(tree.Items[0].SubtreeEstimate, updated.Summary.Estimate) {
		t.Fatal("tree differs from task report", len(tree.Items))
	}
	for _, path := range []string{"summary?since=7d", "timeseries?complete_hours=1&bucket=hour&date=2026-10-11"} {
		if w := get(path, 200, nil); strings.Contains(w.Header().Get("Server-Timing"), "hit") {
			t.Fatal("cached clock-dependent query", path)
		}
	}
}

func TestTaskRootResolutionIsStableAtCyclesAndDeepChains(t *testing.T) {
	m := map[string]model.SessionInfo{"a": {ParentSessionID: "b"}, "b": {ParentSessionID: "a"}, "orphan": {ParentSessionID: "absent"}, "fork": {ForkedFromID: "a"}}
	ranks := map[string]int64{"a": 10, "b": 20, "orphan": 15, "fork": 11}
	for i := 1; i <= 10000; i++ {
		id := fmt.Sprint(i)
		m[id] = model.SessionInfo{ParentSessionID: fmt.Sprint(i - 1)}
	}
	ranks["10000"] = 30
	roots := resolveRoots(ranks, m)
	if roots["10000"] != "1" || roots["b"] != "a" || roots["a"] != "a" || roots["orphan"] != "orphan" || roots["fork"] != "fork" {
		t.Fatal("wrong roots")
	}
	page, n := rankPage(ranks, m, 1, 1)
	if n != 4 || len(page) != 2 {
		t.Fatal(n, page)
	}
}
