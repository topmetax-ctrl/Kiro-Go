# 02 — Data model

SQLite file: `{configDir}/apikeys.db`.

## Pragmas

Chosen from SQLite documentation for a single-writer process:

- `journal_mode=WAL` — readers do not block the writer
- `busy_timeout=5000` — wait 5s on lock instead of immediate SQLITE_BUSY
- `foreign_keys=ON`
- `synchronous=NORMAL` — safe with WAL on local disk
- `SetMaxOpenConns(1)` — serialize writes; **kept** after P5/P7 measurement
  (see `11-performance-results.md`)

## Tables

### schema_migrations

`version INTEGER PRIMARY KEY` — applied in order. Current schema version is
`7`. V2 added `usage_source` / `usage_estimated` and hourly
`requests_rejected`; V3 `ttfb_known` + `idx_events_key_ts_id`; V4/V5
`provider_error_details`; V6 the prompt-cache columns on `request_events`
and `usage_hourly`; V7 the `price_books` table, the credit and token
reservation counters on `api_key_usage`, and `price_version` /
`cache_write_1h_tokens` on `request_events`. V6 and V7 only add a table and
nullable or defaulted columns, so a binary from before them still runs on the
newer file (rollback needs no schema change). Each step checks for its columns
before adding them, so reopening a migrated file is a no-op.

### api_keys

| Column | Type | Notes |
|---|---|---|
| id | TEXT PK | Stable UUID; unchanged on rotate |
| name | TEXT | |
| secret_digest | TEXT UNIQUE NOT NULL | hex HMAC-SHA256 |
| key_prefix | TEXT | first 6 chars for mask |
| key_last4 | TEXT | last 4 chars |
| enabled | INTEGER | 0/1 |
| migrated | INTEGER | from legacy config |
| created_at | INTEGER | unix seconds |
| updated_at | INTEGER | |
| last_used_at | INTEGER | nullable |
| expires_at | INTEGER | nullable; 0/NULL = none |
| metadata | TEXT | JSON object, default `{}`. `allowedModels` is the effective model list the request gate reads (absent = every model). `modelGroups` (group ids) and `extraModels` (individually allowed names) record how it was chosen; `allowedModels` is always written as their union |

### api_key_quotas

| Column | Type | Notes |
|---|---|---|
| key_id | TEXT PK FK | |
| token_limit | INTEGER | 0 = unlimited |
| credit_limit | REAL | 0 = unlimited |
| request_limit | INTEGER | 0 = unlimited |
| reset_policy | TEXT | `lifetime`/`daily`/`weekly`/`monthly` |
| period_start | INTEGER | unix seconds, UTC |
| period_end | INTEGER | nullable for lifetime |
| enforcement_mode | TEXT | `soft` (default) / `strict` |

Request limits are always enforced by reservation when set, whatever the mode.
`enforcement_mode` decides token and credit limits:

- `soft` checks them at admission against what earlier requests already used.
  Requests in flight may overrun the limit by what they consume.
- `strict` also reserves each request's worst case before it runs (see
  [billing-and-pricing.md](../billing-and-pricing.md#soft-and-strict-limits))
  and counts what in-flight requests hold, so concurrent requests cannot
  overrun the limit.

### api_key_usage

| Column | Type | Notes |
|---|---|---|
| key_id | TEXT | |
| period | TEXT | `lifetime` or `YYYY-MM-DD` / `YYYY-Www` / `YYYY-MM` |
| requests_total | INTEGER | quota consumed = success+failed+cancelled |
| requests_success/failed/cancelled/rejected | INTEGER | |
| requests_reserved | INTEGER | in-flight request slots; reset to 0 on open |
| credits_reserved | REAL | credits held by in-flight strict requests; reset to 0 on open |
| tokens_reserved | INTEGER | tokens held by in-flight strict requests; reset to 0 on open |
| input_tokens / output_tokens / total_tokens | INTEGER | |
| credits | REAL | billed credits; each request adds a whole number from the price book |
| last_used_at | INTEGER | |
| PRIMARY KEY (key_id, period) | | |

Lifetime row is always maintained. Period row is maintained when reset ≠ lifetime.

A reservation is held on the period row the request was admitted in, mirrored
on the lifetime row, and released from those same rows when the request
settles, whatever its outcome. The request's usage is charged to that period
too, so a request that runs across a reset boundary never frees or consumes
the next period's quota. A request only releases what it reserved: one
admitted while the key had no request limit holds no slot and frees none.
Reset usage clears the consumed counters but leaves the reserved ones, which
belong to requests still running. If the ledger write fails even on a retry,
the charge is lost (counted in store health) but the reservation is still
released in a transaction of its own.

### request_events

Metadata only. No prompt, messages, tools, completion, Authorization, or secret.

Columns: `id INTEGER PK` (exposed as `eventId`; AUTOINCREMENT, used as the
stable cursor and SSE id), `request_id`, `key_id`, `ts`, `endpoint`,
`client_model`, `effective_model`, `status_code`, `status`, `input_tokens`,
`output_tokens`, `total_tokens`, `credits`, `latency_ms`, `ttfb_ms`,
`ttfb_known` (1 = measured, including 0 ms; 0 + `ttfb_ms=0` = unavailable),
`stream`, `cancelled`, `error_code`, `sanitized_error`, `usage_source`,
`usage_estimated`, `cache_read_tokens`, `cache_write_tokens`,
`price_version`, `cache_write_1h_tokens`.

`cache_read_tokens` / `cache_write_tokens` are nullable: NULL means the
upstream did not report prompt-cache figures (every row from before V6, the
native Kiro path, rejected admissions); `0` is a reported zero. Both are parts
of `input_tokens`, never added to it. Only forwarded requests record them,
from the same usage the admin activity event shows.

`price_version` is the price book version that priced the row's `credits`.
It is NULL when the row was not priced: rejected admissions, models the book
does not list, rows from before V7. `cache_write_1h_tokens` is the 1-hour tier
part of `cache_write_tokens`, NULL when the upstream did not report the split.
`effective_model` is the model that served the request: what the upstream
reported, else the route target's model, else the client's.

`requests_attempted` is derived: success+failed+cancelled+rejected.
`requests_quota_consumed` = `requests_total`.

Indexes:

- `request_events(key_id, ts DESC)`
- `request_events(key_id, ts DESC, id DESC)` — cursor pages
- `request_events(key_id, status, ts DESC)`
- `request_events(key_id, effective_model, ts DESC)`

### usage_hourly

`(key_id, hour_utc)` unique. Counters matching the event metrics for charts.
`cache_read_tokens` / `cache_write_tokens` sum the reported figures and
`cache_input_tokens` sums the input of only the requests that reported them,
so a cache hit rate is `cache_read_tokens / cache_input_tokens`.

### price_books

| Column | Type | Notes |
|---|---|---|
| version | INTEGER PK AUTOINCREMENT | one row per save; never updated or deleted |
| created_at | INTEGER | unix seconds |
| author | TEXT | `system` for the seed, `admin` for saves from the admin page |
| note | TEXT | at most 240 characters |
| body | TEXT | the `billing.Book` JSON |

The highest version is the active book. A fresh store is seeded with the
built-in default book, unpublished. See
[billing-and-pricing.md](../billing-and-pricing.md).

### model_groups

| Column | Type | Notes |
|---|---|---|
| id | TEXT PK | `mg_` + 16 hex characters |
| name | TEXT | unique, case-insensitive (`idx_model_groups_name`) |
| description | TEXT | optional |
| models | TEXT | JSON array of model names |
| created_at / updated_at | INTEGER | unix seconds |

At most 200 groups, and at most 50 groups per key. Editing a group rewrites
the `allowedModels` of every key that holds it, in the same transaction.
The table is created with `CREATE TABLE IF NOT EXISTS`, so it needs no schema
version bump, and a binary from before model groups ignores it.

A binary from before model groups edits only `allowedModels` and leaves
`modelGroups` and `extraModels` behind. When `allowedModels` is no longer the
union those fields give, the stored list wins: the key is read and shown as a
single-list key (no groups, `extraModels` = `allowedModels`), so editing it can
never bring the stale groups' models back.

### import_state

One row per one-time import. `config_api_keys` records that the keys from
`config.json` were copied into the store. Once it is done the import never
runs again, so a key deleted in the store is not brought back from the
config mirror on the next start.

### portal_tokens

One current token per key (regenerate replaces). `token_digest` UNIQUE,
`prefix`, `created_at`, `expires_at` nullable, `revoked_at` nullable.

### portal_sessions

`id_digest` PK, `key_id`, `expires_at`, `created_at`. TTL default 12h.

## Retention

| Data | Default | Config |
|---|---|---|
| `request_events` | 30 days | `usageRetentionDays` |
| `usage_hourly` | 365 days | fixed V1 |
| lifetime usage | permanent | |
| keys / quotas | until delete | |

Cleanup: hourly, `DELETE … WHERE ts < ? LIMIT 500` loop.

## In-memory / config leftovers

`config.ApiKeys[].Key` remains for rollback. Usage fields in that slice become
a snapshot at import time and are no longer updated. Once the store is
attached it is the only source of keys: the config list is never consulted for
authentication, and a store that cannot be read fails closed with `503`.
