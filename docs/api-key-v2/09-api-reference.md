# 09 — API reference

See [03-api-contract.md](03-api-contract.md) for envelopes and field lists.

## Admin (password: `X-Admin-Password` or `admin_password` cookie)

- `GET /admin/api/api-keys?q&status&quota&usage&mode&modelGroup&sort&offset&limit` returns `{apiKeys, total, storeHealth}`; `storeHealth` is described in [13-accounting-telemetry.md](13-accounting-telemetry.md#store-health). `mode` is `fixed` (some limit, `resetPolicy` lifetime), `recurring` (some limit, daily/weekly/monthly) or `unlimited` (every limit 0)
- `POST /admin/api/api-keys`
- `POST /admin/api/api-keys/batch` `{count,name?,enabled?,tokenLimit?,creditLimit?,requestLimit?,expiresAt?,resetPolicy?,enforcementMode?,modelGroups?,extraModels?,allowedModels?}`
- `GET|PUT|DELETE /admin/api/api-keys/{id}`
- `GET /admin/api/api-keys/model-options` returns `{models, unlisted}`: the names the key editor offers. `models` is what `/v1/models` lists, followed by configured routes it does not list; `unlisted` is that tail (disabled routes, or routes with no usable target).

### Per-key model access

`allowedModels` (string array) on create, batch create and `PUT` limits which client model names the key may call. Absent or `[]` means every model. On `PUT`, omitting the field keeps the current list and `[]` removes the restriction. Names are trimmed, de-duplicated and sorted; at most 500 names of at most 256 bytes each, otherwise `400`. The list is stored in `api_keys.metadata` as `{"allowedModels":[...]}`.

Matching is exact, the same rule forwarding routes use. The check runs on `/v1/messages`, `/v1/chat/completions` and `/v1/responses` right after the body is parsed, before any routing. A denied call returns `403` with type `permission_error` and the message `Model "<name>" is not enabled for this API key. Ask the administrator to grant this key access to it.` It is recorded as a `rejected` request with error code `model_not_allowed` and does not consume request quota.

`GET /v1/models` is not filtered by the list: every key sees the full catalog. `count_tokens` is not gated.

- `POST /admin/api/api-keys/{id}/reset-usage` (see below: `409 reset_lifetime` for a key that never resets)
- `POST /admin/api/api-keys/{id}/quota-grant` (see below)
- `GET /admin/api/api-keys/{id}/events` (see below)
- `POST /admin/api/api-keys/{id}/rotate`
- `POST|DELETE /admin/api/api-keys/{id}/portal-token`

### Limits, quota grants and admin history

All endpoints below answer `501` without the SQLite key store. Errors are `{error, code}`; an unknown key is `404 {error}`.

**Limits.** `tokenLimit` and `requestLimit` are integers from 0 to 1e15, `creditLimit` a finite number from 0 to 1e15; 0 means no limit of that kind. Anything else on create, batch create or `PUT` (negative, fractional for an integer limit, over 1e15, not a number) is `400 {error, code:"invalid_limit", field}` and nothing is written. The config-file fallback applies the same check.

**Key view.** List, get and every write response carry `periodEnd` (unix seconds the current period ends; `0` for a key that never resets) and `lifetimeUsage` `{tokens, credits, requests}`: all periods together. For a lifetime key it equals the usage fields; for a periodic key it is read from the lifetime row (admin path only), and left out when that read fails.

**`PUT /admin/api/api-keys/{id}`.** An absent field is unchanged. The update re-reads the key inside its transaction and writes only the columns it was sent, so a form that sends only `name` keeps every limit, including one raised by a grant since the form loaded. The period bounds move only when `resetPolicy` actually changes. Optional:
- `expect` `{name?, enabled?, expiresAt?, tokenLimit?, creditLimit?, requestLimit?, resetPolicy?, enforcementMode?}`: the values the client loaded (`expiresAt` 0 = none). If a sent one differs from the stored key: `409 {error, code:"conflict", fields:[...], apiKey}` with `apiKey` the current view, and nothing is written. Usage counters are never compared.
- `reason` (at most 500 characters, else `400 invalid_reason`), stored on the event.

**`POST /admin/api/api-keys/{id}/quota-grant`** `{kind, amount, reason?, opId}` adds `amount` to one limit of a key that never resets, in one transaction with its `grant` event. `kind` is `credits`, `tokens` or `requests`. Usage, secret, expiry, `enabled` and the other limits are untouched.
- `200 {success:true, apiKey, event, replayed:false}`.
- The same `opId` again for the same key, kind and amount: `200` with the stored `event`, the current `apiKey` and `replayed:true`; nothing is granted again. The same `opId` with anything else: `409 op_conflict`.
- `400 invalid_kind`; `400 invalid_amount` (not > 0, not finite, a fraction for tokens or requests, over 1e15, or a new limit over 1e15); `400 invalid_op_id` (`opId` must be 8 to 64 visible ASCII characters); `400 invalid_reason`; `409 limit_not_set` (that limit is 0, unlimited); `409 periodic_key` (`resetPolicy` is not `lifetime`: change the limit with `PUT` instead).

**`POST /admin/api/api-keys/{id}/reset-usage`.** A key that resets each period gets its current period's counters set to 0 (requests, tokens, credits; in-flight reservations are kept) and a `reset` event holding the counters before. The lifetime row, earlier periods and the request history are untouched. A lifetime key is refused with `409 {error, code:"reset_lifetime"}` and nothing changes: its counter is the lifetime total, so add quota instead.

**`GET /admin/api/api-keys/{id}/events?limit=50&before=<eventId>`** returns `{events, hasMore}`, newest first. `limit` is 1 to 200 (default 50; out-of-range values are clamped); `before` pages to older events (`400 invalid_cursor` when it is not a non-negative integer). It works for a deleted key id; an unknown id returns `[]`. Each event is `{id, ts, action, changes, kind, amount, reason, actor, ip}`:
- `action`: `create`, `update`, `grant`, `reset`, `rotate` or `delete`. `actor` is always `"admin"` (one shared password); `ip` is the caller's address as the admin API resolves it (empty for bulk model-group assignment). `kind` and `amount` are set on grants only (`""` and `0` otherwise).
- `changes` maps a field to `{from, to}`; a missing side is `null`. Fields use the `PUT` names: `name`, `enabled`, `expiresAt`, `tokenLimit`, `creditLimit`, `requestLimit`, `resetPolicy`, `enforcementMode`, `modelGroups`, `extraModels`, `allowedModels` (lists as arrays).
  - `create`: every field above with `from: null`.
  - `update`: only the fields whose value changed; nothing changed records no event. A toggle is an `update` with `enabled`. Bulk model-group assignment records one `update` per key whose selection changed.
  - `grant`: the raised limit, for example `tokenLimit: {from: 1000, to: 1500}`.
  - `reset`: the counters cleared, each `{from: <before>, to: 0}`: `requestsCount`, `requestsSuccess`, `requestsRefused`, `requestsFailed`, `requestsCancelled`, `requestsRejected`, `inputTokens`, `outputTokens`, `tokensUsed`, `creditsUsed`.
  - `rotate`: `{}`. `delete`: `name: {from: <name>, to: null}`.

Storage: table `api_key_admin_events` (`id`, `key_id`, `ts`, `action`, `changes` JSON, `limit_kind`, `amount`, `reason`, `actor`, `ip`, `op_id` unique when set), created with the base schema. It has no foreign key, so history outlives the key. Every admin write and its event commit in one transaction. It never stores a secret, digest or key prefix, and the request path never reads or writes it.

### Model groups

A model group is a named list of model names. A key may hold several groups plus individually picked models; it may call the union. Group objects are `{id, name, description, models, keyCount, createdAt, updatedAt}` (ids look like `mg_…`, times are Unix seconds). All endpoints answer `501` when the SQLite key store is unavailable.

In the admin UI, groups are created and edited under Models › Model groups (`#/models/groups`). The API Keys page only assigns them: the key form, the bulk assign dialog, and the group filter. Clicking a group's key count opens the API Keys list filtered to that group.

- `GET /admin/api/model-groups` returns `{groups}` sorted by name (case-insensitive)
- `POST /admin/api/model-groups` `{name, description, models}` returns `{success, group}`
- `PUT /admin/api/model-groups/{id}` `{name, description, models}` (full replace) returns `{success, group, keysUpdated}`; every key holding the group gets its effective list rewritten in the same transaction
- `DELETE /admin/api/model-groups/{id}` returns `{success}`; `409 {error, code:"group_in_use", keyCount}` while any key holds it
- `POST /admin/api/model-groups/assign` `{keyIds, add, remove}` returns `{success, updated, skippedOpen}`; all or nothing, in one transaction. `updated` counts the keys actually written. A bulk add never narrows a key that may call every model (no `allowedModels`): when `add` is non-empty such keys are skipped, their metadata untouched, and their ids are listed in `skippedOpen` (`[]` when there are none). A call whose selected keys are all of that kind, with nothing to remove, answers `200` with `updated: 0`. To restrict such a key on purpose, set its groups or models on the key itself (create, batch create or `PUT`). `409 {error, code:"would_unrestrict", keyIds}` when a restricted key would be left with no group and no extra model (which would mean every model). `400 {error, code:"unknown_keys", keyIds}` when selected keys no longer exist (deleted since they were selected); nothing is written, and the admin page drops those keys from the selection so the operator can apply again

Names are trimmed, 1–64 characters and unique ignoring case (`409 {error, code:"name_taken"}`); descriptions at most 240 characters; a group needs at least one model (same name limits as `allowedModels`). At most 200 groups, 50 per key. Other validation failures, unknown key or group ids, and an empty assign are `400`; an unknown group id in the path is `404`.

Key endpoints:

- Create and batch create accept `modelGroups` (group ids) and `extraModels` (names). `allowedModels` is used, as the extras, only when both are absent.
- The admin page sends `allowedModels` (the effective union) alongside `modelGroups` and `extraModels`. This server ignores it; a server from before model groups ignores the two new fields and reads it, so a key saved as limited from a page that outlived a rollback is still stored as limited.
- `PUT` accepts the same two fields; an absent one is unchanged. `allowedModels` sent without either clears the groups and becomes the extras, unless it equals the key's current effective list: then the groups and extras are kept, so an admin page loaded before model groups existed does not drop them on an unrelated save. A `PUT` that sends only one of the two fields and would leave a restricted key with no group and no extra model is refused with `409 {error, code:"would_unrestrict", keyIds:[id]}`; to allow every model, send both as `[]` (or `allowedModels: []`).
- A sent `modelGroups` or `extraModels` list whose entries are all blank (for example `[" "]`) is `400` on key create, batch create and `PUT`, as is an all-blank `models` on group create and update. The older `allowedModels` field keeps its previous behaviour.
- Responses always carry `modelGroups` and `extraModels` as arrays. `allowedModels` stays the effective list (absent = every model); an effective list over 500 names is `400`.
- `GET /admin/api/api-keys?modelGroup=<id>` lists only keys holding that group.
- Without the SQLite store, a non-empty `modelGroups` is `501`; `extraModels` is stored as the key's single list.

Storage: groups live in the `model_groups` table. `api_keys.metadata.allowedModels` always holds the materialized union, so the request gate and an older binary rolled back onto the same database enforce it unchanged. `modelGroups` and `extraModels` are written next to it only for a key that holds groups; a key without groups is stored as `{"allowedModels":[...]}` exactly as before. If `allowedModels` no longer matches the key's stored groups and extras (an older binary edited it), the next group edit, assign or partial `PUT` treats it as a single-list key: it keeps that list, its groups are dropped, and a group edit does not rebuild it.

### Pricing

- `GET /admin/api/pricing` returns `{book, preview, versions, routeModels}`
- `PUT /admin/api/pricing` `{book, note}` saves a new version and makes it active; `400 {error, fields}` when invalid, `413` when the body exceeds 1 MiB
- `POST /admin/api/pricing/preview` `{book}` returns the draft's public read model without saving
- `GET /admin/api/pricing/versions/{v}` returns `{book}` or `404`
- `GET /admin/api/pricing/versions/{v}/changes[?against={u}]` returns `{version, base, changes, turnCost}`: what changed against the previous (or chosen) version and the typical-request price per model before and after; `400 invalid_version`, `404 version_not_found`

A key with a credit limit is refused with `403` `permission_error` (error code `model_not_priced`) for a model the active book does not price. A key in `strict` mode is refused with `429` `rate_limit_error` (error code `insufficient_quota`) when its remaining balance cannot cover the request's worst case. Both are `rejected` requests that consume no quota. The formula, soft and strict limits, and versioning are in [billing-and-pricing.md](../billing-and-pricing.md).

## Portal (cookie `portal_session`, Path=/portal)

- `POST /portal/api/session` `{key,remember?}`
- `POST /portal/api/session/token` `{token}`
- `DELETE /portal/api/session`
- `GET /portal/api/me`
- `GET /portal/api/summary`; carries `creditPrice` `{unitPrice, currency, unitName, version}`, the active book's list price, or `null` while the book is unpublished
- `GET /portal/api/usage?range&from&to&model&endpoint&status&streaming&error_code&metric`; besides the series it carries `byModel` `[{model, requests, credits, inputTokens, outputTokens, totalTokens}]` (per requested model, same range and filters, raw events only, credits then requests descending, at most 20 rows; `requests` excludes rejected requests) and `byModelFrom`, the unix second the breakdown starts at (later than `from` when raw retention does not reach back that far). Both are `null` when the breakdown cannot be read; the series is still answered. See [billing-and-pricing.md](../billing-and-pricing.md#the-buyers-usage-page)
- `GET /portal/api/events?range&from&to&model&endpoint&status&streaming&error_code&cursor&limit`
- `GET /portal/api/events/stream` SSE (`Last-Event-ID` or `after`; named events `request`, `sync_required`, `session`)

## Pages

- `GET /usage` — public portal UI
- `GET /usage/p/{portal-token}` — one-shot exchange + redirect
- `GET /locales/{lang}.json` — shared i18n
- `GET /pricing` — public pricing page (`/pricing/pricing.js`, `/pricing/pricing.css`)
- `GET /api/pricing` — published price book, public read model (`404 {"error":"pricing_not_published"}` until published; `ETag: "pricing-v{version}"`, `Cache-Control: public, max-age=60`)
- `GET /locales/pricing/{lang}.json` — pricing page strings
- `GET /brand/{name}`, `/favicon.ico`, `/apple-touch-icon.png` — public brand files (logo, favicons, web manifest) from `web/brand/`
