package pricing

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

//go:embed catalog.json
var catalogJSON []byte

type catalogDB struct {
	Version int            `json:"schema_version"`
	Date    string         `json:"as_of"`
	Source  string         `json:"source"`
	Catalog []CatalogEntry `json:"catalog"`
	ids     map[string]int
	rates   map[string]ResolvedRate
}

var book = mustCatalog()
var builtInCatalog = book.Catalog
var CatalogAsOf = book.Date

func mustCatalog() catalogDB {
	d, err := readCatalog(catalogJSON)
	if err != nil {
		panic(err)
	}
	return d
}
func readCatalog(raw []byte) (catalogDB, error) {
	var d catalogDB
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, err
	}
	if dec.Decode(new(any)) != io.EOF || d.Version != 1 || d.Source != "https://platform.claude.com/docs/en/about-claude/pricing" || len(d.Catalog) == 0 {
		return d, fmt.Errorf("invalid price book")
	}
	if _, err := time.Parse(time.DateOnly, d.Date); err != nil {
		return d, err
	}
	d.ids = map[string]int{}
	d.rates = map[string]ResolvedRate{}
	for i := range d.Catalog {
		e := &d.Catalog[i]
		if e.DisplayName == "" || e.FastMultiplier < 0 || e.FastMultiplier > 2 || e.LongMultiplier < 0 || e.LongMultiplier > 10 ||
			(e.LongAbove != 0 && e.LongAbove != 100000 && e.LongAbove != 200000) || (e.LongAbove == 0 && e.LongMultiplier != 0) {
			return d, fmt.Errorf("invalid rules for %s", e.Model)
		}
		for _, id := range append([]string{e.Model}, e.Aliases...) {
			if _, found := d.ids[id]; found || !claudeName.MatchString(id) {
				return d, fmt.Errorf("invalid or duplicate model %q", id)
			}
			d.ids[id] = i
		}
		e.Source = d.Source
		e.SnapshotPatterns = []string{e.Model + "-YYYYMMDD", e.Model + "-YYYY-MM-DD"}
		rate, err := resolvedFromEntry(e.Model, *e)
		if err != nil || rate.CacheWriteNanoPerToken == nil || rate.CacheWrite1hNanoPerToken == nil {
			return d, fmt.Errorf("invalid price for %q: %v", e.Model, err)
		}
		d.rates[e.Model] = rate
	}
	return d, nil
}
func (d *catalogDB) rate(name, id string) (ResolvedRate, error) {
	r := d.rates[id]
	r.RequestedModel = name
	// Public callers own the returned optional rates.
	a, b := *r.CacheWriteNanoPerToken, *r.CacheWrite1hNanoPerToken
	r.CacheWriteNanoPerToken = &a
	r.CacheWrite1hNanoPerToken = &b
	return r, nil
}

// A local alias may have become a published model since the last launch.
// Keep official rates authoritative without blocking startup or losing other aliases.
func NormalizeSavedOverrides(in map[string]Override) (map[string]Override, error) {
	local := map[string]Override{}
	for k, v := range in {
		if _, ok := resolveBuiltIn(k); !ok {
			local[k] = v
		}
	}
	return NormalizeOverrides(local)
}
