package proxy

import "encoding/json"

type ResponsesRequest struct {
	Model              string            `json:"model"`
	Input              json.RawMessage   `json:"input"`
	Instructions       string            `json:"instructions,omitempty"`
	Stream             bool              `json:"stream,omitempty"`
	Tools              []OpenAITool      `json:"tools,omitempty"`
	ToolChoice         json.RawMessage   `json:"tool_choice,omitempty"`
	PreviousResponseID string            `json:"previous_response_id,omitempty"`
	Store              *bool             `json:"store,omitempty"`
	Temperature        *float64          `json:"temperature,omitempty"`
	MaxOutputTokens    *int              `json:"max_output_tokens,omitempty"`
	Metadata           map[string]string `json:"metadata,omitempty"`
	// Reasoning is read only to record the effort a relayed request carries on
	// its metrics event; the Kiro path does not use it. It stays raw so a
	// malformed value cannot fail a request that parsed before it was read.
	Reasoning json.RawMessage `json:"reasoning,omitempty"`
}

// reasoningEffort returns reasoning.effort, or "" when the request has none or
// it is not an object with a string effort.
func (r *ResponsesRequest) reasoningEffort() string {
	if r == nil || len(r.Reasoning) == 0 {
		return ""
	}
	var reasoning struct {
		Effort string `json:"effort"`
	}
	if json.Unmarshal(r.Reasoning, &reasoning) != nil {
		return ""
	}
	return reasoning.Effort
}

type ResponsesObject struct {
	ID                 string                      `json:"id"`
	Object             string                      `json:"object"`
	CreatedAt          int64                       `json:"created_at"`
	Status             string                      `json:"status"`
	Model              string                      `json:"model"`
	Output             []ResponseOutputItem        `json:"output"`
	Usage              ResponsesUsage              `json:"usage"`
	PreviousResponseID string                      `json:"previous_response_id,omitempty"`
	Metadata           map[string]string           `json:"metadata,omitempty"`
	Error              *ResponsesError             `json:"error,omitempty"`
	IncompleteDetails  *ResponsesIncompleteDetails `json:"incomplete_details,omitempty"`
	Instructions       string                      `json:"instructions,omitempty"`
	StoredInput        json.RawMessage             `json:"-"`
	StoredInstr        string                      `json:"-"`
	StoredAt           int64                       `json:"stored_at,omitempty"`
}

type ResponseOutputItem struct {
	ID        string                `json:"id"`
	Type      string                `json:"type"`
	Role      string                `json:"role,omitempty"`
	Status    string                `json:"status,omitempty"`
	Content   []ResponseContentPart `json:"content,omitempty"`
	CallID    string                `json:"call_id,omitempty"`
	Name      string                `json:"name,omitempty"`
	Arguments string                `json:"arguments,omitempty"`
}

type ResponseContentPart struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type ResponsesUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

type ResponsesError struct {
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

type ResponsesIncompleteDetails struct {
	Reason string `json:"reason"`
}
