# 13 — Accounting and telemetry contract

Request **outcome** is independent of **resource consumption**.

## Counters

| Field | Meaning |
|---|---|
| `requests_total` | Quota consumed = success + failed + cancelled |
| `requests_rejected` | Admissions that never executed (no-account 503, 4xx) |
| `requests_attempted` | Derived: success + failed + cancelled + rejected |
| `requests_quota_consumed` | Alias of `requests_total` |
| `requests_reserved` | In-flight; always ≥ 0; 0 when idle |

## Usage policy

| Case | Outcome | Request quota | Tokens / credits | Source |
|---|---|---|---|---|
| success non-stream / stream | success | consumed | accounted | `upstream` else `estimator` |
| validation / malformed JSON | rejected | no | 0 | `none` |
| no available accounts | rejected | no | 0 | `none` |
| provider error before first byte | failed | consumed | estimated input if the provider call started | `estimator` |
| provider error / truncate after partial output | failed | consumed | observed output + estimated/upstream input | `stream_observed` / `upstream` |
| timeout / cancel before provider | cancelled | consumed | 0 | `none` |
| timeout / cancel after provider, no output | cancelled | consumed | estimated input | `estimator` |
| mid-stream client disconnect | cancelled | consumed | estimated input + observed output | `stream_observed` |
| late usage chunk on clean EOF | success | consumed | upstream | `upstream` |
| missing final usage on clean EOF | success | consumed | estimator | `estimator` |

Credits are never estimated. They are recorded only from a Kiro `meteringEvent`.

`rejected` ignores any token fields on Commit.

## Settlement writes

`Commit` writes two groups of rows:

- The ledger: the `api_key_usage` rows (period and lifetime), the reservation
  release and `api_keys.last_used_at`. Quota checks and the portal totals read
  only these rows.
- The history: one `request_events` row and the `usage_hourly` bucket.

Normally both groups commit in one transaction. When a history write fails,
the transaction is rolled back, the ledger is committed again on its own, and
each history row is retried by itself. A fresh transaction is required because
SQLite aborts a whole transaction once a write hits a corrupt page; even
`ROLLBACK TO` a savepoint does not make it usable again. `Commit` then returns
`*apikey.HistoryError` ("usage recorded, request history not saved: …") and
the usage stays recorded. Any other error means nothing was recorded.

## Soft and strict mode

- Request limit: always exact reservation when set.
- Token / credit limits with `enforcement_mode=soft` (default): checked at
  admission against what earlier requests used; requests in flight may
  overrun them.
- Token / credit limits with `enforcement_mode=strict`: each request reserves
  its worst-case cost at admission and is refused with `insufficient_quota`
  when the balance cannot cover it. Settlement releases the reservation and
  charges the actual cost. See [billing-and-pricing.md](../billing-and-pricing.md#soft-and-strict-limits).
- Every reservation (request slot, credits, tokens) lives on the period row
  the request was admitted in and is released from that row, whatever the
  outcome and even when the ledger write fails.

## Observability

`apikey.UnsettledReservations()` counts handler exits that reserved but never
`Note()`d an outcome. Production expectation: 0. Panic recovery Notes
`internal_error` so that path does not increment the counter.

Portal and API-key counters (process-local, same style; no high-cardinality
labels such as apiKeyID or requestID):

- `AuthOK` / `AuthFail`
- `QuotaRejectTokens` / `QuotaRejectCredits` / `QuotaRejectRequests`
- `ReservationsActive` — in-flight reserved slots in this process
- `UnsettledReservations` — must stay 0
- `EventPersistErrors`
- `PortalSessionsActive`
- `PortalSSEConnectionsActive` / `PortalSSEConnectionsTotal`
- `PortalSSEReconnects`
- `PortalSSEReplays` / `PortalSSEReplayedEvents`
- `PortalSSEReplayTruncated`
- `PortalSSESlowClients`
- `PortalQueryTotal` / `PortalQueryErrors` / last `PortalQueryDurationMs`
- `PortalSessionReauthFailures` — SSE noticed a dead session (max ~5s)
- `UsageCleanupDurationMs` / `UsageCleanupRows`
- `SQLiteBusyErrors` / `SQLiteWriteErrors`

`ObservabilitySnapshot()` dumps these for tests and diagnostics.

## Store health

`apikey.StoreHealthSnapshot()` counts key-store write failures since process
start. `GET /admin/api/api-keys` returns it as `storeHealth`, and the admin
API Keys page shows a warning while `status` is not `ok`.

| Field | Meaning |
|---|---|
| `status` | `corrupt` after any SQLite corruption error (stays until restart), `degraded` within 1 h of another write error, else `ok` |
| `usageErrors` | Settlements or reservations that recorded nothing |
| `historyErrors` | Settlements whose usage was recorded but whose event or hourly row was not |
| `cleanupErrors` | Failed hourly retention runs |
| `corruptErrors` | Errors with SQLite code `SQLITE_CORRUPT` or `SQLITE_NOTADB` |
| `lastErrorAt` / `lastErrorOp` / `lastError` | Unix time, class (`usage`, `history`, `cleanup`) and message of the latest error |
