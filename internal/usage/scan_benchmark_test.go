package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/zJay26/claude-usage/internal/store"
)

// BenchmarkWarmScan checks discovery, cursor reads and a real insert in a large home.
func BenchmarkWarmScan(b *testing.B) {
	ctx := context.Background()
	root := b.TempDir()
	home := filepath.Join(root, "home")
	dir := filepath.Join(home, "projects", "test")
	if err := os.MkdirAll(dir, 0700); err != nil {
		b.Fatal(err)
	}
	st, err := store.Open(filepath.Join(root, "state", "db.sqlite"))
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	n := 0
	appendEvent := func(index int) {
		n++
		f, err := os.OpenFile(filepath.Join(dir, fmt.Sprint(index)+".jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
		if err != nil {
			b.Fatal(err)
		}
		if err = json.NewEncoder(f).Encode(message(fmt.Sprint(n), counters(10, 0, 0, 4))); err != nil {
			b.Fatal(err)
		}
		if err = f.Close(); err != nil {
			b.Fatal(err)
		}
	}
	for i := range 10000 {
		appendEvent(i)
	}
	s := Scanner{Store: st}
	scan := func(count int64) {
		result, err := s.Scan(ctx, []string{home}, false)
		if err != nil || result.Files != 10000 || result.EventsInserted != count {
			b.Fatalf("%+v %v", result, err)
		}
	}
	scan(10000)
	b.ReportAllocs()
	for b.Loop() {
		appendEvent(0)
		scan(1)
	}
}
