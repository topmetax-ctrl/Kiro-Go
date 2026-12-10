# Billing and pricing

Kiro-Go charges API keys in **credits**. A request's credits come from the
**price book**, a list of models with a price for each. The administrator edits
the book on the admin Pricing page and publishes it on the public `/pricing`
page. This document explains how a charge is computed, when it is taken, how
soft and strict limits use it, and how the book is edited and versioned.

The pricing code lives in three places:

- `billing/` holds the domain: the book, quotes, estimates, validation and the
  public read model. It does no I/O.
- `apikey/price_books.go` stores the book's versions.
- `proxy/pricing_billing.go` (admission and charging) and
  `proxy/pricing_api.go` (admin and public HTTP) connect the two.

## Credits

One credit is one "standard token", a Sonnet-class input token. A credit
balance therefore reads like a token budget for the default model. Every
other model and token kind is priced relative to it.

A key's `creditLimit` and its used `credits` are billed credits. Each request
adds a whole number of them. The key's `tokenLimit` keeps its own meaning:
raw tokens, cache included, unweighted. A key can have either limit, both, or
neither.

## The formula

Every request's usage is split into five token kinds:

| Kind | Meaning |
|---|---|
| input | prompt tokens that were not read from or written to the cache |
| output | generated tokens |
| cache read | prompt tokens read from the upstream's prompt cache |
| cache write 5m | prompt tokens written to the cache with the 5-minute lifetime |
| cache write 1h | prompt tokens written to the cache with the 1-hour lifetime |

Each model in the book has a **multiplier**. Each kind has a **weight**, set
once for the whole book (`defaults`) or overridden per model. The charge is:

```
credits = ceil(multiplier × Σ tokens[kind] × weight[kind])
```

The multiplier says how expensive the model is ("Opus costs twice Sonnet").
The weights say how expensive each kind is relative to a fresh input token
("a cache read costs a twentieth"). The two are independent, so changing one
model's price never changes another's.

The result is rounded up per request. The ledger only ever adds whole numbers,
so totals never drift, and no request is free by rounding.

The upstream reports usage in its own dialect. The proxy normalizes the total
prompt so that it includes the cache figures, then splits it back into kinds:
input is the prompt minus cache reads and cache writes. The 1-hour figure is
the part of the cache write the upstream reported as 1-hour. Any cache write
whose tier the upstream did not report is billed at the 5-minute rate,
Anthropic's default lifetime.

### Worked example

The built-in book prices Claude Sonnet 5.5 (alias `claude-sonnet-5`) with
multiplier 1 and Claude Opus 5.5 (alias `claude-opus-5-thinking`) with
multiplier 2. Both use these weights: input 1, output 5, cache read 0.05,
cache write 5m 1.25, cache write 1h 2.

Take a typical coding-assistant request whose prompt is mostly cached:

| Kind | Tokens | Weight | Weighted |
|---|---|---|---|
| input | 1,000 | 1 | 1,000 |
| output | 300 | 5 | 1,500 |
| cache read | 100,000 | 0.05 | 5,000 |
| cache write 5m | 1,500 | 1.25 | 1,875 |
| cache write 1h | 500 | 2 | 1,000 |
| **sum** | | | **10,375** |

On Sonnet the request costs 10,375 credits. On Opus it costs
2 × 10,375 = 20,750 credits. Counted as raw tokens, the same request is
103,300 tokens. Most of it is a cheap cache read, which is why credits rather
than raw tokens are the fair measure of cost.

## Which model is priced

A request is priced by the model **the client asked for**. That is the same
exact name that forwarding routes and the key's model allowlist match. A
model's row matches its own name and any of its aliases. When a route
forwards the request to another model, for example a fallback target, the
request is still billed at the requested model's price. The model that
actually served it is recorded as the event's `effectiveModel`. That is the
model the upstream reported, else the route target's model, else the
client's.

## When a request is charged

The charge is computed once, when the request settles, from the book that was
active when the request was **admitted**. A book saved while the request runs
neither reprices it nor makes it free, and the event records the admission
version. Every inference path is priced the same way: forwarded routes, the
Kiro pool, chat completions, responses and the local web-search loop.

- **Success, failed and cancelled** requests are charged for the usage they
  consumed. That includes a stream the upstream cut halfway, and a web-search
  loop that failed after a round had already run.
- **Rejected** requests (refused at admission, never executed) are never
  charged.
- **Refused** requests are those the model answered with a refusal instead of
  an answer: Anthropic `stop_reason: "refusal"`, OpenAI chat
  `finish_reason: "content_filter"` or a `refusal` delta (on every choice),
  Responses refusal parts, Gemini safety finishes or a blocked prompt, and
  Kiro refusal stop reasons. They are stored with status `refused`, the
  provider's stop reason and the refusal category. They are charged like a
  success, with one exception taken from Anthropic's own billing of refusals:
  an Anthropic-dialect refusal before any output (`output_tokens` 0) whose
  category is `cyber`, `general_harms` or absent is charged 0 credits.
  `bio`, `frontier_llm`, `reasoning_extraction` and refusals after some
  output are charged as usual, and other providers' refusals are charged
  normally (`billing.RefusalWaived` holds the policy). A waived event keeps
  its usage as received and its book version, so its would-be charge can be
  explained. A refused request still counts against request, token and rate
  limits, and never triggers a retry, a fallback or a provider cooldown.
- A forwarded chat completions stream reports usage only when the client
  sets `stream_options.include_usage`. When the request has no top-level
  `stream_options` key at all, the proxy adds
  `"stream_options":{"include_usage":true}` right after the body's opening
  brace, keeping every byte the client sent, and drops the usage-only chunk
  (a non-null `usage` beside `choices` that are empty, null or missing) from
  what it relays. The key is then charged the upstream's own figures. A
  client that sent `stream_options` in any form, `false` and `null`
  included, gets its body byte-identical and its stream untouched. Other
  chunks are relayed as the upstream sends them, so a provider that adds
  fields once usage is on (OpenAI's `"usage":null` on every chunk, or usage
  on the last content chunk) shows those fields to the client.
- Some providers refuse the added field, by name, with a generic
  `Bad Request`, or behind a bridge that turns the refusal into a `500`. When
  the attempt that carried the added field is answered `400`, `422` or `500`
  before anything reached the client, the same connection is retried once
  with the client's own body, whatever the error says. The client never sees
  the first answer, and the key is charged one request, not a failed one plus
  a retry; the first attempt is not recorded as a provider error or a failed
  attempt either. When the retry is answered `2xx`, the provider and the
  model sent to it (the route's target model, else the client's) are
  remembered in memory for 6 hours, and those
  requests go out without the field, charged from the output estimate below;
  other models of the same provider are still asked for usage. One warning
  is logged per provider and model each time it is remembered, with the
  status of the refusal. When the retry fails too, its error goes to the
  client through the normal path and nothing is remembered, so a request
  that is bad on its own costs one extra round trip.
- When the upstream still reports no usage for a successful forwarded
  request, the key is charged the request body's prompt estimate as input
  and an estimate of the relayed content as output: text, thinking and
  tool-input deltas on Anthropic streams, delta content, reasoning
  (`reasoning_content` or `reasoning`) and tool-call arguments on OpenAI chat
  streams, or the same blocks of a non-stream body. The event is flagged
  `usageEstimated`.
- A model the book does not list is charged 0 credits. Only keys without a
  credit limit can get that far (see below).

Each priced event records the book version that priced it
(`request_events.price_version`), so an old charge can always be explained
after the prices change. Unpriced and rejected rows store NULL.

On the Kiro pool path, account and global statistics keep Kiro's own metering
credits. The key is charged from the price book like every other path.

The Kiro upstream never reports cache figures, so a Kiro request is priced as
if its whole prompt were fresh input. The worked example above costs 10,375
credits on a forwarded route and 104,500 on the Kiro path (103,000 prompt
tokens at weight 1 plus 300 output tokens at weight 5). Decide how
to price the Kiro path, for example a lower multiplier on its models, before
re-enabling it for credit-billed keys.

Tokens spent by an upstream attempt that failed and was retried on another
target are absorbed by the operator. Only the attempt that answered the
client is charged. Its cache figures are the only ones on the key's event.

## Models without a price

A key with a credit limit cannot use a model the active book does not price,
because there is no way to charge it. Such a request is refused before any
upstream call:

- status `403`, type `permission_error`, error code `model_not_priced`
- message: `Model "X" has no price yet, so this credit-limited key cannot use
  it. Ask the administrator to add it to the price list.`

The refusal is recorded as a rejected request and consumes no quota. Keys
without a credit limit are unaffected.

## Soft and strict limits

Every key has an enforcement mode for its token and credit limits.

**Soft** is the default. At admission the key is checked against what earlier
requests have already used. A request is admitted while the key is below its
limits. Because a request's cost is only known when it finishes, requests
running at the same time can overrun a limit by what they consume. The overrun
is bounded by the number of requests in flight.

**Strict** makes the limit hard **at admission**. Before the request runs, the
proxy reserves its worst-case cost:

- **credits**: every prompt token at the model's dearest prompt weight (a full
  1-hour cache write costs more than a fresh read), plus the whole output
  budget at the output weight, times the multiplier;
- **tokens**: the prompt estimate plus the output budget.

The output budget is the request's `max_tokens` (`max_completion_tokens` or
`max_output_tokens` on the OpenAI and Responses endpoints), or 32,000 when the
request sets none. The estimate caps the output budget at 1,000,000 tokens and
the prompt at 10,000,000, so a huge `max_tokens` cannot overflow it into a
small number.

The reservation is atomic. It succeeds only while used plus reserved plus this
request stays within each limit, so concurrent requests can never reserve past
it. When the remaining balance cannot cover the estimate, the request is
refused before any upstream call:

- status `429`, type `rate_limit_error`, error code `insufficient_quota`
- message: `This request may cost up to N credits but the key has M left.`
  (`tokens` for a token limit)

The refusal is recorded as a rejected request and consumes no quota. A key
whose balance is fully used or fully held by requests in flight is refused
with the ordinary `credit limit exceeded` / `token limit exceeded` error.

When the request settles, whatever the outcome, the reservation is released
and the actual charge is taken. A strict request therefore never pays the
estimate, only what it really cost.

The actual charge can still exceed the reservation, and so take the key past
its limit. The prompt estimate is made from the body the client sent, while the
upstream can be sent more: memory context the proxy injects, or the history a
Responses request pulls in through `previous_response_id`. Strict stops a key
from **starting** a request it cannot cover; it does not cut a running request
off.

Because strict reserves the worst case, a strict key cannot spend the last
worst-case request's worth of its balance. A Sonnet request with a
5,000-token prompt and a 32,000-token output budget reserves
5,000 × 2 + 32,000 × 5 = 170,000 credits, so a key with 50,000 credits left
is refused it even if the
request would really cost 5,000. Sell credit packages on soft keys, and keep
strict for keys where a hard stop matters more than using the whole balance.

Reservations are held on the usage period the request was admitted in. A
request that runs across a reset boundary is charged to the period it started
in and never frees or uses the next period's quota. Periods roll at 00:00 UTC,
which is 07:00 in Saigon. Reservations are cleared when the proxy starts,
since no request survives a restart.

Request limits are always enforced by reservation when they are set,
whatever the mode.

When the key store cannot be read, a request that presents a key is refused
with `503` instead of being served, even with `requireApiKey` off: an
unverifiable key is never treated as anonymous, and its limits are never
skipped. A store that holds no keys is not an error: with `requireApiKey` on,
the single legacy `apiKey` then applies as before.

## Editing and publishing the book

The admin Pricing page (Models › Pricing, `#/models/pricing`; the old `#/pricing` link redirects there) edits the whole book: currency, unit name, list price,
default weights, the typical request used for examples, the model rows and the
credit packages. The page never computes prices itself. It asks the server
for a preview of the draft (`POST /admin/api/pricing/preview`), which returns
the same read model the public page uses, with hidden rows included.

Saving (`PUT /admin/api/pricing` with `{book, note}`) validates the book first.
An invalid book is refused with `400` and a list of every problem, each naming
its field (`currency`, `models[2].multiplier`, `packages[0].credits`,
`note`) with a machine code and its arguments. Every problem the save and
preview endpoints report has a code: a body without a book is `required` on
`book`, a body that is not valid JSON is `invalid_json` on `book` (the message
carries the parser's explanation), and a note over 240 characters is
`too_long` on `note` with the limit as its argument. A valid book is stored as
a new version and becomes active at once: the next request is priced with it.

Every value is bounded. The list price and each package price are at most
10^12 (code `max_value`, argument the maximum), package credits likewise, and
each alias at most 160 characters (code `too_long`). The save and preview
bodies are limited to 1 MiB; a larger body is refused with `413` and a
`fields` entry for `book`.

Package names must be unique, ignoring case and surrounding spaces: packages
are keyed by name in the price history, and two packages that differ only in
case would look the same to a buyer. A repeat is refused on
`packages[i].name` with code `duplicate`, whose arguments are the name and
the field that already uses it.

Two saves that race never move the active book backwards: the proxy only
replaces the active book with a higher version.

A model row can be **hidden**. A hidden row still prices requests, but the
public page does not show it. That suits older models kept for existing
users.

Aliases are routing names. They price requests but are shown only in the
admin preview, never on the public page or `GET /api/pricing`.

The book has a **published** flag. While it is off, `GET /api/pricing`
answers `404 {"error":"pricing_not_published"}` and the public page shows that
prices are not available yet. Charging does not depend on the flag: the active
book prices requests whether or not it is published. Once published, the
public API serves the visible rows with `Cache-Control: public, max-age=60`
and the ETag `"pricing-v{version}"`, so browsers revalidate cheaply and
switch to a new version within a minute.

A fresh store is seeded with a built-in default book, unpublished, so the
administrator reviews it before buyers can see it. Its multipliers follow
Anthropic's list input prices with Sonnet as 1, and its weights follow
Anthropic's per-kind ratios. The seed list price is 4,400 ₫ per million
credits. Everything is editable. The seed only applies to a store that has no
book yet; it never changes a saved book.

The seed's typical request is a measured Claude Code turn: 2,000 input,
900 output, 358,000 cache read and 12,000 one-hour cache write tokens.

| Model | Shown | Multiplier | Weights (input, output, cache read, write 5m, write 1h) | Typical request |
|---|---|---|---|---|
| Claude Haiku 5.5 | yes | 0.25 | 1, 5, 0.1, 1.25, 2 | 16,575 credits, 72.93 ₫ |
| Claude Sonnet 5.5 | yes | 1 | 1, 5, 0.05, 1.25, 2 | 48,400 credits, 212.96 ₫ |
| Claude Opus 5.5 | yes | 2 | 1, 5, 0.05, 1.25, 2 | 96,800 credits, 425.92 ₫ |
| Claude Opus 5 | hidden | 2.5 | book defaults: 1, 5, 0.1, 1.25, 2 | 165,750 credits, 729.30 ₫ |
| Claude Fable 5.2 | yes | 4 | 1, 5, 0.05, 1.25, 2 | 193,600 credits, 851.84 ₫ |
| Claude Fable 5 | hidden | 5 | book defaults: 1, 5, 0.1, 1.25, 2 | 331,500 credits, 1,458.60 ₫ |

Two rows depart from a plain reading of Anthropic's list:

- **Fable 5.2 costs exactly twice Opus 5.5** on every token kind and on every
  request: the same weights, twice the multiplier. The list prices a Fable
  cache read the same as an Opus one ($0.20 per million), which would make
  the typical request only about 1.6× Opus. Real Fable requests write about
  twice the output of Opus requests, so they already cost about 2× at list,
  and Anthropic does not publish how much faster Fable drains the
  subscription capacity it is served from. A flat 2× is the simple, safe
  price.
- **Haiku 5.5 uses its long-prompt rate.** Anthropic lists Haiku 5.5 at
  $0.10 per million input tokens for prompts up to 100K tokens and $0.50
  above. Claude Code prompts are mostly above 100K (live Haiku traffic
  averages about 150K), so the seed uses the higher rate, multiplier 0.25;
  the lower one would under-charge most Haiku requests five times over.

## Versioning

Every save creates a new version. Versions are immutable: they are never
updated or deleted. The seed is version 1, by author `system`. Saves from the
admin page are by `admin (<client ip>)`, the address the admin allowlist
checks, with the note the administrator typed (at most 240 characters). With
`trustProxy` on, that address comes from a forwarded header, so only an
address that parses is kept, without an IPv6 zone; otherwise the author is
plain `admin`. The store cuts any author to 64 bytes. Versions saved before
this rule show plain `admin`. The highest version is the active book.

`GET /admin/api/pricing` lists the newest 50 versions, and
`GET /admin/api/pricing/versions/{v}` returns any one of them. To roll back
to an older version, load it and save it again. That creates a new version
with the old prices, and the history stays complete.

### What changed between versions

`GET /admin/api/pricing/versions/{v}/changes` compares version `v` with the
newest stored version below it, or with `?against={u}` when given (any
version, older or newer). It answers:

```json
{
  "version": {"version": 3, "createdAt": "2026-12-09T03:00:00Z", "author": "admin (203.0.113.5)", "note": "Fable 2x Opus", "published": true, "models": 6},
  "base":    {"version": 2, "createdAt": "2026-12-08T10:00:00Z", "author": "admin", "note": "", "published": false, "models": 6},
  "changes": [
    {"scope": "book",    "key": "",                 "field": "unitPrice",         "kind": "changed", "before": 4400,  "after": 5000},
    {"scope": "model",   "key": "claude-fable-5-2", "field": "weights.cacheRead", "kind": "changed", "before": 0.025, "after": 0.05},
    {"scope": "model",   "key": "claude-x-1",       "field": "",                  "kind": "added",   "before": null,  "after": null},
    {"scope": "package", "key": "Pro",              "field": "price",             "kind": "changed", "before": 210000, "after": 200000}
  ],
  "turnCost": [
    {"model": "claude-fable-5-2", "displayName": "Claude Fable 5.2", "beforeCredits": 157800, "afterCredits": 193600,
     "beforePrice": 694.32, "afterPrice": 851.84, "beforeCurrency": "VND", "afterCurrency": "VND",
     "deltaPct": 22.69, "currency": "VND"}
  ]
}
```

- `version` and `base` are the history entries of the two versions. For the
  first version `base` is `null` and `changes` is empty.
- `changes` lists book fields first (`published`, `currency`, `unitName`,
  `unitPrice`, `defaults.*`, `typicalTurn.*`), then model rows (`displayName`,
  `family`, `multiplier`, `weights.*`, `aliases`, `visible`, `badge`,
  `description`), then packages by name (`credits`, `price`, `highlight`,
  `note`). Models and packages follow the newer version's order, with the
  removed ones after them in the older version's order. `kind` is `changed`,
  `added` or `removed`; added and removed rows have an empty `field` and null
  values.
- Model weights are the effective ones, the weights that are billed, so a
  change to the book defaults also shows on every model that inherits them,
  and a row that switches to its own weights with the same values shows
  nothing. `aliases` compares the set of names (reordering is not a change)
  and its values are string arrays.
- `turnCost` prices each version's own typical request, at its own list
  price, on every model present in either version, in the same order as the
  model changes. It uses the same read model as the pricing page. The
  `before*` fields (`beforeCredits`, `beforePrice`, `beforeCurrency`) are
  `null` for a new model and the `after*` fields for a removed one. Each
  side's price is in that side's own currency, `beforeCurrency` or
  `afterCurrency`. `deltaPct` is the price change in percent, rounded to two
  decimals, never `-0`; it is `null` when a side is missing, when the old
  price is 0, or when the two versions use different currencies. `currency`
  is kept for older clients: the newer version's currency, or the older
  one's for a removed model. On the first version every model has only its
  `after*` side.
- A version that is not a positive whole number (in the path or in
  `against`) is `400 {"error", "code": "invalid_version"}`; a version that
  does not exist is `404 {"error", "code": "version_not_found"}`.

If the newest version cannot be loaded when the proxy starts, the newest
version that still decodes is used instead, and a warning is logged. Only
when no saved version decodes, or the store cannot be read at all, is the
built-in default book used from memory, unpublished, until the next
successful save; that is logged as an error.

## The buyer's usage page

The usage portal shows a key's own credit spending.

- `GET /portal/api/summary` carries `creditPrice`, the active book's list
  price: `{"unitPrice": 4400, "currency": "VND", "unitName": "credit",
  "version": 2}`. It is `null` while the book is unpublished, the same rule
  as the public pricing page. A key without a credit limit gets it too, so
  its spending can still be valued.
- `GET /portal/api/usage` carries `byModel`, the key's usage per requested
  model over the same range and filters as the series: `[{"model",
  "requests", "credits", "inputTokens", "outputTokens", "totalTokens"}]`,
  sorted by credits and then requests (both descending), at most 20 rows.
  `requests` counts the requests that consumed quota (success, refused,
  failed and cancelled); rejected requests are never charged and are left
  out. The
  breakdown is read from raw request events only, because the hourly rollup
  has no model dimension. `byModelFrom` is the unix second it starts at:
  the range start, or the oldest raw event still kept (30 days by default)
  when the range reaches further back, in which case the page labels the
  breakdown as partial. The range and the retention boundary are taken from
  one clock reading, so a 30-day range on the default retention is never
  reported as partial. When the breakdown cannot be read, the series is
  still answered and `byModel` and `byModelFrom` are both `null`; the failure
  is logged.

- Each row of `GET /portal/api/events` and each `request` event of the SSE
  stream carries `credit`, how that request's credits were charged:

  ```json
  "credit": {
    "model": "claude-opus-5-5", "version": 3, "multiplier": 2,
    "lines": [
      {"kind": "input", "tokens": 2, "weight": 1, "units": 2},
      {"kind": "cacheRead", "tokens": 145580, "weight": 0.05, "units": 7279},
      {"kind": "cacheWrite1h", "tokens": 3003, "weight": 2, "units": 6006},
      {"kind": "output", "tokens": 532, "weight": 5, "units": 2660}
    ],
    "raw": 31894, "credits": 31894, "unitPrice": 4400, "currency": "VND"
  }
  ```

  `lines` lists the kinds the request used (`input` is the uncached part,
  then `cacheRead`, `cacheWrite5m`, `cacheWrite1h`, `output`); `units` is
  tokens × weight, `raw` their sum × the multiplier, `credits` that rounded
  up. The server re-prices the stored figures with the book version that
  charged the request (`request_events.price_version`), through the same
  formula as the charge (`Book.Explain` shares it with `Book.Quote`), and
  sends `credit` only when that gives exactly the stored `credits`. Requests
  that were never priced (before credit billing, unpriced models, rejected)
  have no `credit`. A waived refusal (`creditsWaived: true`, `credits` 0)
  carries the `credit` its usage would have cost, with `"waived": true`.
  `unitPrice` and `currency` are present only when that
  version was published. Old versions are read once per process and kept in
  memory; the active one never needs a read. Nothing on the request path
  changes.
- Each event also carries `result`, the status as the pages show it:
  `success`, `incomplete` (a success that stopped at a limit such as
  `max_tokens` or `length`; counted as success in every rollup), `refused`,
  `failed`, `cancelled` or `rejected`, plus `stopReason` and
  `refusalCategory` when the provider reported them (empty on rows written
  before schema v8). The success rate counts refused requests in the
  denominator and not the numerator.
- The page shows the full credit number with a thin bar of where it came
  from (uncached input, cache read, cache write, output, in the Input cell's
  colours) and one legend for the table. Clicking a row opens the request:
  exact tokens, each kind's weight and credits, the multiplier, rounding, the
  charged total and its value at the version's list price.

The breakdown, the raw-event series and the events list run on a separate
read-only connection to the key store (two connections, `mode=ro`,
`query_only`). Authentication, admission and settling keep the main
connection, so a usage page scanning weeks of events never delays inference
requests. If the read-only connection cannot be opened, a warning is logged
and these reads share the main connection as before.

## Brand files

The public pages (`/pricing`, `/usage`) load their logo, favicons and web
manifest from `web/brand/`. These routes need no authentication and answer
`GET` and `HEAD` only:

- `/brand/<name>` serves `web/brand/<name>` when the name matches
  `^[a-z0-9][a-z0-9._-]*\.(svg|png|ico|webmanifest)$` and the file exists.
  Any other name, a missing file or a directory is `404`, so nothing else
  under `web/` is reachable this way. Files are opened inside
  `web/brand/` as a root, so a symlink there that points outside it is `404`
  too.
- `/favicon.ico` and `/apple-touch-icon.png` serve the files of the same name
  in `web/brand/`, for browsers and iOS that look for them at the site root.
- Responses carry `Cache-Control: public, max-age=86400` and
  `X-Content-Type-Options: nosniff`. A `.webmanifest` is served as
  `application/manifest+json`, `.svg` as `image/svg+xml`, `.png` as
  `image/png` and `.ico` as `image/x-icon`. An SVG also carries
  `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline';
  sandbox`, so a replaced file cannot run script when opened on its own.

## Reference

- Endpoints and error envelopes: [api-key-v2/03-api-contract.md](api-key-v2/03-api-contract.md)
  and [api-key-v2/09-api-reference.md](api-key-v2/09-api-reference.md)
- Tables (`price_books`, the reservation counters, `price_version`):
  [api-key-v2/02-data-model.md](api-key-v2/02-data-model.md)
