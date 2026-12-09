# 09 — API reference

See [03-api-contract.md](03-api-contract.md) for envelopes and field lists.

## Admin (password: `X-Admin-Password` or `admin_password` cookie)

- `GET /admin/api/api-keys?q&status&quota&usage&sort&offset&limit` returns `{apiKeys, total, storeHealth}`; `storeHealth` is described in [13-accounting-telemetry.md](13-accounting-telemetry.md#store-health)
- `POST /admin/api/api-keys`
- `POST /admin/api/api-keys/batch` `{count,name?,enabled?,tokenLimit?,creditLimit?,requestLimit?,expiresAt?,resetPolicy?,enforcementMode?,allowedModels?}`
- `GET|PUT|DELETE /admin/api/api-keys/{id}`
- `GET /admin/api/api-keys/model-options` returns `{models, unlisted}`: the names the key editor offers. `models` is what `/v1/models` lists, followed by configured routes it does not list; `unlisted` is that tail (disabled routes, or routes with no usable target).

### Per-key model access

`allowedModels` (string array) on create, batch create and `PUT` limits which client model names the key may call. Absent or `[]` means every model. On `PUT`, omitting the field keeps the current list and `[]` removes the restriction. Names are trimmed, de-duplicated and sorted; at most 500 names of at most 256 bytes each, otherwise `400`. The list is stored in `api_keys.metadata` as `{"allowedModels":[...]}`.

Matching is exact, the same rule forwarding routes use. The check runs on `/v1/messages`, `/v1/chat/completions` and `/v1/responses` right after the body is parsed, before any routing. A denied call returns `403` with type `permission_error` and the message `Model "<name>" is not enabled for this API key. Ask the administrator to grant this key access to it.` It is recorded as a `rejected` request with error code `model_not_allowed` and does not consume request quota.

`GET /v1/models` is not filtered by the list: every key sees the full catalog. `count_tokens` is not gated.
- `POST /admin/api/api-keys/{id}/reset-usage`
- `POST /admin/api/api-keys/{id}/rotate`
- `POST|DELETE /admin/api/api-keys/{id}/portal-token`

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
