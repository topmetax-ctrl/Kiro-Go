package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"kiro-go/apikey"
	"kiro-go/config"
	"kiro-go/logger"
	"kiro-go/metrics"
	"kiro-go/providererr"
	"net/http"
	"strings"
	"time"
)

// tryForwardUpstream checks whether the given client model matches an enabled
// forward route. If so, it passes the raw request body through to one of the
// route's upstream targets (an OpenAI/Anthropic-compatible endpoint such as
// 9router or xpiki), streams or copies the response back to the client, and
// returns true.
//
// A route may list several ranked targets. They are tried in the order
// config.ResolveRoute returns (Priority tier, then weighted pick within the tier),
// but only while the failure is one another provider might not share AND nothing
// has been written to the client yet — see forwardOutcome. Once the first byte
// reaches the client the request is committed to that target, because a response
// cannot be un-sent; a mid-stream failure is therefore reported as a failure, not
// retried elsewhere.
//
// When there is no matching enabled route — including a route whose every target
// is disabled or whose providers are all disabled — it returns false and the
// caller continues with the normal Kiro dispatch path. Forwarded requests bypass
// the account pool but not the caller's API key: the attempt that answers the
// client gives the key's lease its outcome and the usage the upstream reported
// (cache figures included), and the key is charged from the price book when the
// request settles. They are also counted in the global request/success/failure
// stats.
//
// subPath is the upstream path appended to the provider BaseURL (e.g.
// "/messages", "/chat/completions", "/responses"). isClaudeRoute selects the
// error-response shape (Anthropic vs OpenAI) on failure.
//
// captureUserText, when non-empty AND memory capture is enabled AND this is a
// non-streaming Claude route, causes the relayed assistant answer to be captured
// into memory (fire-and-forget). It is "" on paths where capture is out of scope
// (OpenAI/responses) or unavailable (streaming). Capture never affects the relay.
func (h *Handler) tryForwardUpstream(r *http.Request, w http.ResponseWriter, body []byte, model string, stream bool, subPath string, isClaudeRoute bool, captureUserText string) bool {
	route, targets := config.ResolveRoute(model)
	if route == nil || len(targets) == 0 {
		return false
	}

	// Demote targets whose circuit is open, so a provider that is currently down
	// does not cost every request a wasted round-trip before failover. Targets are
	// reordered, never dropped: an all-cold route still tries everything, and a
	// route can never silently become unrouted (which would fall through to the
	// Kiro pool and answer from a different backend entirely).
	if demoted := applyForwardCooldown(targets, time.Now()); demoted > 0 {
		logForwardCooldown(model, demoted, targets[0].Provider.Name)
	}

	// Walk the targets in resolved order. A target is only retried past when it
	// failed BEFORE anything was written to the client — see forwardToTarget.
	//
	// Strategy-per-target: when the request carries a native web_search tool, each
	// target's WebStrategy dictates whether it can serve this body: "unsupported"
	// targets are skipped (they would 400 non-retryably), "local" targets receive a
	// synthetic-rewritten body so the single-shot relay doesn't stall on an
	// unresolved tool_use. This lets mixed-strategy routes (e.g. native + local)
	// failover safely, and unsupported-primary routes with a capable backup not be
	// rejected at the handler level.
	hasNativeWS := bytes.Contains(body, []byte(`"type":"web_search_`)) || bytes.Contains(body, []byte(`"type": "web_search_`))
	// The client body's reasoning settings, as the handler parsed them. A target
	// whose compat rule rewrote thinking records its own (see below).
	clientReasoning := eventReasoningFromContext(r.Context())
	var last forwardOutcome
	// sentEarlier is set once a target made an upstream call, so a later
	// target's success is a fallback recovery only when something was really
	// tried before it (a target with no enabled connection sends nothing).
	sentEarlier := false
	// settled makes the logical outcome exactly-once: every exit below either
	// records it or declines the request (the pool records none). A panic out
	// of the loop (a relay fault) records one on its way up; the panic itself
	// continues unchanged.
	settled := false
	defer func() {
		if settled {
			return
		}
		if r.Context().Err() != nil {
			metrics.RecordRouteOutcome(metrics.RouteCancelled)
		} else {
			metrics.RecordRouteOutcome(metrics.RouteFinalFailed)
		}
	}()
	for i, rt := range targets {
		// The Kiro Pool sentinel is a special target that signals "fall through to
		// the built-in account pool". When it appears, stop trying upstream targets
		// and return false so the caller continues with the normal Kiro dispatch.
		// This lets the pool participate in failover: an operator can configure
		// "9aws P0 -> Kiro Pool P1" and the pool becomes the backup, not the default.
		// Upstream attempts already made are counted as attempts; the logical
		// request belongs to the pool and records no forwarded outcome.
		if rt.Provider.ID == metrics.KiroPoolID {
			settled = true
			return false
		}
		// Per-target web_search strategy: an "unsupported" target cannot handle a
		// native web_search body; skip it rather than send a request that would 400
		// non-retryably (killing failover).
		strategy := rt.Provider.WebSearchStrategyResolved()
		if hasNativeWS && strategy == config.ProviderWebSearchStrategyUnsupported {
			logger.Infof("[Forward] %s: skipping target %s (unsupported web_search strategy)", model, rt.Provider.Name)
			continue
		}
		// Reconcile the Claude body with what THIS target's model accepts (see
		// request_compat.go). Built from the client's body for every target, so a
		// failover target never inherits another target's adjustments. It runs
		// before the local web_search rewrite below, which turns the server tool
		// into a client tool and would hide what the forced choice pointed at.
		targetBody := body
		var compat []string
		reasoning := clientReasoning
		if isClaudeRoute {
			targetModel := effectiveTargetModel(rt, model)
			targetBody, compat = adaptClaudeRequestForTarget(body, rt.Provider, targetModel)
			if len(compat) > 0 {
				logger.Infof("[Forward] %s -> %s via %s: adjusted request for the target model (%s) request=%s",
					model, targetModel, rt.Provider.Name, strings.Join(compat, ","), requestIDFromContext(r.Context()))
			}
			reasoning = eventReasoningForTarget(clientReasoning, compat, targetBody)
		}
		if hasNativeWS && strategy == config.ProviderWebSearchStrategyLocal {
			// Rewrite native → synthetic client tool for this target so the
			// single-shot forward doesn't stall on an unresolved tool_use.
			if rb, rwErr := rewriteNativeWebSearchToSynthetic(targetBody); rwErr == nil {
				targetBody = rb
			}
		}
		moreTargets := i+1 < len(targets)
		outcome := h.forwardToTarget(r, w, targetBody, model, stream, subPath, isClaudeRoute, captureUserText, route, rt, i, moreTargets, compat, reasoning)
		last = outcome
		if outcome.committed {
			// The client has its answer (success, or an error we chose to surface).
			settled = true
			metrics.RecordRouteOutcome(forwardRouteOutcome(outcome, sentEarlier))
			return true
		}
		sentEarlier = sentEarlier || outcome.calls > 0
		if !outcome.retryable {
			break
		}
		if moreTargets {
			logger.Warnf("[Forward] %s via %s failed (%s); trying %s",
				model, rt.Provider.Name, outcome.internalMsg, targets[i+1].Provider.Name)
		}
	}

	// Every eligible target failed without producing a client response. Report the
	// last failure — the client asked for one model and gets one error, rather
	// than an error per attempted provider.
	settled = true
	if last.canceled {
		// Client gave up mid-attempt; nothing to send and nothing to blame.
		metrics.RecordRouteOutcome(metrics.RouteCancelled)
		return true
	}
	metrics.RecordRouteOutcome(metrics.RouteFinalFailed)
	h.recordFailure()
	if isClaudeRoute {
		h.sendClaudeError(w, last.status, "api_error", last.clientMsg)
	} else {
		h.sendOpenAIError(w, last.status, "server_error", last.clientMsg)
	}
	return true
}

// forwardRouteOutcome classifies how a logical forwarded request ended, from
// the committed outcome of the target that answered and whether an earlier
// target made an upstream call. A request served by the first call it made is
// a first-attempt success; a second call to the same target (another
// connection, or the resend without the stream usage option) is a retry; a
// later target after an earlier one sent something is a fallback, whatever
// happened within it.
func forwardRouteOutcome(o forwardOutcome, sentEarlier bool) metrics.RouteOutcome {
	switch {
	case o.canceled:
		return metrics.RouteCancelled
	case !o.ok:
		return metrics.RouteFinalFailed
	case sentEarlier:
		return metrics.RouteRecoveredFallback
	case o.calls > 1:
		return metrics.RouteRecoveredRetry
	default:
		return metrics.RouteFirstAttempt
	}
}

// forwardOutcome describes one attempt against a single upstream target.
//
// The two flags are the whole contract of the retry loop and are deliberately
// independent:
//
//   - committed: a client-visible byte (or an error response) has been written.
//     Once true the request is finished, whatever else happened — no further
//     target may be tried, because we cannot un-send a response. This mirrors
//     streamGuard.Committed() on the Kiro pool's account-rotation path
//     (proxy/chat_executor.go); the two loops gate retry on the same boundary.
//   - retryable: the attempt failed for a reason another provider might not
//     share (connection error, 429, 5xx) AND nothing was written. Only then is
//     it safe to move on.
//
// clientMsg/status/internalMsg carry what to tell the client if this turns out
// to be the last attempt.
type forwardOutcome struct {
	committed bool
	retryable bool
	canceled  bool
	status    int
	// upstreamStatus is the HTTP status the UPSTREAM returned, before the public
	// error mapping folds a 401 into 502 or reshapes a 503. The connection loop
	// needs the original to tell "auth failed on every key" apart from a generic
	// provider outage, and a retry that the upstream accepted from one it
	// refused again; 0 means no response ever arrived.
	upstreamStatus int
	clientMsg      string
	internalMsg    string
	// streamUsageRefused marks an attempt the upstream refused because of the
	// stream_options the proxy added. Nothing was recorded or written for it;
	// the caller retries the connection with the client's own body.
	streamUsageRefused bool
	// ok marks a committed attempt that served the client a complete success.
	// committed alone cannot say it: an error the proxy chose to surface, a
	// truncated stream and an upstream-reported failure are committed too.
	ok bool
	// calls is how many upstream calls forwardToTarget made for this target:
	// one per connection tried, plus the resend without the stream usage
	// option. Zero when it failed before choosing a connection.
	calls int
}

// providerLevelFailure reports whether this outcome implicates the PROVIDER — its
// endpoint, capacity or reachability — rather than only the credential that was
// tried. It is what allows the route to move to a backup provider once every key
// here is exhausted; an all-keys auth failure stays private to this provider's
// credentials, and replaying those dead keys against every backup would just
// multiply the failure and delay the real error reaching the client.
func (o forwardOutcome) providerLevelFailure() bool {
	if o.upstreamStatus != 0 {
		return retryableUpstreamStatus(o.upstreamStatus)
	}
	return o.retryable
}

// retryableUpstreamStatus reports whether an upstream HTTP status is worth trying
// on a different provider.
//
// 429 and 5xx are provider-specific conditions (rate limit, outage) that a backup
// may well serve. 4xx other than 429 are not: 400 means the payload is wrong, 401
// and 403 mean the credential or entitlement is wrong. Retrying those just
// multiplies the same failure across every provider and delays the real error
// reaching the operator, so they are surfaced immediately.
func retryableUpstreamStatus(status int) bool {
	return status == 429 || status >= 500
}

// forwardToTarget performs one attempt: build the request, relay the response,
// record metrics. Everything that can fail before the first client write returns
// committed=false so the caller may try the next target.
//
// attempt is the zero-based index in the resolved target list; it is recorded on
// the metric so the stats panel can distinguish "served first try" from
// "served after failover".
//
// moreTargets tells this attempt whether a backup exists. It only affects
// retryable non-2xx handling: with a backup left the error is withheld so the
// next target inherits an unwritten ResponseWriter; without one the client
// receives a public provider error, never the raw upstream body.
func (h *Handler) forwardToTarget(r *http.Request, w http.ResponseWriter, body []byte, model string, stream bool, subPath string, isClaudeRoute bool, captureUserText string, route *config.ModelRoute, rt config.ResolvedTarget, attempt int, moreTargets bool, compat []string, reasoning *metrics.EventReasoning) forwardOutcome {
	up := rt.Provider
	apiKeyID := apiKeyIDFromContext(r.Context())
	begin := time.Now()

	// Live concurrency gauge: released when this function returns, whatever the
	// outcome, so the in-flight count cannot leak on an early error return.
	releaseInFlight := metrics.BeginInFlight(up.ID, up.Name)
	defer releaseInFlight()

	// recordPreflightMetric files the event for failures that happen before any
	// connection is chosen, where forwardOneConnection's recordMetric cannot see
	// them. Without this a malformed body would vanish from the dashboard entirely
	// even though the request did reach this route and fail here.
	recordPreflightMetric := func(status int, errMsg string) {
		metrics.Record(metrics.Event{
			ClientModel:  model,
			TargetModel:  strings.TrimSpace(rt.Target.TargetModel),
			RouteID:      route.ID,
			ProviderID:   up.ID,
			ProviderName: up.Name,
			Endpoint:     forwardEndpointKind(isClaudeRoute),
			ClientIP:     clientIPFromContext(r.Context()),
			UserAgent:    userAgentFromContext(r.Context()),
			ApiKeyID:     apiKeyID,
			ApiKeyName:   apiKeyNameFromContext(r.Context()),
			RequestID:    requestIDFromContext(r.Context()),
			Status:       status,
			LatencyMs:    time.Since(begin).Milliseconds(),
			Canceled:     status == 499,
			ErrorMsg:     errMsg,
			Attempt:      attempt,
			Compat:       compat,
			Reasoning:    reasoning,
		})
	}

	// Optionally rewrite the "model" field before forwarding. A malformed body is
	// not retryable — every provider (and every key) would reject it identically.
	payload := body
	if tm := strings.TrimSpace(rt.Target.TargetModel); tm != "" {
		var m map[string]interface{}
		if err := json.Unmarshal(body, &m); err != nil {
			recordPreflightMetric(400, "invalid_request_error: "+err.Error())
			return forwardOutcome{status: 400, clientMsg: "invalid request body", internalMsg: "invalid_request_error: " + err.Error()}
		}
		m["model"] = tm
		rewritten, err := json.Marshal(m)
		if err != nil {
			recordPreflightMetric(500, "failed to rewrite model: "+err.Error())
			return forwardOutcome{status: 500, clientMsg: "failed to prepare upstream request", internalMsg: "failed to rewrite model: " + err.Error()}
		}
		payload = rewritten
	}
	// A chat stream reports usage only on request: ask for it, and hide the
	// extra chunk from a client that did not. A provider known to refuse the
	// field is sent the client's body as is.
	clientPayload := payload
	usageInjected := false
	usageTarget := streamUsageTarget{providerID: up.ID, model: effectiveTargetModel(rt, model)}
	if stream && !isClaudeRoute && subPath == "/chat/completions" && !streamUsageRejectedBy(usageTarget, time.Now()) {
		payload, usageInjected = requestStreamUsage(payload)
	}

	conns := orderProviderConnections(up, time.Now())
	if len(conns) == 0 {
		if len(config.ResolvedConnections(up)) > 0 {
			// Nothing was sent upstream: this is the operator's configuration,
			// not a provider failure. 503 settles the key's request as rejected,
			// so it consumes no request quota.
			recordPreflightMetric(http.StatusServiceUnavailable, "no enabled connections")
			return forwardOutcome{
				retryable:   moreTargets,
				status:      http.StatusServiceUnavailable,
				clientMsg:   "upstream temporarily unavailable",
				internalMsg: "no enabled connections",
			}
		}
		conns = []config.UpstreamConnection{{
			ApiKey:  up.ApiKey,
			Enabled: true,
			Name:    "legacy",
		}}
	}

	var last forwardOutcome
	var sawNonAuth bool
	var sawProviderRetryable bool
	calls := 0
	for i, conn := range conns {
		moreConns := i+1 < len(conns)
		calls++
		outcome := h.forwardOneConnection(r, w, payload, model, stream, usageInjected, subPath, isClaudeRoute, captureUserText, route, rt, attempt, moreTargets, moreConns, conn, apiKeyID, compat, reasoning)
		if outcome.streamUsageRefused {
			// The upstream refused the attempt that carried the field the
			// proxy added, before anything reached the client. Retry once
			// with the client's own body, here and on any later connection
			// of this provider. If the retry fails too, its error takes the
			// normal path.
			refusal := outcome.upstreamStatus
			payload, usageInjected = clientPayload, false
			calls++
			outcome = h.forwardOneConnection(r, w, payload, model, stream, false, subPath, isClaudeRoute, captureUserText, route, rt, attempt, moreTargets, moreConns, conn, apiKeyID, compat, reasoning)
			// Only an upstream that accepted the body without the field
			// proves the field was the cause.
			if outcome.upstreamStatus >= 200 && outcome.upstreamStatus < 300 && noteStreamUsageRejected(usageTarget, time.Now()) {
				logger.Warnf("[Forward] %s refused stream_options for %s (status %d) and accepted the request without it; sending it without the field for %s, charged from the output estimate",
					up.Name, usageTarget.model, refusal, streamUsageRejectTTL)
			}
		}
		outcome.calls = calls
		last = outcome
		if outcome.committed || outcome.canceled {
			return outcome
		}
		if !outcome.retryable {
			return outcome
		}
		if !isAuthStatus(outcome.upstreamStatus) {
			sawNonAuth = true
		}
		if outcome.providerLevelFailure() {
			sawProviderRetryable = true
		}
		if moreConns {
			logger.Warnf("[Forward] %s via %s/%s failed (%s); trying next connection",
				model, up.Name, config.SafeConnectionLabel(conn), outcome.internalMsg)
		}
	}
	// Exhausted every key on this provider. 401/403 on every key is a credential
	// problem for THIS provider — do not walk the rest of the route. 429/5xx/net
	// may be shared by this endpoint and are still worth a backup provider.
	if !sawNonAuth {
		last.retryable = false
	} else {
		last.retryable = sawProviderRetryable
	}
	return last
}

// forwardOneConnection sends one attempt to one connection of the target's
// provider and relays the answer, or returns a failure that wrote nothing.
//
// usageInjected says the payload carries the stream_options the proxy added:
// the usage-only chunk it brings is hidden from the client, and a 400, 422 or
// 500 returns a streamUsageRefused outcome instead of an error.
func (h *Handler) forwardOneConnection(r *http.Request, w http.ResponseWriter, payload []byte, model string, stream, usageInjected bool, subPath string, isClaudeRoute bool, captureUserText string, route *config.ModelRoute, rt config.ResolvedTarget, attempt int, moreTargets, moreConns bool, conn config.UpstreamConnection, apiKeyID string, compat []string, reasoning *metrics.EventReasoning) forwardOutcome {
	up := rt.Provider
	start := time.Now()

	// Token usage and TTFB are filled in as the relay progresses; recordMetric
	// reads whatever was learned by the time it runs.
	var usage usageCounts
	// outputEstimate is the relayed content's estimated output tokens, charged
	// only when the upstream reports no usage at all.
	var outputEstimate int
	var ttfb time.Duration
	// upstreamErrMsg holds the upstream's own error text for non-2xx responses,
	// so the recorded event explains the failure instead of showing a bare code.
	var upstreamErrMsg string
	// streamTruncated marks a 200 stream that ended with no terminal frame (see
	// usageScanner.Truncated). It downgrades the recorded outcome to a failure and
	// appends an SSE error frame, so neither the dashboard nor the client mistakes
	// a half-delivered turn for a complete one. truncatedHadContent only shapes the
	// message: it says whether any answer text made it out before the stream died.
	var streamTruncated bool
	// streamOutcome carries the generation outcome the upstream's own terminal
	// frame reported ("completed"/"failed"/"incomplete"); empty when no terminal
	// was seen. Terminal is not the same thing as success: a 200 stream the
	// upstream ended with response.failed is recorded Ok=false below, and this
	// label is what keeps that failure distinguishable from a transport error.
	var streamOutcome string
	// streamErrCode is the upstream's own error type/code from a failed
	// terminal frame ("server_error", "overloaded_error", …) — short protocol
	// metadata for the metric, never the error message.
	var streamErrCode string
	// proxyFault marks an attempt the gateway itself failed after the upstream
	// answered correctly (the relay filter withheld a frame it could not
	// classify). It keeps the failure out of the provider's reliability signal.
	var proxyFault bool
	// relay is what the stream relay observed about its own transport.
	var relay relayStats
	// sess is the effective session identity this attempt presented upstream,
	// resolved once the outbound request exists. Declared here so recordMetric
	// reports it; it stays zero (recorded as no session) for the failure paths
	// that abort before the request is built.
	var sess clientSession
	// cacheTrace resolves the request's cache evidence (see cache_trace.go). It
	// starts hashing now and is read only when the event is recorded, so the
	// digests cost the upstream call no time.
	cacheTrace := h.startCacheTrace(r, payload, isClaudeRoute, apiKeyID)

	// servedModel is the model that served this attempt, recorded as the key
	// event's effective model: what the upstream reported, else the route
	// target's model, else the client's.
	servedModel := func() string {
		if m := strings.TrimSpace(usage.Model); m != "" {
			return m
		}
		return effectiveTargetModel(rt, model)
	}
	// keyNoted is set once this attempt has given the key's lease a terminal
	// outcome. Only the attempt that answers the client does: a failure that
	// is withheld for a retry notes nothing, so neither its usage nor its
	// cache figures land on the key's event.
	keyNoted := false
	commitKey := func(outcome, code, msg string, status int) {
		keyNoted = true
		h.commitAPIKeyInput(r.Context(), apikey.CommitInput{
			Outcome:            outcome,
			Endpoint:           forwardEndpointKind(isClaudeRoute),
			ClientModel:        model,
			EffectiveModel:     servedModel(),
			StatusCode:         status,
			InputTokens:        derefOr(usage.Input, 0),
			OutputTokens:       derefOr(usage.Output, 0),
			CacheReadTokens:    usage.CacheReadInputTokens,
			CacheWriteTokens:   usage.CacheCreationInputTokens,
			CacheWrite1hTokens: usage.CacheCreation1hTokens,
			UsageSource:        forwardUsageSource(usage),
			LatencyMs:          time.Since(start).Milliseconds(),
			TTFBMs:             ttfb.Milliseconds(),
			TTFBKnown:          true,
			Stream:             stream,
			ErrorCode:          code,
			SanitizedError:     msg,
			Finish:             usage.Finish,
		})
	}

	// recordMetric is called once, at the end of the attempt (after the body/stream
	// finishes), so LatencyMs reflects the full relay — not just time-to-headers.
	// Every attempt records its own event, so a failover shows both the failure and
	// the eventual success against their respective providers.
	recordMetric := func(status int, ok bool, errMsg string) {
		ev := metrics.Event{
			ClientModel:      model,
			TargetModel:      strings.TrimSpace(rt.Target.TargetModel),
			RouteID:          route.ID,
			ProviderID:       up.ID,
			ProviderName:     up.Name,
			ConnectionID:     conn.ID,
			ConnectionName:   config.SafeConnectionLabel(conn),
			Endpoint:         forwardEndpointKind(isClaudeRoute),
			ClientIP:         clientIPFromContext(r.Context()),
			UserAgent:        userAgentFromContext(r.Context()),
			ApiKeyID:         apiKeyID,
			ApiKeyName:       apiKeyNameFromContext(r.Context()),
			RequestID:        requestIDFromContext(r.Context()),
			Status:           status,
			LatencyMs:        time.Since(start).Milliseconds(),
			TTFBMs:           ttfb.Milliseconds(),
			InputTokens:      derefOr(usage.Input, 0),
			OutputTokens:     derefOr(usage.Output, 0),
			CostUSD:          up.CostUSD(derefOr(usage.Input, 0), derefOr(usage.Output, 0)),
			Stream:           stream,
			Canceled:         status == 499,
			Ok:               ok,
			ErrorMsg:         errMsg,
			Attempt:          attempt,
			StreamOutcome:    streamOutcome,
			ProxyFault:       proxyFault,
			Heartbeats:       relay.heartbeats,
			MaxUpstreamGapMs: relay.maxUpstreamGapMs,
			SessionSource:    sess.Source,
			SessionScope:     sess.Scope.String(),
			SessionMapped:    sessionMappedUpstream(sess, up),
			UpstreamModel:    usage.Model,
			Cache:            cacheTrace(),
			Compat:           compat,
			Reasoning:        reasoning,
		}
		if usage.known() || usage.cacheKnown() || usage.ReasoningOutputTokens != nil {
			ev.Usage = &metrics.EventUsage{
				// Canonical tri-state: every field is a direct pointer from the
				// parse layer, so nil stays unknown and an explicit zero stays
				// an explicit zero (see EventUsage). The flat fields above
				// stay the counters' source; these pointers are what the
				// activity table reads to tell unknown from zero.
				InputTokens:              usage.Input,
				OutputTokens:             usage.Output,
				CacheReadInputTokens:     usage.CacheReadInputTokens,
				CacheCreationInputTokens: usage.CacheCreationInputTokens,
				CacheCreation5mTokens:    usage.CacheCreation5mTokens,
				CacheCreation1hTokens:    usage.CacheCreation1hTokens,
				ReasoningOutputTokens:    usage.ReasoningOutputTokens,
				Source:                   metrics.UsageSourceUpstream,
				Protocol:                 usageProtocol(usage, subPath),
			}
		}
		setEventFinish(&ev, usage.Finish)
		metrics.Record(ev)
		if status == 499 {
			return
		}
		if ok {
			recordConnectionSuccess(up.ID, conn.ID)
			return
		}
		recordConnectionFailure(up.ID, conn.ID, status, time.Now())
	}

	// failed records a failure that produced no client output. The caller decides
	// whether to retry or to surface clientMsg. The raw upstream error is never
	// used as clientMsg: it can leak upstream host/IP/proxy topology.
	failed := func(status, upstreamStatus int, clientMsg, internalMsg string, retryable bool) forwardOutcome {
		recordMetric(status, false, internalMsg)
		return forwardOutcome{
			retryable: retryable, status: status, upstreamStatus: upstreamStatus,
			clientMsg: clientMsg, internalMsg: internalMsg,
		}
	}

	url := strings.TrimRight(up.BaseURL, "/") + subPath
	// Propagate the client's context so a client disconnect cancels the upstream
	// call and the relayed stream (no orphaned upstream request, no wasted quota).
	req, err := http.NewRequestWithContext(r.Context(), "POST", url, bytes.NewReader(payload))
	if err != nil {
		// A bad BaseURL is this target's problem alone, so another target may work.
		return failed(500, 0, "failed to prepare upstream request", "build request: "+err.Error(), true)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "*/*")
	if conn.ApiKey != "" {
		req.Header.Set("Authorization", "Bearer "+conn.ApiKey)
		req.Header.Set("X-Api-Key", conn.ApiKey)
	}
	if isClaudeRoute {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	// Forward a curated allow-list of client headers. Never forward the client's
	// own Authorization/X-Api-Key (those authenticate to THIS proxy; the upstream
	// credential is set above from the route config).
	forwardRequestHeaders(req, r)

	// Session identity is its own egress policy, layered on top of the allow-list:
	// preserve the client's canonical session header and, when this provider
	// configures one, map it to the provider-specific session header (OpenCode Go).
	// It survives retries, connection rotation and provider failover for free —
	// every attempt re-derives it from the same inbound request.
	sess = applyUpstreamSessionAffinity(req, r, up)
	logSessionAffinity(sess, strings.TrimSpace(up.SessionHeader))

	proxyURL := up.ProxyURL
	if proxyURL == "" {
		proxyURL = config.GetProxyURL()
	}
	client := GetForwardClientForProxy(proxyURL)

	logger.Infof("[Forward] %s -> %s/%s (%s)", model, up.Name, config.SafeConnectionLabel(conn), url)

	resp, err := client.Do(req)
	if err != nil {
		// Client cancellation is expected, not an upstream failure — and must not
		// trigger failover: the caller is gone, so there is nobody to serve.
		if r.Context().Err() != nil {
			logger.Debugf("[Forward] client canceled request to %s", up.Name)
			recordMetric(499, false, "client canceled")
			return forwardOutcome{canceled: true, status: 499}
		}
		logger.Warnf("[Forward] upstream request to %s failed: %v", up.Name, err)
		netErr := providererr.FromNetwork(err)
		netErr.RequestID = requestIDFromContext(r.Context())
		netErr.ProviderID, netErr.ProviderName = up.ID, up.Name
		netErr.ConnectionID, netErr.ConnectionName = conn.ID, config.SafeConnectionLabel(conn)
		netErr.ClientModel, netErr.EffectiveModel = model, model
		netErr.Source = "forward"
		netErr.Endpoint = forwardEndpointKind(isClaudeRoute)
		netErr.Attempt = attempt
		h.persistProviderError(netErr)
		pub := netErr.Public()
		return failed(pub.HTTPStatus, 0, pub.MessageOrDefault(), netErr.AdminSummary(), true)
	}
	defer resp.Body.Close()

	// The observer can only read what the transport decoded. Go's client
	// decodes transparent gzip itself and strips the header when it does, so a
	// SURVIVING Content-Encoding means compressed bytes this observer cannot
	// read: usage is silently unknown. Count the blindness — an aggregate
	// signal is the only trace such a loss leaves.
	if resp.Header.Get("Content-Encoding") != "" {
		incUsageObserverDegrade(degradeUnsupportedEncoding)
	}

	// Headers are in: this is the upstream's time-to-first-byte. For streams the
	// remaining latency is generation time, so the two figures separate a slow
	// provider from a long answer.
	ttfb = time.Since(start)

	ok := resp.StatusCode == 200

	if !ok {
		// Non-2xx. Classify through the provider error boundary FIRST, whatever happens
		// next: the operator log wants every rejection recorded with its category, and
		// the client must end up with the classified public error — never the raw
		// upstream body, which can carry host, proxy or account detail.
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, providererr.MaxParseBytes))
		// The attempt carried the field the proxy added, and the upstream may
		// have refused it in any wording: nothing is recorded, and the caller
		// retries with the client's own body.
		if usageInjected && mayRefuseStreamUsage(resp.StatusCode) {
			return forwardOutcome{streamUsageRefused: true, status: resp.StatusCode, upstreamStatus: resp.StatusCode}
		}
		// Best-effort usage extraction: error != zero usage. An upstream that
		// processed the prompt (or generated part of an answer) before failing
		// may still report what it consumed, and that telemetry is real spend —
		// discarding it would silently understate the provider's tokens. A body
		// without usage leaves the figures unknown, as before.
		usage = usageFromJSONBody(errBody)
		in := providererr.FromHTTP(resp.StatusCode, errBody, resp.Header)
		in.RequestID = requestIDFromContext(r.Context())
		in.ProviderID, in.ProviderName = up.ID, up.Name
		in.ConnectionID, in.ConnectionName = conn.ID, config.SafeConnectionLabel(conn)
		in.ClientModel, in.EffectiveModel = model, strings.TrimSpace(rt.Target.TargetModel)
		if in.EffectiveModel == "" {
			in.EffectiveModel = model
		}
		in.Source = "forward"
		in.Endpoint = forwardEndpointKind(isClaudeRoute)
		in.Attempt = attempt
		in.LatencyMs = time.Since(start).Milliseconds()
		h.persistProviderError(in)
		pub := in.Public()
		upstreamErrMsg = in.AdminSummary()
		logger.Warnf("[Forward] %s/%s returned %d category=%s request=%s", up.Name, config.SafeConnectionLabel(conn), resp.StatusCode, in.Category, in.RequestID)

		// With another attempt available anywhere — a sibling key on this provider, or
		// a backup provider on the route — return WITHOUT writing to the client, so the
		// next attempt inherits a clean ResponseWriter. On the very last attempt fall
		// through instead: a client about to receive an error still gets a proper
		// classified error shape, just not a retryable one.
		canRetryConn := retryableConnectionStatus(resp.StatusCode) && moreConns
		canRetryProv := retryableUpstreamStatus(resp.StatusCode) && moreTargets
		if canRetryConn || canRetryProv {
			return failed(pub.HTTPStatus, resp.StatusCode, pub.MessageOrDefault(), upstreamErrMsg, true)
		}

		h.recordFailure()
		h.sendPublicForwardError(w, isClaudeRoute, pub)
		recordMetric(resp.StatusCode, false, upstreamErrMsg)
		commitKey(apikey.OutcomeFailed, pub.Code, pub.Message, pub.HTTPStatus)
		return forwardOutcome{committed: true, status: pub.HTTPStatus, upstreamStatus: resp.StatusCode, clientMsg: pub.MessageOrDefault(), internalMsg: upstreamErrMsg}
	}

	// Every exit below is committed to this attempt. Whatever way it ends —
	// including an upstream read error mid-body, or a panic — the key's lease
	// gets an outcome and the usage observed so far, so the request is charged
	// for what it consumed instead of settling as an unexplained rejection.
	defer func() {
		if keyNoted {
			return
		}
		if r.Context().Err() != nil {
			commitKey(apikey.OutcomeCancelled, apikey.ErrorClientCancelled, "client canceled", 499)
			return
		}
		commitKey(apikey.OutcomeFailed, providererr.CodeError, providererr.MsgError, resp.StatusCode)
	}()
	// bodyUnwritten marks a non-stream relay that failed while reading the
	// upstream body, before anything reached the client.
	bodyUnwritten := false

	// From here on we are committed to this target: everything below writes to the
	// client, so the outcome is committed=true regardless of how the relay ends.
	// Non-2xx already returned above; 200 streams pass through the SSE public filter.
	//
	// The public filter's dialect must match the stream's protocol: a Responses
	// stream whose provider error is rewritten must surface in the Responses
	// error shape, or Responses clients cannot parse the failure.
	streamDialect := providererr.DialectOpenAI
	switch {
	case isClaudeRoute:
		streamDialect = providererr.DialectClaude
	case subPath == "/responses":
		streamDialect = providererr.DialectResponses
	}
	var relayErr error
	switch {
	case stream && resp.StatusCode == 200:
		scanner := &usageScanner{}
		relayErr = h.streamUpstreamResponse(w, resp, scanner, streamDialect, requestIDFromContext(r.Context()), &relay, usageInjected)
		usage = scanner.Counts()
		outputEstimate = scanner.OutputEstimate()
		streamOutcome = scanner.Terminal().String()
		if relayErr == nil && r.Context().Err() == nil {
			if scanner.Truncated() {
				streamTruncated = true
			}
			streamErrCode = scanner.ErrCode()
		}
	case ok && captureUserText != "" && config.MemoryCaptureEnabled() && resp.Header.Get("Content-Encoding") == "":
		// Non-stream success with capture on: buffer the body so we can BOTH relay it
		// to the client and extract the assistant text for memory capture. Compressed
		// bodies are excluded (fall to the plain copy) to avoid decompressing here.
		bodyBytes, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			logger.Warnf("[Forward] response read error: %v", readErr)
			relayErr = readErr
			bodyUnwritten = true
			break
		}
		usage = usageFromJSONBody(bodyBytes)
		outputEstimate = outputEstimateFromJSONBody(bodyBytes)
		relayErr = writeUpstreamResponseBytes(w, resp, bodyBytes)
		if relayErr == nil {
			if answer := extractForwardedAssistantText(bodyBytes); answer != "" {
				h.captureTurnAsync(memoryScopeForRequest(r.Context()), captureUserText, answer)
			}
		}
	case ok && resp.Header.Get("Content-Encoding") == "":
		// Plain non-stream success: buffer the (small) JSON body so the usage object
		// can be read, then relay it byte-for-byte. Compressed bodies fall through to
		// the streaming copy below rather than being decompressed here.
		bodyBytes, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			logger.Warnf("[Forward] response read error: %v", readErr)
			relayErr = readErr
			bodyUnwritten = true
			break
		}
		usage = usageFromJSONBody(bodyBytes)
		outputEstimate = outputEstimateFromJSONBody(bodyBytes)
		relayErr = writeUpstreamResponseBytes(w, resp, bodyBytes)
	default:
		relayErr = copyUpstreamResponse(w, resp)
	}

	// The relay's own filter withheld a frame it could classify neither as
	// content nor as an error, sent the client the public error, and ended the
	// relay (see ssePublicFilter). The upstream answered; the gateway failed.
	// Record the request as failed, but as a proxy fault: it must not count
	// against the provider's streak or success rate, or the gateway would
	// demote a healthy upstream for its own limitation.
	if errors.Is(relayErr, errUnclassifiedLargeFrame) {
		logger.Warnf("[Forward] %s: withheld an unclassified oversized SSE frame and ended the relay request=%s", up.Name, requestIDFromContext(r.Context()))
		streamOutcome = terminalFailed.String()
		proxyFault = true
		h.recordFailure()
		recordMetric(resp.StatusCode, false, "proxy: "+errUnclassifiedLargeFrame.Error())
		commitKey(apikey.OutcomeFailed, providererr.CodeError, providererr.MsgError, resp.StatusCode)
		return forwardOutcome{committed: true, status: resp.StatusCode, upstreamStatus: resp.StatusCode}
	}

	// A truncated stream is not a success, however clean the transport looked.
	// Tell the client explicitly — an SSE error frame is the only way to turn a
	// stream that silently stops into a visible failure — and record it as such so
	// the provider's success rate reflects reality. Appended after the relayed
	// bytes, which the client already has; this cannot un-send them, only explain
	// why nothing more is coming.
	if streamTruncated {
		pub := providererr.PublicError{
			Code:       providererr.CodeError,
			Message:    providererr.MsgError,
			RequestID:  requestIDFromContext(r.Context()),
			HTTPStatus: 502,
		}
		logger.Warnf("[Forward] %s: truncated stream request=%s", up.Name, pub.RequestID)
		h.sendForwardStreamError(w, isClaudeRoute, pub.Message)
		h.recordFailure()
		recordMetric(resp.StatusCode, false, "truncated stream")
		commitKey(apikey.OutcomeFailed, pub.Code, pub.Message, resp.StatusCode)
		return forwardOutcome{committed: true, status: resp.StatusCode, upstreamStatus: resp.StatusCode}
	}

	// An upstream that FAILED its own generation (response.failed, or a
	// mid-stream error frame) also ended the transport cleanly: the client
	// already received a terminal failure frame — rewritten into the public
	// error shape by ssePublicFilter, so nothing is appended here and no
	// upstream detail leaks. The outcome is committed, so no retry happens and
	// none may: the answer's bytes are already on the wire. What must change is
	// the RECORD. A provider that reports its own failure is not a success —
	// recording one would reset the failure streak a cooldown depends on — so
	// this downgrades the metric exactly like a 500 on the last attempt does.
	// The upstream's own code is kept as short protocol metadata; the message
	// itself is never recorded.
	if streamOutcome == "failed" {
		msg := "stream failed"
		if streamErrCode != "" {
			msg += ": " + streamErrCode
		}
		logger.Warnf("[Forward] %s: upstream stream failed (code=%s) request=%s", up.Name, streamErrCode, requestIDFromContext(r.Context()))
		h.recordFailure()
		recordMetric(resp.StatusCode, false, msg)
		commitKey(apikey.OutcomeFailed, providererr.CodeError, providererr.MsgError, resp.StatusCode)
		return forwardOutcome{committed: true, status: resp.StatusCode, upstreamStatus: resp.StatusCode}
	}

	// Account usage AFTER a successful relay. Forwarded traffic consumes the key's
	// quota: the forwarded response's tokens when the upstream reports them,
	// else the request body's prompt estimate and the relayed content's output
	// estimate (flagged as estimated) so a provider without usage frames is not
	// served for free. Credits come from the price book when the request settles.
	if ok && relayErr == nil {
		inTok, outTok, estimated := forwardedUsageCharge(resp, usage, leasePromptEstimate(r.Context()), outputEstimate)
		src := apikey.UsageSourceUpstream
		if estimated {
			src = apikey.UsageSourceEstimator
		}
		keyNoted = true
		h.recordKeySuccess(r.Context(), apiKeyID, apikey.CommitInput{
			InputTokens:        int64(inTok),
			OutputTokens:       int64(outTok),
			Endpoint:           forwardEndpointKind(isClaudeRoute),
			ClientModel:        model,
			EffectiveModel:     servedModel(),
			Stream:             stream,
			UsageSource:        src,
			UsageEstimated:     estimated,
			CacheReadTokens:    usage.CacheReadInputTokens,
			CacheWriteTokens:   usage.CacheCreationInputTokens,
			CacheWrite1hTokens: usage.CacheCreation1hTokens,
			Finish:             usage.Finish,
		})
	}

	// Record the metric at the very end, so LatencyMs covers the full relay
	// (time-to-first-byte + stream duration), not just time-to-headers.
	//
	// A client that disconnects mid-relay is not an upstream failure: the upstream
	// answered (often 200) and we simply stopped being able to write. Recording the
	// upstream's status here would file a "200 error" in the status histogram and
	// the recent-errors list, and would count against the provider's success rate
	// and fail streak. Attribute it to the client with 499 instead. Only the
	// client's context proves cancellation — relayErr alone can also mean a genuine
	// upstream read failure mid-stream, which must stay a real failure.
	if relayErr != nil && r.Context().Err() != nil {
		logger.Debugf("[Forward] client disconnected mid-relay from %s", up.Name)
		recordMetric(499, false, "client canceled")
		commitKey(apikey.OutcomeCancelled, apikey.ErrorClientCancelled, "client canceled", 499)
		return forwardOutcome{committed: true, canceled: true, status: 499, upstreamStatus: resp.StatusCode}
	}
	internalErr := ""
	if relayErr != nil {
		internalErr = relayErr.Error()
		// The upstream failed mid-body while the client was still there. The
		// deferred note above settles it as failed with the usage observed so
		// far. A non-stream client has received nothing yet, so it gets a
		// proper error rather than an empty 200.
		h.recordFailure()
		if bodyUnwritten {
			h.sendPublicForwardError(w, isClaudeRoute, providererr.PublicError{
				Code:       providererr.CodeError,
				Message:    providererr.MsgError,
				RequestID:  requestIDFromContext(r.Context()),
				HTTPStatus: http.StatusBadGateway,
			})
			commitKey(apikey.OutcomeFailed, providererr.CodeError, providererr.MsgError, http.StatusBadGateway)
		}
	}
	// A lying upstream (cache reads exceeding total input) is recorded verbatim —
	// the >100% ratio on the activity table is the visible symptom — but noted
	// once per attempt so it can be chased in the logs.
	if cr := usage.CacheReadInputTokens; cr != nil && usage.Input != nil && *cr > *usage.Input {
		logger.Debugf("[Forward] %s: usage invariant violated: cache_read %d > input %d (protocol %s)",
			model, *cr, *usage.Input, usageProtocol(usage, subPath))
	}
	recordMetric(resp.StatusCode, ok && relayErr == nil, internalErr)
	// Emit tool observability for the forwarding path: upstream reports
	// usage.server_tool_use which we parse into usageCounts.ServerTool.
	if ok && relayErr == nil && usage.ServerTool.WebSearchRequests > 0 {
		recordToolUsageForward(requestIDFromContext(r.Context()), &usage.ServerTool, up.ID)
	}
	return forwardOutcome{committed: true, ok: ok && relayErr == nil, status: resp.StatusCode, upstreamStatus: resp.StatusCode}
}

// sendForwardStreamError appends an error frame to an already-committed relayed
// stream. Headers and body bytes are long gone, so the HTTP status cannot be
// changed — the only remaining channel to the client is another SSE event.
//
// Each dialect gets the error shape its clients parse: Anthropic clients read a
// named `error` event, OpenAI clients read an error object in a data frame
// followed by [DONE] to close the stream cleanly. Best-effort by nature: if the
// connection is already gone the writes fail silently, which is correct — there
// is nobody left to inform.
func (h *Handler) sendForwardStreamError(w http.ResponseWriter, isClaudeRoute bool, message string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	pub := providererr.PublicError{
		Code:      providererr.CodeError,
		Message:   message,
		RequestID: requestIDFromWriter(w),
	}
	d := providererr.DialectOpenAI
	if isClaudeRoute {
		d = providererr.DialectClaude
	}
	_, _ = w.Write(providererr.EncodeSSEError(pub, d))
	flusher.Flush()
}

// upstreamErrorBodyLimit bounds how much of a retryable error body is read for
// the log line. The body is discarded rather than relayed in that path, so only
// enough to explain the failure is needed; upstreamErrorSummary truncates further.
const upstreamErrorBodyLimit = 64 << 10

// upstreamErrorSummary extracts a short, human-readable reason from an upstream
// error body. It understands the common JSON shapes ({"error":{"message":...}},
// {"error":"..."}, {"message":...}) and otherwise falls back to the raw text.
//
// The result is truncated: it is stored in a bounded in-memory ring and rendered
// in a table cell, so an upstream returning an HTML error page or a megabyte of
// prose must not bloat the metrics store.
func upstreamErrorSummary(body []byte) string {
	const maxLen = 300

	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}

	var env struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
		Detail  string          `json:"detail"`
	}
	if json.Unmarshal(body, &env) == nil {
		if len(env.Error) > 0 {
			// "error" is either a string or an object carrying the message.
			var asString string
			if json.Unmarshal(env.Error, &asString) == nil && strings.TrimSpace(asString) != "" {
				return truncateForLog(asString, maxLen)
			}
			var asObject struct {
				Message string `json:"message"`
				Type    string `json:"type"`
				Code    string `json:"code"`
			}
			if json.Unmarshal(env.Error, &asObject) == nil {
				if m := strings.TrimSpace(asObject.Message); m != "" {
					if k := strings.TrimSpace(asObject.Type); k != "" {
						return truncateForLog(k+": "+m, maxLen)
					}
					return truncateForLog(m, maxLen)
				}
			}
		}
		if m := strings.TrimSpace(env.Message); m != "" {
			return truncateForLog(m, maxLen)
		}
		if m := strings.TrimSpace(env.Detail); m != "" {
			return truncateForLog(m, maxLen)
		}
	}
	return truncateForLog(trimmed, maxLen)
}

// truncateForLog shortens s to at most max runes, marking that it was cut.
// It counts runes, not bytes, so a multi-byte message is never split mid-character.
func truncateForLog(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// forwardedUsageCharge decides the token totals a successful forwarded request
// is charged. Precedence:
//
//  1. usage parsed from the upstream response body (the accurate source, and
//     the common case for both stream and non-stream relays);
//  2. the X-Usage-Input-Tokens / X-Usage-Output-Tokens response headers, which
//     a few gateways set;
//  3. the request body's prompt estimate charged as input and the relayed
//     content's output estimate charged as output, with estimated set, so a
//     provider without usage frames still consumes quota and credits;
//  4. one output token when there is no estimate, so usage still advances.
//
// The fallbacks key on a POSITIVE signal: a reported explicit zero joins the
// canonical usage (the activity table shows "0"), but the charge still falls
// through, because a forwarded request always advances the key's usage.
func forwardedUsageCharge(resp *http.Response, parsed usageCounts, promptEstimate, outputEstimate int) (inTok, outTok int, estimated bool) {
	inTok = int(derefOr(parsed.Input, 0))
	outTok = int(derefOr(parsed.Output, 0))
	if inTok != 0 || outTok != 0 {
		return inTok, outTok, false
	}
	inTok = atoiHeader(resp.Header.Get("X-Usage-Input-Tokens"))
	outTok = atoiHeader(resp.Header.Get("X-Usage-Output-Tokens"))
	if inTok != 0 || outTok != 0 {
		return inTok, outTok, false
	}
	if promptEstimate > 0 || outputEstimate > 0 {
		return max(promptEstimate, 0), max(outputEstimate, 0), true
	}
	return 0, 1, true
}

// forwardUsageSource labels the usage noted on a committed forward exit:
// upstream when the upstream reported any figure, none otherwise.
func forwardUsageSource(u usageCounts) string {
	if u.known() || u.cacheKnown() {
		return apikey.UsageSourceUpstream
	}
	return ""
}

// forwardEndpointKind labels a forwarded request for the stats breakdown.
func forwardEndpointKind(isClaudeRoute bool) string {
	if isClaudeRoute {
		return "claude"
	}
	return "openai"
}

func atoiHeader(s string) int {
	n := 0
	for _, c := range strings.TrimSpace(s) {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// forwardableRequestHeaders is the allow-list of client request headers relayed to
// the upstream. The client's Authorization / X-Api-Key are deliberately excluded
// (they authenticate to this proxy, not the upstream).
var forwardableRequestHeaders = []string{
	"Anthropic-Beta",
	"Anthropic-Version",
	"Idempotency-Key",
	"X-Request-Id",
	"X-Stainless-Os",
	"X-Stainless-Lang",
	"X-Stainless-Package-Version",
}

func forwardRequestHeaders(dst *http.Request, src *http.Request) {
	for _, h := range forwardableRequestHeaders {
		if v := src.Header.Get(h); v != "" {
			dst.Header.Set(h, v)
		}
	}
}

// forwardableResponseHeaders is the allow-list of upstream response headers relayed
// back to the client (rate-limit / retry / request-id / content metadata).
var forwardableResponseHeaders = []string{
	"Retry-After",
	"X-Request-Id",
	"X-Ratelimit-Limit-Requests",
	"X-Ratelimit-Limit-Tokens",
	"X-Ratelimit-Remaining-Requests",
	"X-Ratelimit-Remaining-Tokens",
	"X-Ratelimit-Reset-Requests",
	"X-Ratelimit-Reset-Tokens",
}

func copyForwardableResponseHeaders(w http.ResponseWriter, resp *http.Response) {
	for _, h := range forwardableResponseHeaders {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
}

// relayStats is what a stream relay observed about its own transport, for the
// attempt's metric event.
type relayStats struct {
	heartbeats       int
	maxUpstreamGapMs int64
}

// streamUpstreamResponse relays an already-SSE upstream response to the client,
// flushing after each chunk. The upstream emits fully-formed event/data frames,
// so no re-marshaling is needed.
//
// observer, when non-nil, receives a copy of every relayed chunk after it has
// been written and flushed to the client. It is used to extract token usage from
// the trailing usage frame; it can neither modify nor delay the relay, and its
// writes never fail the request.
//
// hideUsageChunk withholds the usage-only chunk of an OpenAI chat stream whose
// usage the proxy requested for a client that did not; the observer still
// sees it.
func (h *Handler) streamUpstreamResponse(w http.ResponseWriter, resp *http.Response, observer io.Writer, dialect providererr.Dialect, requestID string, stats *relayStats, hideUsageChunk bool) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		h.sendOpenAIError(w, 500, "server_error", "Streaming not supported")
		return nil
	}
	copyForwardableResponseHeaders(w, resp)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// The attempt is committed here (no failover past this point), so the
	// heartbeat is armed now: it may even be the first byte the client gets if
	// the upstream stays silent after its headers.
	out, keepalive := wrapSSEKeepalive(w, dialect, false)
	keepalive.Arm()
	lastRead := time.Now()
	var maxGap time.Duration
	defer func() {
		beats := keepalive.Stop()
		if stats != nil {
			stats.heartbeats = beats
			stats.maxUpstreamGapMs = maxGap.Milliseconds()
		}
	}()
	if fl, ok := out.(http.Flusher); ok {
		flusher = fl
	}

	filter := &ssePublicFilter{
		dst:         out,
		flusher:     flusher,
		onStreamEnd: keepalive.End,
		dialect:     dialect,
		pub: providererr.PublicError{
			Code:      providererr.CodeError,
			Message:   providererr.MsgError,
			RequestID: requestID,
		},
		onRewrite: func(raw, reason string) {
			in := providererr.FromHTTP(http.StatusInternalServerError, []byte(raw), nil)
			in.RequestID = requestID
			in.Source = "forward-stream"
			if reason != "" {
				// The proxy, not the upstream, failed this frame: say so in
				// the stored record instead of passing it off as an upstream
				// error code.
				in.Category = providererr.CategoryInternal
				in.UpstreamCode = reason
			}
			h.persistProviderError(in)
		},
	}
	if hideUsageChunk {
		filter.dropFrame = isUsageOnlyChunk
	}
	defer func() { _ = filter.Close() }()

	buf := make([]byte, 16*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		// The gap counts up to data or to the end of the body, so a long
		// silence before EOF or a read error is measured too.
		if n > 0 || readErr != nil {
			now := time.Now()
			if gap := now.Sub(lastRead); gap > maxGap {
				maxGap = gap
			}
			lastRead = now
		}
		if n > 0 {
			_, writeErr := filter.Write(buf[:n])
			// The observer sees every upstream byte, including the chunk that
			// ended the relay, so usage the upstream already reported is kept.
			if observer != nil {
				_, _ = observer.Write(buf[:n])
			}
			if writeErr != nil {
				return writeErr
			}
		}
		if readErr != nil {
			if readErr != io.EOF {
				logger.Warnf("[Forward] stream read error: %v", readErr)
				return readErr
			}
			return nil
		}
	}
}

// copyUpstreamResponse relays a non-streaming upstream response, preserving the
// status code, content type/encoding, and an allow-list of metadata headers.
func copyUpstreamResponse(w http.ResponseWriter, resp *http.Response) error {
	copyForwardableResponseHeaders(w, resp)
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	if enc := resp.Header.Get("Content-Encoding"); enc != "" {
		w.Header().Set("Content-Encoding", enc)
	}
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		logger.Warnf("[Forward] response copy error: %v", err)
		return err
	}
	return nil
}

// writeUpstreamResponseBytes relays an already-buffered non-stream response body,
// preserving the status code and the same header set as copyUpstreamResponse. Used
// on the capture path, where the body was read up front so it could be teed.
func writeUpstreamResponseBytes(w http.ResponseWriter, resp *http.Response, body []byte) error {
	copyForwardableResponseHeaders(w, resp)
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	if enc := resp.Header.Get("Content-Encoding"); enc != "" {
		w.Header().Set("Content-Encoding", enc)
	}
	w.WriteHeader(resp.StatusCode)
	if _, err := w.Write(body); err != nil {
		logger.Warnf("[Forward] response write error: %v", err)
		return err
	}
	return nil
}

// extractForwardedAssistantText pulls the assistant's answer text out of a
// forwarded non-stream response body for memory capture. It tolerates both the
// Anthropic Messages shape ({"content":[{"type":"text","text":...}]}) and the
// OpenAI chat shape ({"choices":[{"message":{"content":...}}]}). Returns "" when
// no text is found (capture then skips). Best-effort: never errors.
func extractForwardedAssistantText(body []byte) string {
	var m map[string]interface{}
	if err := json.Unmarshal(body, &m); err != nil {
		return ""
	}
	// Anthropic Messages: content is an array of blocks.
	if blocks, ok := m["content"].([]interface{}); ok {
		var sb strings.Builder
		for _, b := range blocks {
			block, ok := b.(map[string]interface{})
			if !ok {
				continue
			}
			if t, _ := block["type"].(string); t != "" && t != "text" {
				continue
			}
			if txt, ok := block["text"].(string); ok {
				sb.WriteString(txt)
			}
		}
		if s := strings.TrimSpace(sb.String()); s != "" {
			return s
		}
	}
	// OpenAI chat: choices[].message.content (string).
	if choices, ok := m["choices"].([]interface{}); ok {
		for _, c := range choices {
			choice, ok := c.(map[string]interface{})
			if !ok {
				continue
			}
			msg, ok := choice["message"].(map[string]interface{})
			if !ok {
				continue
			}
			if txt, ok := msg["content"].(string); ok && strings.TrimSpace(txt) != "" {
				return strings.TrimSpace(txt)
			}
		}
	}
	return ""
}
