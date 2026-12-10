package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"kiro-go/apikey"
	"kiro-go/config"
	"kiro-go/providererr"
	"kiro-go/tokenopt"
	"net/http"
	"strings"
	"time"
)

const defaultResponsesModel = "claude-sonnet-4.5"

func (h *Handler) handleOpenAIResponses(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Method Not Allowed", 405)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		h.sendOpenAIError(w, 400, "invalid_request_error", "Failed to read request body")
		return
	}

	var req ResponsesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		h.sendOpenAIError(w, 400, "invalid_request_error", "Invalid JSON")
		return
	}

	if strings.TrimSpace(req.Model) == "" {
		req.Model = defaultResponsesModel
	}
	if h.rejectModelNotAllowed(w, r, "responses", req.Model, req.Stream) {
		return
	}
	if h.admitBilling(w, r, "responses", req.Model, req.Stream,
		func() int { return estimateResponsesPromptTokens(&req) },
		func() int64 {
			if req.MaxOutputTokens != nil {
				return int64(*req.MaxOutputTokens)
			}
			return 0
		}) {
		return
	}
	clientModel := req.Model
	noteAPIKeyMeta(r.Context(), "responses", clientModel, "", req.Stream)

	// Token Optimization. A relayed request and a Kiro-native one carry different
	// representations (raw items vs assembled chat messages), so input compression
	// runs once per fork rather than once up front: here for the relayed body, below
	// for the assembled messages. Only a model with a forward route takes this one.
	run := h.tokenOptBegin()
	fwdBody := body
	if route, targets := config.ResolveRoute(req.Model); route != nil && len(targets) > 0 {
		if res := run.input(r.Context(), tokenopt.ProtocolResponses, body, req.Model); res.Changed {
			fwdBody = res.Body
		}
	}
	fwdBody, kiroBehavior := run.applyBehavior(tokenopt.ProtocolResponses, req.Model, fwdBody)
	// What a relayed body asks for; the Kiro path replaces it below.
	r = withEventReasoning(r, openAIEventReasoning(req.reasoningEffort()))

	// Forward to an external upstream when the client model matches an enabled
	// route. Uses the raw client body (passthrough), bypassing the Kiro pool.
	if h.tryForwardUpstream(r, w, fwdBody, req.Model, req.Stream, "/responses", false, "") {
		return
	}
	if h.rejectUnconfiguredModel(w, req.Model, false) {
		return
	}

	// Attribute pool traffic to the route that fell through to it. req.Model is
	// still the raw client model here; the rewrite happens further down.
	r = withPoolRouteContext(r, req.Model)

	storedInputCopy := append(json.RawMessage(nil), req.Input...)

	storeResponse := true
	if req.Store != nil {
		storeResponse = *req.Store
	}

	// Derive the requesting principal so a stored response can only be continued
	// by its owner. With auth enabled the principal is the matched API key ID;
	// with auth disabled the proxy is single-user and shares one anonymous scope.
	authEnabled := config.IsApiKeyRequired()
	ownerPrincipal := responsesOwnerPrincipal(r.Context(), authEnabled)

	var historyMessages []OpenAIMessage
	if req.PreviousResponseID != "" {
		prev, loadErr := loadResponseForOwner(req.PreviousResponseID, ownerPrincipal, authEnabled)
		if loadErr != nil {
			// Generic message: never reveal whether the ID exists but is owned by
			// someone else vs. does not exist at all.
			h.sendOpenAIError(w, 404, "invalid_request_error",
				"previous_response_id not found")
			return
		}
		historyMessages = expandPreviousResponseHistory(prev, ownerPrincipal, authEnabled)
	}

	inputMessages, err := parseResponsesInput(req.Input)
	if err != nil {
		h.sendOpenAIError(w, 400, "invalid_request_error", err.Error())
		return
	}

	finalMessages := make([]OpenAIMessage, 0, len(historyMessages)+len(inputMessages)+1)
	finalMessages = append(finalMessages, historyMessages...)
	if strings.TrimSpace(req.Instructions) != "" {
		// New instructions on this turn always take effect, even when
		// continuing from previous_response_id. Place them after the
		// expanded history so they apply to the current and future turns,
		// while ancestor instructions (re-emitted by expandPreviousResponseHistory)
		// stay in scope for the historical exchanges they shaped.
		finalMessages = append(finalMessages, OpenAIMessage{
			Role:    "system",
			Content: req.Instructions,
		})
	}
	finalMessages = append(finalMessages, inputMessages...)

	if len(finalMessages) == 0 {
		h.sendOpenAIError(w, 400, "invalid_request_error", "input must contain at least one message")
		return
	}

	hasUser := false
	for _, m := range finalMessages {
		if m.Role == "user" {
			hasUser = true
			break
		}
	}
	if !hasUser {
		h.sendOpenAIError(w, 400, "invalid_request_error", "input must contain at least one user message")
		return
	}

	// Kiro-native fork: compress the assembled history (stored turns plus this
	// input). Stored responses keep the client's original text; only what is sent
	// upstream is shortened, and the memo keeps old turns byte-identical.
	finalMessages = run.compressOpenAIMessages(r.Context(), finalMessages, req.Model)

	openaiReq := &OpenAIRequest{
		Model:    req.Model,
		Messages: finalMessages,
		Stream:   req.Stream,
		Tools:    req.Tools,
		behavior: kiroBehavior,
	}
	if req.Temperature != nil {
		openaiReq.Temperature = *req.Temperature
	}
	if req.MaxOutputTokens != nil {
		openaiReq.MaxTokens = *req.MaxOutputTokens
	}

	thinkingCfg := config.GetThinkingConfig()
	actualModel, thinking, nameEffort := ParseModelThinkingAndEffort(req.Model, thinkingCfg.Suffix)
	openaiReq.Model = actualModel
	applyOpenAIModelNameEffort(openaiReq, nameEffort)
	// The level OpenAIToKiro turns into the prompt hint. Only the model name
	// sets it here: this path does not read the body's reasoning.effort.
	r = withEventReasoning(r, kiroEventReasoning(resolveEffortForPayload(thinking, openAIRequestEffort(openaiReq))))
	noteAPIKeyMeta(r.Context(), "responses", clientModel, actualModel, req.Stream)

	estimatedInputTokens := estimateOpenAIRequestInputTokens(openaiReq) + behaviorTokens(openaiReq.behavior)
	kiroPayload := OpenAIToKiro(openaiReq, thinking)

	apiKeyID := apiKeyIDFromContext(r.Context())
	respID := generateResponseID()

	if req.Stream {
		h.handleResponsesStream(r.Context(), w, kiroPayload, actualModel, thinking, estimatedInputTokens,
			apiKeyID, ownerPrincipal, respID, &req, storedInputCopy, storeResponse)
		return
	}

	h.handleResponsesNonStream(r.Context(), w, kiroPayload, actualModel, thinking, estimatedInputTokens,
		apiKeyID, ownerPrincipal, respID, &req, storedInputCopy, storeResponse)
}

// responsesOwnerPrincipal returns the principal that owns responses created on
// this request: the API key ID when auth is enabled, else the shared anonymous
// scope. Falls back to anonymous if auth is enabled but no key ID is present
// (should not happen once authenticate() has run, but stay fail-safe).
func responsesOwnerPrincipal(ctx context.Context, authEnabled bool) string {
	if !authEnabled {
		return anonymousOwner
	}
	if id := apiKeyIDFromContext(ctx); id != "" {
		return id
	}
	return anonymousOwner
}

func (h *Handler) handleResponsesNonStream(
	ctx context.Context, w http.ResponseWriter, payload *KiroPayload, model string, thinking bool,
	estimatedInputTokens int, apiKeyID, ownerPrincipal, respID string,
	req *ResponsesRequest, storedInput json.RawMessage, storeResponse bool,
) {
	// Non-stream: fully buffered, so the guard is never committed and a late
	// upstream error can still retry (invariant #7). No committed-failure branch.
	reqStart := time.Now()
	acc := newAPIKeyUsageAcc(estimatedInputTokens)
	defer noteLeaseUsageOnExit(ctx, acc)
	guard := &streamGuard{}
	ex := newChatExecutor(h.pool, h.ensureValidToken, h.handleAccountFailure, model)

	attempt := func(ctx context.Context, account *config.Account) attemptOutcome {
		acc.markProviderStarted()
		var content, reasoningContent string
		var toolUses []KiroToolUse
		var inputTokens, outputTokens int
		var credits float64
		var realInputTokens int
		var upstreamStopReason string

		callback := &KiroStreamCallback{
			OnText: func(text string, isThinking bool) {
				if isThinking {
					reasoningContent += text
				} else {
					content += text
				}
			},
			OnToolUse:  func(tu KiroToolUse) { toolUses = append(toolUses, tu) },
			OnComplete: func(inTok, outTok int) { inputTokens = inTok; outputTokens = outTok },
			OnCredits:  func(c float64) { credits = c },
			OnContextUsage: func(pct float64) {
				realInputTokens = int(pct * float64(getContextWindowSize(model)) / 100.0)
			},
			OnStopReason: func(reason string) { upstreamStopReason = reason },
		}
		callback = observeKiroCallback(acc, callback)

		measure := func() (int, int, string, bool) {
			return len(content), len(toolUses), upstreamStopReason, reasoningContent != ""
		}

		reset := func() {
			content = ""
			reasoningContent = ""
			toolUses = nil
			inputTokens = 0
			outputTokens = 0
			credits = 0
			realInputTokens = 0
			acc.resetObserved()
			upstreamStopReason = ""
		}

		// Fully buffered path: nothing reaches the client until the response is
		// encoded, so a retry can never duplicate output — hence a nil canRetry.
		err := runKiroWithIntegrityRetry(ctx, account, payload, callback, measure, reset, nil)
		if err != nil {
			if ctx.Err() != nil {
				return attemptHandled()
			}
			// A truncated upstream stream is an upstream hiccup, not the account's
			// fault: move to the next account without blaming this one.
			if isStreamIntegrityError(err) {
				return attemptRotateWithoutBlame(err)
			}
			return attemptAccountFailed(err)
		}

		finalContent, _ := extractThinkingFromContent(content)
		if !thinking {
			reasoningContent = ""
		}

		upstreamInput := inputTokens
		var legacyInput int
		if realInputTokens > 0 {
			legacyInput = realInputTokens
		} else if upstreamInput > 0 {
			legacyInput = upstreamInput
		} else {
			legacyInput = estimatedInputTokens
		}
		estimatedOutput := estimateOpenAIOutputTokens(finalContent, reasoningContent, toolUses)

		accountedInput, clientInput := usageSplit(upstreamInput, estimatedInputTokens, legacyInput)
		accountedOutput, clientOutput := usageSplit(outputTokens, estimatedOutput, estimatedOutput)

		h.recordAccountedSuccess(ctx, apiKeyID, accountedInput, accountedOutput, credits, upstreamInput, outputTokens)
		h.pool.RecordSuccess(account.ID)
		h.pool.UpdateStats(account.ID, accountedInput+accountedOutput, credits)
		finish := kiroFinish(upstreamStopReason, len(toolUses))
		noteAPIKeyFinish(ctx, finish)
		// The responses path keeps no RequestLog entry (it predates that ring),
		// but it must still reach the metrics dashboard like every other endpoint.
		recordKiroMetric(kiroMetric{
			Endpoint:     "responses",
			Model:        model,
			AccountID:    account.ID,
			Ok:           true,
			RouteID:      poolRouteIDFromContext(ctx),
			ClientIP:     clientIPFromContext(ctx),
			UserAgent:    userAgentFromContext(ctx),
			ApiKeyID:     apiKeyIDFromContext(ctx),
			ApiKeyName:   apiKeyNameFromContext(ctx),
			Reasoning:    eventReasoningFromContext(ctx),
			InputTokens:  accountedInput,
			OutputTokens: accountedOutput,
			Credits:      credits,
			DurationMs:   time.Since(reqStart).Milliseconds(),
			Finish:       finish,
		})

		respObj := buildResponsesObject(respID, model, finalContent, toolUses, clientInput, clientOutput, req, upstreamStopReason)
		respObj.StoredInput = storedInput
		respObj.Instructions = req.Instructions

		if storeResponse {
			if saveErr := saveResponse(respObj, ownerPrincipal, apiKeyID); saveErr != nil {
				logResponsesPersistFailure(respObj.ID, saveErr)
			}
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(respObj)
		return attemptHandled()
	}

	onExhausted := func(noAccounts bool, lastErr error) {
		if noAccounts {
			h.sendOpenAIError(w, 503, "server_error", "No available accounts")
			return
		}
		pub := h.recordUpstreamFailure(ctx, "responses", model, "", "", "", lastErr)
		h.recordFailure()
		h.sendPublicOpenAIError(w, pub)
	}

	ex.Run(ctx, guard, attempt, nil, onExhausted)
}

func mapResponsesCompletion(reason string) (status, incompleteReason string) {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "max_tokens", "max_output_tokens", "length", "model_context_window_exceeded", "context_window_exceeded":
		return "incomplete", "max_output_tokens"
	case "refusal", "content_filter", "content_filtered", "guardrail_intervened":
		return "incomplete", "content_filter"
	default:
		return "completed", ""
	}
}

func buildResponsesObject(
	id, model, content string, toolUses []KiroToolUse,
	inputTokens, outputTokens int, req *ResponsesRequest, upstreamStopReason string,
) *ResponsesObject {
	output := make([]ResponseOutputItem, 0, 1+len(toolUses))

	if strings.TrimSpace(content) != "" {
		output = append(output, ResponseOutputItem{
			ID:     generateOutputItemID("msg"),
			Type:   "message",
			Role:   "assistant",
			Status: "completed",
			Content: []ResponseContentPart{{
				Type: "output_text",
				Text: content,
			}},
		})
	}

	for _, tu := range toolUses {
		args, _ := json.Marshal(tu.Input)
		output = append(output, ResponseOutputItem{
			ID:        generateOutputItemID("fc"),
			Type:      "function_call",
			Status:    "completed",
			CallID:    tu.ToolUseID,
			Name:      tu.Name,
			Arguments: string(args),
		})
	}

	if len(output) == 0 {
		output = append(output, ResponseOutputItem{
			ID:     generateOutputItemID("msg"),
			Type:   "message",
			Role:   "assistant",
			Status: "completed",
			Content: []ResponseContentPart{{
				Type: "output_text",
				Text: "",
			}},
		})
	}

	status, incompleteReason := mapResponsesCompletion(upstreamStopReason)
	var incompleteDetails *ResponsesIncompleteDetails
	if incompleteReason != "" {
		incompleteDetails = &ResponsesIncompleteDetails{Reason: incompleteReason}
	}

	return &ResponsesObject{
		ID:                 id,
		Object:             "response",
		CreatedAt:          time.Now().Unix(),
		Status:             status,
		Model:              model,
		Output:             output,
		Usage:              ResponsesUsage{InputTokens: inputTokens, OutputTokens: outputTokens, TotalTokens: inputTokens + outputTokens},
		PreviousResponseID: req.PreviousResponseID,
		Metadata:           req.Metadata,
		IncompleteDetails:  incompleteDetails,
	}
}

func (h *Handler) handleResponsesStream(
	ctx context.Context, w http.ResponseWriter, payload *KiroPayload, model string, thinking bool,
	estimatedInputTokens int, apiKeyID, ownerPrincipal, respID string,
	req *ResponsesRequest, storedInput json.RawMessage, storeResponse bool,
) {
	reqStart := time.Now()
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Armed on the first byte. This handler writes response.created before any
	// upstream attempt, so heartbeats may also cover the wait for the first
	// account; a retry after that point never needed an untouched response.
	w, keepalive := wrapSSEKeepalive(w, providererr.DialectResponses, true)
	defer keepalive.Stop()

	flusher, ok := w.(http.Flusher)
	if !ok {
		h.sendOpenAIError(w, 500, "server_error", "Streaming not supported")
		return
	}

	acc := newAPIKeyUsageAcc(estimatedInputTokens)
	defer noteLeaseUsageOnExit(ctx, acc)

	send := func(eventName string, payload interface{}) {
		data, err := json.Marshal(payload)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, string(data))
		flusher.Flush()
	}

	createdAt := time.Now().Unix()
	initial := &ResponsesObject{
		ID:                 respID,
		Object:             "response",
		CreatedAt:          createdAt,
		Status:             "in_progress",
		Model:              model,
		Output:             []ResponseOutputItem{},
		Usage:              ResponsesUsage{},
		PreviousResponseID: req.PreviousResponseID,
		Metadata:           req.Metadata,
	}
	send("response.created", map[string]interface{}{
		"type":     "response.created",
		"response": initial,
	})

	guard := &streamGuard{}
	ex := newChatExecutor(h.pool, h.ensureValidToken, h.handleAccountFailure, model)

	attempt := func(ctx context.Context, account *config.Account) attemptOutcome {
		acc.markProviderStarted()
		send("response.in_progress", map[string]interface{}{
			"type":     "response.in_progress",
			"response": initial,
		})

		var (
			fullText           strings.Builder
			reasoningText      strings.Builder
			toolUses           []KiroToolUse
			inputTokens        int
			outputTokens       int
			credits            float64
			realInputTokens    int
			upstreamStopReason string
		)

		messageItemID := generateOutputItemID("msg")
		messageStarted := false
		outputIndex := 0
		contentIndex := 0

		ensureMessageStarted := func() {
			if messageStarted {
				return
			}
			messageStarted = true
			send("response.output_item.added", map[string]interface{}{
				"type":         "response.output_item.added",
				"output_index": outputIndex,
				"item": map[string]interface{}{
					"id":      messageItemID,
					"type":    "message",
					"role":    "assistant",
					"status":  "in_progress",
					"content": []map[string]interface{}{},
				},
			})
			send("response.content_part.added", map[string]interface{}{
				"type":          "response.content_part.added",
				"item_id":       messageItemID,
				"output_index":  outputIndex,
				"content_index": contentIndex,
				"part": map[string]interface{}{
					"type": "output_text",
					"text": "",
				},
			})
		}

		callback := &KiroStreamCallback{
			OnText: func(text string, isThinking bool) {
				if text == "" {
					return
				}
				if isThinking {
					reasoningText.WriteString(text)
					return
				}
				fullText.WriteString(text)
				ensureMessageStarted()
				send("response.output_text.delta", map[string]interface{}{
					"type":          "response.output_text.delta",
					"item_id":       messageItemID,
					"output_index":  outputIndex,
					"content_index": contentIndex,
					"delta":         text,
				})
				guard.Commit()
			},
			OnToolUse: func(tu KiroToolUse) {
				if messageStarted {
					send("response.content_part.done", map[string]interface{}{
						"type":          "response.content_part.done",
						"item_id":       messageItemID,
						"output_index":  outputIndex,
						"content_index": contentIndex,
						"part": map[string]interface{}{
							"type": "output_text",
							"text": fullText.String(),
						},
					})
					send("response.output_item.done", map[string]interface{}{
						"type":         "response.output_item.done",
						"output_index": outputIndex,
						"item": map[string]interface{}{
							"id":     messageItemID,
							"type":   "message",
							"role":   "assistant",
							"status": "completed",
							"content": []map[string]interface{}{{
								"type": "output_text",
								"text": fullText.String(),
							}},
						},
					})
					messageStarted = false
					outputIndex++
				}

				toolUses = append(toolUses, tu)
				args, _ := json.Marshal(tu.Input)
				fcID := generateOutputItemID("fc")
				send("response.output_item.added", map[string]interface{}{
					"type":         "response.output_item.added",
					"output_index": outputIndex,
					"item": map[string]interface{}{
						"id":        fcID,
						"type":      "function_call",
						"status":    "in_progress",
						"call_id":   tu.ToolUseID,
						"name":      tu.Name,
						"arguments": "",
					},
				})
				send("response.function_call_arguments.delta", map[string]interface{}{
					"type":         "response.function_call_arguments.delta",
					"item_id":      fcID,
					"output_index": outputIndex,
					"delta":        string(args),
				})
				send("response.output_item.done", map[string]interface{}{
					"type":         "response.output_item.done",
					"output_index": outputIndex,
					"item": map[string]interface{}{
						"id":        fcID,
						"type":      "function_call",
						"status":    "completed",
						"call_id":   tu.ToolUseID,
						"name":      tu.Name,
						"arguments": string(args),
					},
				})
				outputIndex++
				guard.Commit()
			},
			OnComplete: func(inTok, outTok int) { inputTokens = inTok; outputTokens = outTok },
			OnCredits:  func(c float64) { credits = c },
			OnContextUsage: func(pct float64) {
				realInputTokens = int(pct * float64(getContextWindowSize(model)) / 100.0)
			},
			OnStopReason: func(reason string) { upstreamStopReason = reason },
		}
		callback = observeKiroCallback(acc, callback)

		measure := func() (int, int, string, bool) {
			return fullText.Len(), len(toolUses), upstreamStopReason, reasoningText.Len() > 0
		}

		// Only reached while the guard is uncommitted, i.e. before any content or
		// function-call item was sent, so the output_index / content_index cursors
		// are still untouched and only the accumulators need clearing.
		reset := func() {
			fullText.Reset()
			reasoningText.Reset()
			toolUses = nil
			inputTokens = 0
			outputTokens = 0
			credits = 0
			realInputTokens = 0
			upstreamStopReason = ""
			acc.resetObserved()
		}

		// canRetry mirrors the guard: once a client-visible byte is out, a retry
		// would concatenate two partial answers, so the integrity error is
		// surfaced instead.
		err := runKiroWithIntegrityRetry(ctx, account, payload, callback, measure, reset,
			func() bool { return !guard.Committed() })
		if err != nil {
			if ctx.Err() != nil {
				return attemptHandled()
			}
			// A truncated stream is an upstream fault, not the account's.
			if isStreamIntegrityError(err) {
				return attemptRotateWithoutBlame(err)
			}
			return attemptAccountFailed(err)
		}

		finalContent, _ := extractThinkingFromContent(fullText.String())
		reasoning := reasoningText.String()
		if !thinking {
			reasoning = ""
		}

		if messageStarted {
			send("response.content_part.done", map[string]interface{}{
				"type":          "response.content_part.done",
				"item_id":       messageItemID,
				"output_index":  outputIndex,
				"content_index": contentIndex,
				"part": map[string]interface{}{
					"type": "output_text",
					"text": finalContent,
				},
			})
			send("response.output_item.done", map[string]interface{}{
				"type":         "response.output_item.done",
				"output_index": outputIndex,
				"item": map[string]interface{}{
					"id":     messageItemID,
					"type":   "message",
					"role":   "assistant",
					"status": "completed",
					"content": []map[string]interface{}{{
						"type": "output_text",
						"text": finalContent,
					}},
				},
			})
		}

		upstreamInput := inputTokens
		var legacyInput int
		if realInputTokens > 0 {
			legacyInput = realInputTokens
		} else if upstreamInput > 0 {
			legacyInput = upstreamInput
		} else {
			legacyInput = estimatedInputTokens
		}
		estimatedOutput := estimateOpenAIOutputTokens(finalContent, reasoning, toolUses)

		accountedInput, clientInput := usageSplit(upstreamInput, estimatedInputTokens, legacyInput)
		accountedOutput, clientOutput := usageSplit(outputTokens, estimatedOutput, estimatedOutput)

		h.recordAccountedSuccess(ctx, apiKeyID, accountedInput, accountedOutput, credits, upstreamInput, outputTokens)
		h.pool.RecordSuccess(account.ID)
		h.pool.UpdateStats(account.ID, accountedInput+accountedOutput, credits)
		finish := kiroFinish(upstreamStopReason, len(toolUses))
		noteAPIKeyFinish(ctx, finish)
		// The responses path keeps no RequestLog entry (it predates that ring),
		// but it must still reach the metrics dashboard like every other endpoint.
		recordKiroMetric(kiroMetric{
			Endpoint:     "responses",
			Model:        model,
			AccountID:    account.ID,
			Ok:           true,
			RouteID:      poolRouteIDFromContext(ctx),
			ClientIP:     clientIPFromContext(ctx),
			UserAgent:    userAgentFromContext(ctx),
			ApiKeyID:     apiKeyIDFromContext(ctx),
			ApiKeyName:   apiKeyNameFromContext(ctx),
			Reasoning:    eventReasoningFromContext(ctx),
			InputTokens:  accountedInput,
			OutputTokens: accountedOutput,
			Credits:      credits,
			DurationMs:   time.Since(reqStart).Milliseconds(),
			Finish:       finish,
		})

		respObj := buildResponsesObject(respID, model, finalContent, toolUses, clientInput, clientOutput, req, upstreamStopReason)
		respObj.CreatedAt = createdAt
		respObj.StoredInput = storedInput
		respObj.Instructions = req.Instructions

		if storeResponse {
			if saveErr := saveResponse(respObj, ownerPrincipal, apiKeyID); saveErr != nil {
				logResponsesPersistFailure(respObj.ID, saveErr)
			}
		}

		send("response.completed", map[string]interface{}{
			"type":     "response.completed",
			"response": respObj,
		})
		fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
		return attemptHandled()
	}

	sendResponseFailed := func(pub providererr.PublicError) {
		noteAPIKeyHTTPStatus(ctx, pub.HTTPStatus, providererr.EnvelopeType(pub.Code, false), pub.MessageOrDefault())
		send("response.failed", map[string]interface{}{
			"type": "response.failed",
			"response": map[string]interface{}{
				"id":     respID,
				"status": "failed",
				"error": map[string]string{
					"type":    providererr.EnvelopeType(pub.Code, false),
					"message": pub.MessageOrDefault(),
					"code":    pub.Code,
				},
			},
		})
	}

	// Responses' mid-stream (post-commit) failure surface: emit response.failed +
	// recordFailure. Unlike Claude/OpenAI, the pre-refactor loop did NOT call
	// handleAccountFailure on the committed branch (only the uncommitted retry
	// branch did), so onCommitted must not either.
	onCommitted := func(_ *config.Account, err error) {
		pub := h.recordUpstreamFailure(ctx, "responses", model, "", "", "", err)
		sendResponseFailed(pub)
		h.recordFailure()
	}

	onExhausted := func(noAccounts bool, lastErr error) {
		if noAccounts {
			// No account was ever usable: emit response.failed with no recordFailure,
			// matching the pre-refactor tail. The API-key lease still settles as
			// rejected so the reservation cannot leak or fake-exhaust quota.
			sendResponseFailed(providererr.PublicError{
				Code:       apikey.ErrorNoAvailableAccounts,
				Message:    "No available accounts",
				HTTPStatus: http.StatusServiceUnavailable,
			})
			return
		}
		h.recordFailure()
		pub := h.recordUpstreamFailure(ctx, "responses", model, "", "", "", lastErr)
		sendResponseFailed(pub)
	}

	ex.Run(ctx, guard, attempt, onCommitted, onExhausted)
}
