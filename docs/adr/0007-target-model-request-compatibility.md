# ADR 0007: Target-model request compatibility for forward routes

Status: Accepted
Date: 2026-11-05

## Context

A forward route can send a request to a different model than the one the client
named. The live case: Claude Code uses the alias `claude-opus-5-thinking`, which
Kiro-Go routes to `claude-opus-5-5` on CLIProxyAPI.

Claude Code shapes each request for the model it thinks it is using. It reads
`claude-opus-5-thinking` as Opus 5. For Opus 5, its WebSearch tool sends a
side-query with two fields:

- `tool_choice: {"type":"tool","name":"web_search"}`
- `thinking: {"type":"disabled"}`

Opus 5.5 rejects both with HTTP 400. Evidence:

- **Logs.** CLIProxyAPI error logs kept the full request bodies. Kiro-Go Activity showed every such 400 on that route.
- **Client capture.** We pointed Claude Code 2.1.312 and 2.1.318 at a local fake API and recorded what it sent. With a model name that contains `opus-5-5`, Claude Code sends `auto` and no thinking by itself.
- **Live probes.** Each probe changed one field of a failing request:

| Request sent | Result |
|---|---|
| Original (forced tool, `thinking: disabled`) | 400 on tool_choice |
| `tool_choice: auto`, thinking still `disabled` | 400 on thinking |
| `tool_choice: auto`, no thinking field | 200, with `server_tool_use` and 10 search results |

The facts are documented by Anthropic. The [Thinking](https://platform.claude.com/docs/en/build-with-claude/thinking) page has a per-model table, and the [Opus 5.5 notes](https://platform.claude.com/docs/en/models/opus-5-5/whats-new-opus-5-5) list the breaking changes. Forced tool use and each thinking mode are separate capabilities: a model can reject one and accept the other.

Rejected alternatives:

- **Rename the alias, or set `modelOverrides` in the client.** Either makes Claude Code treat the whole session as Opus 5.5. That changes the coding loop too. Measured: default effort high → medium, `max_tokens` 64k → 128k, and a different system-prompt bundle.
- **Advertise capabilities from the gateway's `/v1/models`.** Claude Code's gateway discovery keeps only `id`, `display_name` and `description`, so capabilities would be dropped.
- **Retry on the 400.** It costs an extra round trip and depends on the error wording.
- **Payload rules in CLIProxyAPI.** That is the wrong layer: it would change the request for every CLIProxyAPI client, not only Kiro-Go's rewritten routes.
- **Forward unchanged.** A transparent relay is only correct when the model is not rewritten.

## Decision

The gateway that rewrites the model reconciles the request with the target model. Five parts:

1. **Data, not code.** `config/model_capabilities.json` is embedded at build time and transcribed from the docs. It records the source pages and a review date. For each model it may say:
   - `forcedToolChoice: false` (the model rejects forced tool use);
   - `rejectedThinkingTypes` (the thinking modes the model rejects).

   It also lists the tool type prefixes of tools the provider runs itself (`serverToolTypePrefixes`).

   An optional overlay file, `<config dir>/model_capabilities.json`, has the same shape and is read at startup. It adds models or corrects entries without a rebuild. A broken overlay is logged and ignored.

2. **Opt-in per provider.** The field is `UpstreamProvider.capabilityCatalog` (`""` or `"anthropic"`). It is set in the provider form and round-trips through the admin API. The admin API refuses unknown names. An empty value keeps the existing behavior. Opt-in is needed because a provider can expose an Anthropic-looking name served by another backend.

3. **Exact model ids only.** The lookup uses the effective upstream model id, case-insensitive, with no other normalization or prefix match. Provider aliases are left alone: `claude-opus-5.5[1m]`, `claude-fable-5-thinking-max` and `cursor-*` do not match.

4. **Two protocol rules, Claude `/messages` only.**
   - **Forced server tool.** The target rejects forced tool use, and `tool_choice` forces a tool whose `type` starts with a server-tool prefix. Kiro-Go changes `type` to `auto`, removes `name`, and keeps every other member, such as `disable_parallel_tool_use`. Forced custom tools, client-run Anthropic tools and `any` stay as sent, and the upstream's explicit 400 stays. Relaxing those would silently change what the request means.
   - **Rejected thinking mode.** The target rejects the request's `thinking.type`:

     | Mode sent | Change |
     |---|---|
     | `disabled`, `between_tools` | Remove the field, so the model uses its default. Claude Code does the same for these models. |
     | `enabled` | Send `{"type":"adaptive"}`, keeping `display`. |
     | Unknown mode, or target also rejects `adaptive` | No change. |

   Effort, model, `max_tokens`, messages and tools are never touched.

5. **Placement and observability.**
   - `tryForwardUpstream` adapts the body per target, starting from the client's body each time, so a failover target never inherits another target's changes. This runs before the local web search rewrite, because that rewrite hides the server tool type.
   - `forwardLocalWebSearch` applies the same function once. It copies the result into the parsed request, so later rounds carry it too.
   - A body that needs no change is relayed byte for byte.
   - Each adjusted request logs one line with the request id. The forward event records the rule names in `compat`.

## Consequences

- WebSearch through `claude-opus-5-thinking` works once the CLIProxyAPI provider selects the Anthropic catalog. No alias or client change is needed, and the coding loop is unaffected: it sends adaptive thinking and no tool_choice, so no rule fires.
- `/chat/completions`, `/responses`, the Kiro pool, providers without a catalog, and models the catalog does not list behave exactly as before. Tests pin this.
- Future Claude Code releases:
  - A release that sends valid fields becomes a no-op.
  - A new web search tool version still matches the prefix.
  - A new rejected thinking mode is handled by the same table.
  - A new target model needs one catalog entry, in the file or the overlay.
- Limits:
  - `auto` does not force the model to search. In testing, Opus 5.5 searched first.
  - Effort limits that apply only when thinking is off are not modeled. One example is `xhigh` with `disabled` on Opus 5 (claude-code#82693).
  - OpenAI-format requests routed to a Claude 5.5 target are not adapted.
- Maintenance: when Anthropic changes a model's contract, update the JSON together with its `reviewed` date, and keep the table-driven tests in `config/model_capabilities_test.go` in step with the docs.
