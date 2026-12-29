# Accounting contract / 计量约定

The unit of accounting is a provider request, with a message identity fallback. File paths and session IDs are associations, not deduplication namespaces. Request/message aliases connect copies even when an earlier copy lacked `requestId`. One request may yield several usage rows only when an authoritative iteration list explicitly separates the calls. Iterations replace the top-level usage.

`request_sources` preserves every observed home/path association. Repeated `home` filters use an `EXISTS` union predicate so mirrors cannot multiply aggregate rows. SQLite ingest transactions atomically persist events, identities and file cursors. API queries use SQLite read snapshots; related session statistics and prices share the same query filter and revision cache. Amounts are computed on query, never stored as historical billable charges.

Counters are signed 64-bit integers with checked input addition. Amounts are integer USD nanodollars (nine decimal places). Input is inclusive of both cache categories. The unknown write lifetime is `cache_write_input - cache_write_5m - cache_write_1h`; it is never silently priced as 5 minutes. Output includes thinking. Missing thinking detail does not invent additional output.

Incomplete usage can be enriched by a monotonic final record. Confirmed usage accepts cache-lifetime/known-mode enrichment and later iteration accounting that retains the original message. Conflicting finalized identity, model or counters produce diagnostics and retain confirmed usage. A stale partial mirror never downgrades a final record. Identity-poor records are either diagnosed with a UUID fallback or omitted when no usable identity exists.

Source files are append-only inputs. The cursor stores byte offset, size, modification time and a SHA-256 prefix fingerprint. A half-written last line waits for completion. Large discarded content is streamed without materializing conversation bodies. Bad metadata is diagnosed, and parsing continues at the next newline. File disappearance retains history; a truncated or changed consumed prefix sets a durable rebuild requirement. `scan --rebuild` / an explicit dashboard approval resets derived statistics and rebuilds from currently available files, so deleted history can disappear only with this action.

Windows WSL discovery runs with 10-second list and 20-second home-query deadlines. WSL transcript scans run in hidden worker processes with a 45-second deadline, using SQLite transactions for crash rollback. Other roots remain independently queryable; failed-source history is preserved. Linux distributions are addressed as their default user. Non-default WSL Claude directories not exposed in that environment can be added manually as UNC paths.

The database's creation-time IANA timezone is reused across all roots and restarts. Event UTC timestamps and stored local calendar keys keep daily totals stable, including daylight-saving transitions. A browser's timezone does not redefine the ledger.

The public API is an equivalent-price estimate. It excludes subscriptions, discounts, batch discounts, service/tool surcharges and real invoice reconciliation. Explicit Fast metadata is required to apply Fast rates. Unsupported Fast or legacy long-context pricing remains unpriced; the Standard comparison basis is available separately. Unknown future Claude models retain all tokens.

## Price book and aggregation

The binary embeds [catalog.json](../internal/pricing/catalog.json). The Pages build injects that same validated catalog into the synthetic demo. The catalog records its source and date, five rates per million tokens, supported Fast multipliers and input thresholds. Prices refer to the [Claude API price table](https://platform.claude.com/docs/en/about-claude/pricing). Provider spelling normalization does not introduce provider-specific regional charges. Retained legacy rates are marked in the file. Newly published names supersede same-name local aliases when loading saved settings. Other local entries are retained.

Each iteration is evaluated at its own prompt length. For Haiku 5.5, lengths strictly above 100,000 inclusive input tokens use the higher tier. Unknown write lifetimes and unavailable rates contribute unpriced tokens. Thinking stays within output. An unrecorded speed is included in regular usage and also reported separately as unknown. The API returns decimal strings in USD to nine places. Estimated cost includes the Fast premium when known. The premium and component totals must not be added again.

SQLite maintains daily counters by local date, model, recorded speed and prompt band, plus per-session model counts and the latest event time. Raw events remain authoritative. Existing databases backfill these derived tables on first open. Inserts, replacements, deletes and rollback maintain them in the ledger transaction. Partial time bounds, task or source attribution and other unsupported filters use raw records. Price changes require no scan. HTTP response caching is limited to 32 entries of up to 512 KiB, keyed by request, accounting day, revision and applicable price overrides. Relative windows and complete-hour queries bypass it.

## Analysis API

`GET /api/v1/analytics` defaults to `claude_fast_weighted`. It accepts the dashboard filters and the Standard basis. The response includes totals, models, speeds, model/speed pairs, roles, iterations, top tasks, daily activity and findings. Tasks are ordered by token volume, with 12 roots per page. A selected `task` can be a root or descendant session key. Its timeline has 30 events per page. The `turn` field contains the full filtered provider request for that session across all pages. A request may have several iterations. Fork origins are informational. Context ancestors have zero direct cost. Cycles are broken deterministically. Unlinked sessions and unsupported rates remain visible.

The anonymous key is `jsonl-unknown`. A literal session ID starting with that prefix is escaped with an additional `jsonl-unknown:` prefix. Use the returned key for filters. The same tree and filters constrain `GET /api/v1/export?task=...`. The export contains local metadata, so inspect paths, titles and identifiers before sharing.

## Anomaly rules

At least three active dates in the preceding seven local calendar days are needed. Prior days can be read outside a day-based display range for comparison only. A partially elapsed day may change as more requests arrive.

- Volume must at least double and grow by at least 10,000 tokens against the active-day mean. The largest positive difference is shown per task, model, project and iteration type. These dimensions overlap.
- Cache-read share of total input must fall at least 20 percentage points. Current and pooled reference input must each be at least 10,000 tokens.
- Fast or delegated usage must reach 50% of total tokens and rise at least 25 percentage points. Current usage must reach 10,000 tokens.

For a share change, the driver is the largest positive change in one task's contribution to the share, using the denominator of each period. Cache drops use the non-read fraction. These observations cannot identify intent, quality, or a counterfactual cost saving.

## Rebuild safety

Rebuilds use a private sibling database with the same machine identity and accounting timezone. The live revision is checked inside the replacement transaction. Unavailable history, malformed metering, conflicts, cancellation and concurrent changes prevent replacement. A previously diagnosed and approved rewritten or truncated file can retire events if its replacement is nonempty and fully read. Check the file before approving. Staging requires temporary disk space for the replay and WAL. Ordinary scans skip files with unchanged size and modification time. A rewrite preserving both can be invisible until the next change. Appends still verify the previously read prefix.
