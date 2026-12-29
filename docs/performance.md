# v0.2.0 performance measurements

2026-12-29 · Linux amd64 · Intel Xeon Platinum 8573C · Go 1.26.12 · 9 logical CPUs available to the Go benchmark. Both builds ran in the same shared environment. Times vary with CPU load, disk cache and data distribution.

## Dashboard

The baseline is `c71008d`, whose store, HTTP and pricing packages match v0.1.2. The exact same [benchmark](../internal/server/dashboard_benchmark_test.go) ran on both revisions. It creates one million synthetic events across 10,000 sessions and 2,000 root tasks, using one model, Fast on every seventh event and a fixed input/output distribution. These are all-history queries without user filters. Each measured endpoint performs SQLite reads, any required accounting and JSON serialization through an in-process HTTP handler.

The first two timing columns measure the mean of three requests, each with a fresh HTTP handler and an empty response cache. Database setup and one warm-up are outside timing. OS and SQLite pages can be warm. The last two columns reuse a handler after warming its cache. All times are in milliseconds.

| Query | Baseline fresh | v0.2.0 fresh | Fresh speedup | Baseline repeated | v0.2.0 repeated |
| --- | ---: | ---: | ---: | ---: | ---: |
| Task tree, 20 roots | 17,566.555 | 148.506 | 118.3× | 16,358.562 | 0.403 |
| Summary | 3,400.531 | 4.488 | 757.7× | 3,613.447 | 0.030 |
| Daily timeseries | 4,058.232 | 1.999 | 2,030.1× | 4,073.077 | 0.037 |
| Fast-weighted estimate | 15,263.166 | 3.499 | 4,361.7× | 16,445.846 | 0.117 |
| Model breakdown | 5,670.852 | 13.201 | 429.6× | 5,538.954 | 0.048 |

All five fresh-handler queries exceeded the 100× target for this fixture. This is a small synthetic sample. It does not measure application startup, HTTP transport, rendering, arbitrary filters or the new analytics endpoint. A selected task, minute range or source filter can require raw rows. The new analysis endpoint reads every matching event to preserve iteration, attribution and anomaly evidence. The first open of a large legacy database also pays an indexing cost. More distinct models and days increase summary work.

## Scanning

The [incremental benchmark](../internal/usage/scan_benchmark_test.go) creates 10,000 files, ingests them, appends one new record to an existing file per pass and verifies one billed addition. Five passes averaged 408.39 ms on the baseline and 61.02 ms in v0.2.0, a 6.7× improvement. Allocations fell from 555,839 to 110,753 per pass. Enumeration and file metadata checks are still linear in file count. The scanner verifies the old prefix on changed files.

A separate single-file smoke run imported 1,800 requests across 83 sessions in 2.48 s with the released v0.1.2 Linux executable and 1.35 s with the local v0.2.0 build. This single observation is sensitive to load. Initial import maintains new indexes and can cost more for other workloads. No whole-application multiplier is claimed.

## Reproduce

Run from the v0.2.0 checkout with Go 1.26. Use a disposable worktree for the older revision and copy only the two benchmark files into it. The database and transcripts are generated in test temporary directories. Allow several GB of free space and sufficient time for the old implementation.

```bash
base=$(mktemp -d)
git worktree add --detach "$base/old" c71008d
cp internal/server/dashboard_benchmark_test.go "$base/old/internal/server/"
cp internal/usage/scan_benchmark_test.go "$base/old/internal/usage/"
for dir in "$base/old" .; do
  (
    cd "$dir" || exit 1
    CLAUDE_USAGE_BENCH_MILLION=1 go test -count=1 -timeout=20m -run '^$' \
      -bench '^BenchmarkDashboardHTTP$' -benchtime=3x ./internal/server
    go test -count=1 -run '^$' -bench '^BenchmarkWarmScan$' -benchtime=5x ./internal/usage
  )
done
```

The correctness suite compares optimized reads to raw ledger traversal before and after backfill, rollback, updates and deletions. Run `go test ./internal/store ./internal/pricing ./internal/usage ./internal/server` to check accounting separately from throughput.
