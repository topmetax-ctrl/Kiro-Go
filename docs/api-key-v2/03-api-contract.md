# 03 — API contract

## /v1 compatibility (unchanged envelopes)

Claude: `{type:"error",error:{type,message}}`  
OpenAI: `{error:{type,message}}`

| Condition | Status | type | message |
|---|---|---|---|
| missing / unknown | 401 | authentication_error | Invalid or missing API key |
| disabled | 401 | authentication_error | API key disabled |
| expired | 401 | authentication_error | API key expired |
| token quota | 429 | rate_limit_error | token limit exceeded |
| credit quota | 429 | rate_limit_error | credit limit exceeded |
| request quota | 429 | rate_limit_error | request limit exceeded |
| no keys configured | 401 | authentication_error | API key authentication is required but no keys are configured |
| key store unreadable | 503 | api_error | API key store unavailable, try again shortly |
| model not allowed for the key | 403 | permission_error | Model "X" is not enabled for this API key. Ask the administrator to grant this key access to it. |
| credit-limited key, model without a price | 403 | permission_error | Model "X" has no price yet, so this credit-limited key cannot use it. Ask the administrator to add it to the price list. |
| strict key, balance below the request's worst case | 429 | rate_limit_error | This request may cost up to N credits but the key has M left. (`tokens` for a token limit) |

The last two are decided right after the model allowlist check, before any
upstream call, and are recorded as `rejected` requests (error codes
`model_not_priced` and `insufficient_quota`) that consume no quota. See
[billing-and-pricing.md](../billing-and-pricing.md).

`/v1/stats` still returns `{"error":"Invalid or missing API key"}` on any auth
failure.

## Admin — existing

Unchanged paths and existing JSON field names. Additive fields on `apiKey` view:

`requestLimit`, `expiresAt`, `resetPolicy`, `enforcementMode`, `status`,
`tokensRemaining`, `creditsRemaining`, `requestsRemaining`, `hasPortalToken`,
`requestsSuccess`, `requestsFailed`, `requestsCancelled`, `requestsRejected`,
`requestsAttempted`, `requestsQuotaConsumed`,
`tokenEnforcement` and `creditEnforcement` (`"soft"` or `"strict"`, following
`enforcementMode`), `requestEnforcement` (`"reserved"` or `"none"`),
`periodEnd` (unix seconds; `0` for a key that never resets) and
`lifetimeUsage` `{tokens, credits, requests}` (all periods together; equal to
the usage fields for a lifetime key; left out when the lifetime row cannot be
read).

`enforcementMode=soft` (the default) checks token and credit limits against
what earlier requests used, so requests in flight may overrun them a little.
`enforcementMode=strict` reserves each request's worst-case cost at admission
and refuses it with `insufficient_quota` when the balance cannot cover it.
Request limits are always reserved exactly when set.

`credits` and `creditLimit` are billed credits from the price book. Each
request is charged a whole number of credits for the model the client asked
for.

`requestsCount` remains = `requests_total` (= quota consumed) for old UI.

### New admin routes

| Method | Path | Body / result |
|---|---|---|
| POST | `/admin/api/api-keys/{id}/rotate` | `{success,id,key,apiKey}` |
| POST | `/admin/api/api-keys/batch` | `{count,name?,…quota}` → `{success,count,keys:[{id,name,key,apiKey}]}` once; `count` 1–100 |
| POST | `/admin/api/api-keys/{id}/portal-token` | `{success,token,url,expiresAt}` once |
| DELETE | `/admin/api/api-keys/{id}/portal-token` | `{success:true}` |
| POST | `/admin/api/api-keys/{id}/quota-grant` | `{kind:"credits"\|"tokens"\|"requests", amount, reason?, opId}` → `{success, apiKey, event, replayed}`; lifetime keys with that limit set only |
| GET | `/admin/api/api-keys/{id}/events?limit&before` | `{events:[{id, ts, action, changes, kind, amount, reason, actor, ip}], hasMore}` newest first; works for a deleted key |
| POST | `/admin/api/api-keys/{id}/reset-usage` | `{success, apiKey}`; clears the current period of a periodic key only |

Admin key error codes (`{error, code}`): `invalid_limit` (400, with
`field`), `invalid_reason` (400), `invalid_kind`, `invalid_amount`,
`invalid_op_id` (400), `invalid_cursor` (400, events), `conflict` (409, with
`fields` and the current `apiKey`), `op_conflict`, `limit_not_set`,
`periodic_key`, `reset_lifetime` (409). Details, event `changes` and the
`api_key_admin_events` table are in
[09-api-reference.md](09-api-reference.md#limits-quota-grants-and-admin-history).

### Pricing routes

| Method | Path | Body | Response |
|---|---|---|---|
| GET | `/admin/api/pricing` | – | `{book, preview, versions:[{version, createdAt, author, note, published, models}], routeModels:[string]}`; `preview` is the public read model with every row, hidden ones included |
| PUT | `/admin/api/pricing` | `{book, note}` | 200 `{book, preview}` (the saved book, a new version, active at once) · 400 `{error, fields:[{field, message}]}` · 413 as 400 when the body exceeds 1 MiB |
| POST | `/admin/api/pricing/preview` | `{book}` | 200 public read model of the draft, every row, aliases included · 400 and 413 as above. Nothing is saved |
| GET | `/admin/api/pricing/versions/{v}` | – | `{book}` · 404 `{"error":"not found"}` |
| GET | `/admin/api/pricing/versions/{v}/changes[?against={u}]` | – | `{version, base, changes:[{scope, key, field, kind, before, after}], turnCost:[{model, displayName, beforeCredits, afterCredits, beforePrice, afterPrice, deltaPct, currency}]}`; `against` defaults to the newest version below `v`, and `base` is null for the first version · 400 `{error, code:"invalid_version"}` · 404 `{error, code:"version_not_found"}`. See `docs/billing-and-pricing.md` for field order and null rules |
| GET | `/api/pricing` | – | public, no auth: the published book's visible rows, without aliases. 404 `{"error":"pricing_not_published"}` while unpublished. `Cache-Control: public, max-age=60`, `ETag: "pricing-v{version}"`, 304 when `If-None-Match` matches |
| GET | `/pricing` | – | `web/pricing.html`, always served; the page shows the unpublished state itself. Only `/pricing/pricing.js` and `/pricing/pricing.css` are served beside it |
| GET | `/brand/{name}`, `/favicon.ico`, `/apple-touch-icon.png` | – | public brand files from `web/brand/`; the name must match `^[a-z0-9][a-z0-9._-]*\.(svg|png|ico|webmanifest)$`, otherwise 404. `Cache-Control: public, max-age=86400` |

`fields[].field` names the book path (`currency`, `models[2].multiplier`,
`packages[0].credits`, `note`). `versions` lists the newest 50.

List query: `q`, `status` (`active|disabled|expired|exhausted`), `quota`
(`unlimited|credits|tokens|requests`), `usage` (`high|never|recent`),
`mode` (`fixed|recurring|unlimited`), `modelGroup`,
`sort` (`created_desc` default, `name`, `last_used`, `usage`), `offset`, `limit`
(default 50, max 200). Empty query still returns `{apiKeys,total}`.

Create/update accept optional `requestLimit`, `expiresAt` (unix seconds),
`resetPolicy`, `enforcementMode`. Limits are 0 to 1e15 (`tokenLimit` and
`requestLimit` integers, `creditLimit` finite); 0 means no limit. Update
writes only the fields it is sent and accepts optional `expect` (values the
client loaded; a stale one is `409 conflict`, nothing written) and `reason`.

### Overview route

| Method | Path | Query | Response |
|---|---|---|---|
| GET | `/admin/api/overview` | `hours=N` (1 to 8784), or `from`/`to` (ms), or nothing for all time | One read-only answer for the admin Overview page: `generatedAt`, `range`, `status`, `coverage`, `kpis`, `series`, `tokens`, `performance`, `top`, `providers`, `resources`, `attention`. 400 `{error}` for a malformed range. Response types: `overviewResponse` in `proxy/admin_overview.go` |

- Sources: totals, series and Top Keys from `usage_hourly`; latency
  percentiles, Top Models (by the model the client asked for), the 5m/1h
  cache-write split and pricing coverage from `request_events` (raw
  retention); upstream attempts, provider health and route outcome counters
  from the metrics store. The Kiro pool is excluded where the source can tell
  it apart. The metrics cost estimate is never read; no key secret is
  returned.
- Times are epoch ms. `null` means no data or not measurable, `0` a real zero.
  `prev` is the previous window of equal length, null unless that window is
  fully covered (recording before it, no gap, checkable by the metrics).
- Credits are price-book credits from the first request charged under a book
  (`coverage.credits.from`). Before it the stored credits are the upstream's
  own metering, another unit, so every credit and amount figure before it is
  `null`, never 0: the KPI, each series point and the Top Keys and Top Models
  credits and amounts. `kpis.credits.prev` also needs the previous window to
  start at or after that request.
- Amount is credits times the unit price of each request's own price version
  (raw retention); older hours use the book active at the end of the hour.
  Top Keys values whole hours with the book active in that hour too (raw rows
  value only the hours a book was created in and the partial edge hours), so
  a request admitted under one version that settles in a later hour after a
  new book can make `top.keys.total.amount` differ slightly from
  `kpis.credits.amount`.
- Route outcome counters count one outcome per logical forwarded request. A
  request that falls through to the Kiro pool after a failed forward attempt
  records that attempt but no outcome: the pool is out of scope.
- `performance.attemptsPerRequest` divides upstream attempts by the outcome
  counters' total for the hours they cover, and by the key store's requests
  (rejected excluded, Kiro-pool-served keyed requests included) for earlier
  hours. The key store stands in only from the first whole hour of complete
  logical data (`coverage.logical.from`): an hour before it can hold a
  fraction of the traffic without being empty, so the gap test cannot flag
  it.
- Gap detection and attempts start at the first whole hour after the latest
  metrics reset (global or per provider), which the metrics state file keeps.
- The overview reads the key store through its read-only pool only. Without
  that pool it reads nothing: the key-store blocks are `null`, the status is
  `unknown` with reason `store_unhealthy`, and a `store_unhealthy` attention
  item is listed. The overview caches are warmed once in the background a few
  seconds after the key store opens.
- A range edge inside raw retention is cut exactly; an older edge hour is
  taken whole and `range.from`/`range.to` say so. Day buckets are UTC+7.
- Named thresholds (gap, low success, key quota and expiry, provider health)
  live as commented constants at the top of `proxy/admin_overview.go`.

## Portal

Identity comes from cookie `portal_session` (HttpOnly, SameSite=Lax, Path=/portal,
Secure when TLS). **No `keyId` query parameter is honored.**

| Method | Path | Auth | Result |
|---|---|---|---|
| POST | `/portal/api/session` | body `{key,remember?}` | sets cookie, `{ok:true}`. `remember=true` persists 30 days; otherwise a session cookie (server TTL 12h) |
| POST | `/portal/api/session/token` | body `{token}` | same (used by `/usage/p/…` exchange) |
| DELETE | `/portal/api/session` | cookie | clears cookie |
| GET | `/portal/api/me` | cookie | name, masked, status, expiry |
| GET | `/portal/api/summary` | cookie | cards + remaining + next reset |
| GET | `/portal/api/usage` | cookie | chart series (see filter + resolution) |
| GET | `/portal/api/events` | cookie | cursor-paged raw history |
| GET | `/portal/api/events/stream` | cookie | replayable SSE public events |

### Unified filter query

`range`, `from`, `to`, `model`, `endpoint`, `status`, `streaming`,
`error_code` apply to **usage, events, and SSE**. `keyId` / `apiKeyId`
are ignored. The key is always the portal session principal.

| Param | Notes |
|---|---|
| `range` | `LIVE` `1H` `6H` `24H` `7D` `30D` `CUSTOM` (default `LIVE` on the portal; API still defaults empty range to 24H) |
| `from` `to` | unix seconds UTC; required for `CUSTOM`; `from < to`; max 365 days |
| `model` | exact match on `client_model` or `effective_model` |
| `endpoint` | exact (`openai` / `claude` / `responses`) |
| `status` | `success` `failed` `cancelled` `rejected` |
| `streaming` | `true`/`false` (`stream` accepted as alias) |
| `error_code` | public taxonomy (`error` accepted as alias) |
| `metric` | chart allowlist only; never interpolated into SQL |
| `cursor` `limit` | history keyset pagination (`limit` default 50, max 200) |
| `after` / `Last-Event-ID` | SSE replay cursor = `eventId` |

Timestamps in the API are UTC. The frontend may display local time.

### Raw vs aggregate

`request_events` is the raw store (~30 days). `usage_hourly` is the
aggregate store (~365 days). Request history never pretends to have
row-level data past raw retention. Charts pick a resolution:

| Span | Unfiltered | Dimension filter |
|---|---|---|
| ≤ 6h inside raw window | 1m from `request_events` | 1m from `request_events` |
| ≤ 24h inside raw window | 5m from `request_events` | 5m from `request_events` |
| ≤ 7d | 1h from `usage_hourly` | 15m from `request_events` (clipped to raw) |
| longer | 1h from `usage_hourly` | 1h from `request_events` (clipped to raw) |

Responses include `resolution`, `bucketSeconds`, `source`, `truncated`,
`rawAvailableFrom`, `dataRetention`.

Chart metrics allowlist: `requests_attempted`, `requests_quota_consumed`,
`input_tokens`, `output_tokens`, `total_tokens`, `credits`,
`success_rate`, `latency`, `ttfb`. All series are returned; `metric=`
only validates. The portal UI does not send it and derives its own charts
from the points.

Each point also carries `ttfbSamples` (requests behind `avgTtfbMs`) and
`cacheReadTokens`, `cacheWriteTokens`, `cacheInputTokens` (input of the
requests that reported cache figures; the hit rate is read / cacheInput).
Older rows count as not reported.

History pagination is `ORDER BY ts DESC, id DESC` with an opaque cursor
encoding `(ts, id)`. `event_id` is SQLite AUTOINCREMENT, so it is a
stable identity. UUID `requestId` is not used as a cursor.

### SSE

```
id: 105
event: request
data: {public event}

: ping
```

Reconnect sends `Last-Event-ID`. Handoff is subscribe-first, then
high-water, then replay `(lastId, highWater]`, then live with
`eventId` dedupe. Replay is capped at 500 matching events. If the
matching backlog exceeds the cap the stream stays **200** (a 4xx
would stop `EventSource`) and emits:

```
id: <highWater>
event: sync_required
data: {"reason":"replay_truncated","lastEventId":N,"highWater":M,"replayed":K}
```

The client must refetch summary + history + series, then continue
live. `id: highWater` advances `Last-Event-ID` so the next reconnect
does not re-request the same overflow. A slow client is disconnected
(bounded buffer) and must replay. Session is re-checked every 5s;
logout, disable, token revoke, and TTL close the stream. Heartbeats
are SSE comments, not fake request events. The stream opens with
`retry: 3000`.

`ttfbMs` is nullable. Unknown is `null`, never `0`. `0` means a
measured zero.

Portal JSON errors: `{error,code}` with codes `invalid_api_key`,
`api_key_disabled`, `api_key_expired`, `invalid_portal_token`,
`portal_token_expired`, `portal_session_expired`, `invalid_range`,
`range_too_large`, `invalid_cursor`, `invalid_metric`, `invalid_filter`,
`internal_error`.

`GET /usage` serves `web/usage.html`.  
`GET /usage/p/{token}` exchanges the portal token for a session and 302s to
`/usage` (token must not remain in the address bar).

## Public event DTO

```json
{
  "eventId": 1,
  "requestId": "...",
  "timestamp": "2026-08-18T05:00:00Z",
  "endpoint": "openai",
  "clientModel": "claude-sonnet-4.5",
  "effectiveModel": "claude-sonnet-4.5",
  "model": "claude-sonnet-4.5",
  "statusCode": 200,
  "status": "success",
  "inputTokens": 100,
  "outputTokens": 20,
  "totalTokens": 120,
  "credits": 0.12,
  "latencyMs": 800,
  "ttfbMs": 120,
  "streaming": true,
  "errorCode": "",
  "usageSource": "upstream",
  "usageEstimated": false,
  "cacheReadTokens": 80,
  "cacheWriteTokens": 0
}
```

`cacheReadTokens` / `cacheWriteTokens` are the parts of `inputTokens` the
upstream reported as read from / written to its prompt cache. They are absent
when it reported nothing; `0` is a reported zero. They come only from the
attempt that answered the client, never from a failed attempt that was retried
on another target.

`credits` is the whole number of billed credits the price book charged; `0`
for rejected requests and models the book does not list.

The portal adds `credit` to a priced event: the price book version, model
row, multiplier and per-kind lines that produced `credits`, sent only when
re-pricing with that version gives exactly the stored figure. See
`docs/billing-and-pricing.md`, "The buyer's usage page".

Public `errorCode` taxonomy: `validation_error`, `authentication_failed`,
`api_key_disabled`, `api_key_expired`, `model_not_allowed`, `model_not_priced`,
`insufficient_quota`, `request_quota_exceeded`,
`token_quota_exceeded`, `credit_quota_exceeded`, `no_available_accounts`,
`provider_rate_limited`, `provider_error`, `provider_timeout`,
`client_cancelled`, `server_timeout`, `internal_error`,
`unsettled_reservation`.

Portal responses omit `apiKeyId` (`PortalView` clears it). Never includes
provider, account, route, credentials, prompt, or raw upstream errors.

`ttfbMs` is time to the first byte written to the client (including a fast
error envelope). Unknown is `null`. A measured zero is `0`. Admissions that
never reached a provider can still show `0` if the 4xx/5xx body was written
in the same millisecond.
