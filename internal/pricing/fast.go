package pricing

import (
	"fmt"
	"time"

	"github.com/zJay26/claude-usage/internal/model"
)

const FastWeightedBasis = "claude_fast_weighted"

var FastRulesAsOf = CatalogAsOf
var FastRulesSource = book.Source + "#fast-mode-pricing"

func ValidBasis(basis string) bool {
	return basis == "" || basis == Basis || basis == FastWeightedBasis
}

func NewBuilderForBasis(overrides map[string]Override, basis string, locations ...*time.Location) (*Builder, error) {
	if !ValidBasis(basis) {
		return nil, fmt.Errorf("不支持的计价口径 %q", basis)
	}
	b, err := NewBuilder(overrides)
	if err != nil {
		return nil, err
	}
	if len(locations) > 0 {
		b.location = locations[0]
	}
	if basis != "" {
		b.basis = basis
	}
	return b, nil
}

// Unknown models and custom rates never inherit a Fast price by name prefix.
func FastMultiplier(canonical string) (int64, int64, bool) {
	entry, ok := resolveBuiltIn(canonical)
	if !ok || entry.FastMultiplier == 0 {
		return 0, 0, false
	}
	return entry.FastMultiplier, 1, true
}

func evaluateWithBasis(event model.UsageEvent, overrides map[string]Override, basis string) (evaluatedEvent, error) {
	out, err := evaluateEvent(event, overrides)
	if err != nil {
		return out, err
	}
	out.mode = event.ServiceMode.Normalized().ServiceMode
	for _, n := range []int64{out.regularNano, out.cachedNano, out.cacheWriteNano, out.outputNano} {
		out.baseNano, err = checkedAdd(out.baseNano, n)
		if err != nil {
			return out, err
		}
	}
	if basis != FastWeightedBasis || out.mode != model.ModeFast || out.pricedTokens == 0 {
		return out, nil
	}
	n, d, ok := FastMultiplier(out.canonical)
	if !ok {
		out.write5m, out.write1h = 0, 0
		out.reasons = append(out.reasons, UnpricedReason{Kind: "fast_multiplier_missing", Model: event.Model, Tokens: out.pricedTokens, Detail: "没有已确认的 Claude Fast API 单价"})
		out.unpricedTokens += out.pricedTokens
		out.pricedTokens = 0
		out.regularNano, out.cachedNano, out.cacheWriteNano, out.outputNano = 0, 0, 0, 0
		return out, nil
	}
	for _, cost := range []*int64{&out.regularNano, &out.cachedNano, &out.write5m, &out.write1h, &out.outputNano} {
		before := *cost
		*cost, err = tokenCost(before, 1, n, d)
		if err != nil {
			return out, err
		}
		out.surchargeNano, err = checkedAdd(out.surchargeNano, *cost-before)
		if err != nil {
			return out, err
		}
	}
	out.cacheWriteNano, err = checkedAdd(out.write5m, out.write1h)
	return out, err
}
