package pricing

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/zJay26/claude-usage/internal/model"
)

func TestPriceBookValidationAndRateIsolation(t *testing.T) {
	for _, bad := range [][]byte{
		append(bytes.Clone(catalogJSON), '1'),
		bytes.Replace(catalogJSON, []byte(`"schema_version"`), []byte(`"unexpected"`), 1),
		bytes.Replace(catalogJSON, []byte("claude-haiku-5-5"), []byte("claude-opus-5-6"), 1),
		bytes.Replace(catalogJSON, []byte("100000"), []byte("110000"), 1),
		bytes.Replace(catalogJSON, []byte(`"cache_write_1h_usd_per_million": "16"`), []byte(`"cache_write_1h_usd_per_million": ""`), 1),
		bytes.Replace(catalogJSON, []byte(`"fast_multiplier": 2`), []byte(`"fast_multiplier": -1`), 1),
	} {
		if _, err := readCatalog(bad); err == nil {
			t.Error("invalid price book accepted")
		}
	}
	for _, entry := range Catalog() {
		r, ok, e := Resolve("us.anthropic."+entry.Model+"-20261229-v1:0", nil)
		if !ok || e != nil || r.CanonicalModel != entry.Model {
			t.Fatalf("%s: %+v %v", entry.Model, r, e)
		}
		*r.CacheWriteNanoPerToken = -1
		again, _, _ := Resolve(entry.Model, nil)
		if *again.CacheWriteNanoPerToken < 0 {
			t.Fatal("returned mutable catalog pointer")
		}
	}
	for _, id := range []string{"claude-haiku-5-5-20260230", "claude-opus-5-6-internal", "claude-sonnet-5-5-2026-02-30"} {
		if _, ok, _ := Resolve(id, nil); ok {
			t.Error(id)
		}
	}
	old := map[string]Override{"claude-haiku-5-5": {AliasOf: "claude-sonnet-5"}, "claude-custom": {AliasOf: "claude-opus-5"}}
	kept, err := NormalizeSavedOverrides(old)
	if err != nil || len(kept) != 1 || kept["claude-custom"].AliasOf != "claude-opus-5" || len(old) != 2 {
		t.Fatal(kept, err)
	}
}

func TestPromptBoundariesAndTokenConservation(t *testing.T) {
	for _, tc := range []struct {
		input int64
		usd   string
	}{{100000, "0.009991500"}, {100001, "0.049958000"}} {
		b, err := NewBuilderForBasis(map[string]Override{"claude-alias": {AliasOf: "claude-haiku-5-5"}}, FastWeightedBasis)
		if err != nil {
			t.Fatal(err)
		}
		event := model.UsageEvent{Model: "claude-alias", Usage: model.TokenUsage{Input: tc.input, CachedInput: 100, Output: 1, Total: tc.input + 1}}
		if err = b.Add(event); err != nil {
			t.Fatal(err)
		}
		if got := b.Summary(); got.USD != tc.usd || got.PricedTokens != tc.input+1 {
			t.Fatal(got)
		}
	}
	b, _ := NewBuilderForBasis(nil, FastWeightedBasis)
	x, y := b.EmptySummary(), b.EmptySummary()
	event := model.UsageEvent{Model: "claude-opus-5-5", ServiceMode: model.ServiceMode{ServiceMode: model.ModeFast}, Usage: model.TokenUsage{Input: 31, CacheWriteInput: 31, CacheWrite5m: 10, CacheWrite1h: 20, Total: 31}}
	if err := b.Distribute(event, b, x); err != nil {
		t.Fatal(err)
	}
	if got := x.Summary(); got.USD != "0.000420000" || got.CacheWrite5mUSD != "0.000100000" || got.CacheWrite1hUSD != "0.000320000" || got.UnpricedTokens != 1 || got.FastSurchargeUSD != "0.000210000" {
		t.Fatal(got)
	}
	event.Model = "claude-unknown"
	if err := b.Distribute(event, b, y); err != nil {
		t.Fatal(err)
	}
	if err := x.MergeSummary(y); err != nil || !reflect.DeepEqual(x.Summary(), b.Summary()) {
		t.Fatal(err, x.Summary(), b.Summary())
	}
	if x.MergeSummary(x) == nil || b.Distribute(event, y, y) == nil {
		t.Fatal("duplicate destinations should fail")
	}
}

func TestUnsupportedFastIsNotSilentlyStandard(t *testing.T) {
	b, _ := NewBuilderForBasis(nil, FastWeightedBasis)
	e := model.UsageEvent{Model: "claude-haiku-5-5", ServiceMode: model.ServiceMode{ServiceMode: model.ModeFast}, Usage: model.TokenUsage{Input: 3, CacheWriteInput: 2, CacheWrite1h: 2, Total: 3}}
	if err := b.Add(e); err != nil {
		t.Fatal(err)
	}
	if v := b.Summary(); v.USD != "0.000000000" || v.CacheWrite1hUSD != "0.000000000" || v.UnpricedTokens != 3 || v.PricedTokens != 0 {
		t.Fatal(v)
	}
}
