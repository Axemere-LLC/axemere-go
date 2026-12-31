package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// labelsDroppedHeader is the response header the gateway sets when it drops
// one or more attribution labels (over the per-call cap, invalid key/value,
// or an unparseable labels header on the request).
const labelsDroppedHeader = "X-MVGC-Labels-Dropped"

// Client is the Axemere Gateway SDK client.
// Create one via NewClient; it is safe for concurrent use.
type Client struct {
	cfg          *Config
	httpClient   *http.Client
	streamClient *http.Client
}

// NewClient creates a new Client from the provided Config.
func NewClient(cfg *Config) (*Client, error) {
	if cfg == nil {
		return nil, &GatewayError{Message: "config must not be nil"}
	}
	if cfg.GatewayURL == "" {
		return nil, fmt.Errorf("GatewayURL is required; set AXEMERE_GATEWAY_URL or use WithGatewayURL()")
	}
	return &Client{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: cfg.Timeout,
		},
		// Streaming responses are long-lived; rely on context cancellation
		// rather than a client-level timeout.
		streamClient: &http.Client{
			Timeout: 0,
		},
	}, nil
}

// Execute sends a single governed request to the gateway and returns the full response.
func (c *Client) Execute(ctx context.Context, req ExecuteRequest) (*ExecuteResponse, error) {
	body, _, err := c.buildRequest(req)
	if err != nil {
		return nil, err
	}

	endpoint := strings.TrimRight(c.cfg.GatewayURL, "/") + "/v1/actions:execute"

	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return nil, fmt.Errorf("build http request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.cfg.GatewayToken != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.cfg.GatewayToken)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		if isTimeoutErr(err) {
			return nil, &GatewayTimeoutError{}
		}
		return nil, &GatewayError{Message: err.Error(), Err: err}
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &GatewayError{Message: "read response: " + err.Error(), StatusCode: resp.StatusCode, Err: err}
	}

	result, err := parseExecuteResponse(resp.StatusCode, respBytes)
	if err != nil {
		return nil, err
	}
	result.LabelsDropped = parseLabelsDroppedHeader(resp.Header.Get(labelsDroppedHeader))
	logLabelsDropped(result.LabelsDropped)
	return result, nil
}

// Stream sends a governed streaming request. It returns a channel that delivers
// StreamChunk values. The channel is closed after the final chunk or on error.
//
// IMPORTANT: the caller MUST cancel the context when finished reading — not just
// break out of the range loop. A background goroutine reads from the network and
// sends on the returned channel; it only unblocks when the channel is fully drained
// OR the context is cancelled. If you stop ranging early without cancelling, that
// goroutine leaks until the stream completes on its own. The idiomatic pattern is:
//
//	ctx, cancel := context.WithCancel(ctx)
//	defer cancel()
//	ch, err := client.Stream(ctx, req)
//	// ... range over ch; defer cancel() guarantees cleanup on early return.
func (c *Client) Stream(ctx context.Context, req ExecuteRequest) (<-chan StreamChunk, error) {
	body, _, err := c.buildRequest(req)
	if err != nil {
		return nil, err
	}

	// Add stream flag to params.
	body.Action.Params["stream"] = true

	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	endpoint := strings.TrimRight(c.cfg.GatewayURL, "/") + "/v1/actions:execute"

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return nil, fmt.Errorf("build http request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if c.cfg.GatewayToken != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.cfg.GatewayToken)
	}

	resp, err := c.streamClient.Do(httpReq)
	if err != nil {
		if isTimeoutErr(err) {
			return nil, &GatewayTimeoutError{}
		}
		return nil, &GatewayError{Message: err.Error(), Err: err}
	}

	if resp.StatusCode != http.StatusOK {
		defer func() { _ = resp.Body.Close() }()
		respBytes, _ := io.ReadAll(resp.Body)
		_, parseErr := parseExecuteResponse(resp.StatusCode, respBytes)
		if parseErr != nil {
			return nil, parseErr
		}
		return nil, &GatewayError{
			Message:    fmt.Sprintf("unexpected status %d", resp.StatusCode),
			StatusCode: resp.StatusCode,
		}
	}

	labelsDropped := parseLabelsDroppedHeader(resp.Header.Get(labelsDroppedHeader))
	logLabelsDropped(labelsDropped)

	ch := make(chan StreamChunk, 8)
	go func() {
		defer func() { _ = resp.Body.Close() }()
		defer close(ch)
		readSSE(ctx, resp.Body, ch, labelsDropped)
	}()

	return ch, nil
}

// buildRequest validates the request and constructs the actionRequest wire body.
func (c *Client) buildRequest(req ExecuteRequest) (actionRequest, providerRoute, error) {
	provider := req.Provider
	if provider == "" {
		provider = c.cfg.DefaultProvider
	}
	if provider == "" {
		return actionRequest{}, providerRoute{}, &GatewayError{Message: "provider must be set"}
	}

	model := req.Model
	if model == "" {
		model = c.cfg.DefaultModel
	}
	if model == "" {
		return actionRequest{}, providerRoute{}, &GatewayError{Message: "model must be set"}
	}

	route, ok := providerRoutes[provider]
	if !ok {
		return actionRequest{}, providerRoute{}, &GatewayError{Message: "unknown provider: " + provider}
	}

	targetHost := req.TargetHost
	if targetHost == "" {
		targetHost = route.host
	}
	if targetHost == "" {
		return actionRequest{}, providerRoute{}, &GatewayError{Message: "provider " + provider + " has no default host; set ExecuteRequest.TargetHost explicitly"}
	}

	targetPath := route.path
	if strings.Contains(targetPath, "{model}") {
		targetPath = strings.ReplaceAll(targetPath, "{model}", model)
	}

	// Build params: model + messages first, then caller overrides.
	var params map[string]any
	switch route.format {
	case "anthropic":
		params = buildAnthropicParams(model, req.Messages)
		maps.Copy(params, req.Params)
		if tools, ok := params["tools"]; ok {
			params["tools"] = translateAnthropicTools(tools)
		}
		if choice, ok := params["tool_choice"]; ok {
			params["tool_choice"] = translateAnthropicToolChoice(choice)
		}
	case "gemini":
		// buildGeminiParams consumes req.Params itself: temperature/max_tokens
		// fold into generationConfig instead of landing as invalid top-level
		// keys, which Gemini's API rejects outright.
		params = buildGeminiParams(req.Messages, req.Params)
	default:
		params = map[string]any{
			"model":    model,
			"messages": req.Messages,
		}
		maps.Copy(params, req.Params)
	}

	// Merge labels: config base, then per-call overrides.
	labels := make(map[string]string, len(c.cfg.Labels)+len(req.Labels))
	maps.Copy(labels, c.cfg.Labels)
	maps.Copy(labels, req.Labels)
	if len(labels) == 0 {
		labels = nil
	}

	// Resolve workload/project/account/customer with per-call priority.
	workloadID := req.WorkloadID
	if workloadID == "" {
		workloadID = c.cfg.WorkloadID
	}
	projectID := req.ProjectID
	if projectID == "" {
		projectID = c.cfg.ProjectID
	}
	accountID := req.AccountID
	if accountID == "" {
		accountID = c.cfg.AccountID
	}
	customerID := req.CustomerID
	if customerID == "" {
		customerID = c.cfg.CustomerID
	}

	credHint := req.ProviderAPIKey
	if credHint == "" {
		credHint = c.cfg.ProviderAPIKey
	}

	// Prefer a time-ordered UUIDv7; fall back to v4 if the system clock/entropy
	// source rejects v7 rather than panicking on an otherwise-valid request.
	requestID, err := uuid.NewV7()
	if err != nil {
		requestID = uuid.New()
	}

	ar := actionRequest{
		Schema:          "mvgc.action_request.v2",
		RequestID:       requestID.String(),
		OrgID:           "",
		WorkloadID:      workloadID,
		IngressMode:     "explicit_action_request",
		DelegationToken: req.DelegationToken,
		CredentialHint:  credHint,
		Action: actionBlock{
			Type:       "ai.infer",
			Method:     "POST",
			TargetHost: targetHost,
			TargetPath: targetPath,
			Params:     params,
		},
		Attribution: attributionBlock{
			ProjectID:  projectID,
			AccountID:  accountID,
			CustomerID: customerID,
			Labels:     labels,
		},
	}

	return ar, route, nil
}

// defaultAnthropicMaxTokens is sent when the caller does not supply max_tokens
// via ExecuteRequest.Params. Anthropic's Messages API rejects requests that
// omit it ("max_tokens: Field required"), unlike OpenAI-compatible APIs where
// it is optional.
const defaultAnthropicMaxTokens = 1024

// buildAnthropicParams shapes params for Anthropic's Messages API: a
// "system"-role message is not valid inside messages there, so it is lifted
// out into a separate top-level "system" field, and max_tokens is required.
func buildAnthropicParams(model string, messages []Message) map[string]any {
	anthropicMessages := make([]Message, 0, len(messages))
	var system string
	for _, m := range messages {
		if m.Role == "system" {
			if system == "" {
				system = m.Content
			}
			continue
		}
		anthropicMessages = append(anthropicMessages, m)
	}

	params := map[string]any{
		"model":      model,
		"messages":   anthropicMessages,
		"max_tokens": defaultAnthropicMaxTokens,
	}
	if system != "" {
		params["system"] = system
	}
	return params
}

// translateAnthropicTools converts OpenAI-shaped function tools into
// Anthropic's custom-tool shape. Anthropic's "type" field is a discriminator
// for its own built-in tools (bash_20250124, web_search_20250305, etc.) plus
// "custom" — it has no "type": "function" convention, and its schema field
// is "input_schema", not "parameters". A caller sending OpenAI-shaped tools
// gets a hard 400 from Anthropic's real API today. Native Anthropic tool
// blocks (anything without "type": "function") pass through unchanged, so
// callers who already speak Anthropic's format directly aren't
// double-converted.
func translateAnthropicTools(tools any) any {
	list, ok := tools.([]any)
	if !ok {
		return tools
	}

	translated := make([]any, len(list))
	for i, tool := range list {
		t, ok := tool.(map[string]any)
		if !ok {
			translated[i] = tool
			continue
		}
		fn, ok := t["function"].(map[string]any)
		if t["type"] != "function" || !ok {
			translated[i] = tool
			continue
		}
		entry := map[string]any{"name": fn["name"]}
		if desc, ok := fn["description"]; ok {
			entry["description"] = desc
		}
		if params, ok := fn["parameters"]; ok {
			entry["input_schema"] = params
		}
		translated[i] = entry
	}
	return translated
}

// translateAnthropicToolChoice converts OpenAI-shaped tool_choice into
// Anthropic's shape. OpenAI: "auto" | "required" | "none" |
// {"type":"function","function":{"name":...}}. Anthropic: {"type":"auto"} |
// {"type":"any"} | {"type":"none"} | {"type":"tool","name":...}. A value
// already shaped like Anthropic's (no "function" key) passes through
// unchanged.
//
// "auto", "required", and forcing a specific tool are live-verified:
// Anthropic returns the expected tool_use behavior for each. "none" is
// syntactically accepted by Anthropic's API (no error) but, in testing, did
// NOT suppress tool use the way OpenAI's "none" does — the model still
// called the tool. That looks like a real semantic difference on
// Anthropic's side (it may not support true tool suppression while tools
// are listed), not a bug in this translation, but treat "none" as
// best-effort until confirmed further.
func translateAnthropicToolChoice(choice any) any {
	switch choice {
	case "auto":
		return map[string]any{"type": "auto"}
	case "required":
		return map[string]any{"type": "any"}
	case "none":
		return map[string]any{"type": "none"}
	}
	if c, ok := choice.(map[string]any); ok && c["type"] == "function" {
		if fn, ok := c["function"].(map[string]any); ok {
			if name, ok := fn["name"]; ok {
				return map[string]any{"type": "tool", "name": name}
			}
		}
	}
	return choice
}

// translateGeminiToolChoice converts OpenAI-shaped tool_choice into Gemini's
// toolConfig shape. Gemini's real API has no top-level tool_choice field at
// all — sending one gets a flat 400 ("Unknown name \"tool_choice\": Cannot
// find field."). Tool-use steering lives at
// toolConfig.functionCallingConfig.mode (AUTO | ANY | NONE), plus
// allowedFunctionNames to force a specific tool. The caller is responsible
// for moving the key from "tool_choice" to "toolConfig" in the outgoing
// params — this only translates the value. Live-verified: all four shapes
// below produce the expected behavior, including "none" genuinely
// suppressing tool use (unlike Anthropic's tool_choice="none", which
// doesn't).
func translateGeminiToolChoice(choice any) any {
	switch choice {
	case "auto":
		return map[string]any{"functionCallingConfig": map[string]any{"mode": "AUTO"}}
	case "required":
		return map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY"}}
	case "none":
		return map[string]any{"functionCallingConfig": map[string]any{"mode": "NONE"}}
	}
	if c, ok := choice.(map[string]any); ok && c["type"] == "function" {
		if fn, ok := c["function"].(map[string]any); ok {
			if name, ok := fn["name"]; ok {
				return map[string]any{
					"functionCallingConfig": map[string]any{
						"mode":                 "ANY",
						"allowedFunctionNames": []any{name},
					},
				}
			}
		}
	}
	return choice
}

// buildGeminiParams shapes params for Gemini's generateContent API: it has no
// "messages" field at all, only "contents" (role "model" instead of
// "assistant", each turn's text wrapped in a "parts" array), and rejects
// unrecognized top-level fields — so "temperature"/"max_tokens", which every
// other provider accepts at the top level, must be nested under
// "generationConfig" instead. extra is consumed in full here (rather than by
// a caller-side merge loop) specifically so temperature/max_tokens never also
// end up re-added as invalid top-level keys.
func buildGeminiParams(messages []Message, extra map[string]any) map[string]any {
	contents := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		role := "user"
		if m.Role == "assistant" {
			role = "model"
		}
		contents = append(contents, map[string]any{
			"role":  role,
			"parts": []map[string]any{{"text": m.Content}},
		})
	}

	params := map[string]any{"contents": contents}
	generationConfig := map[string]any{}
	for k, v := range extra {
		switch k {
		case "temperature":
			generationConfig["temperature"] = v
		case "max_tokens":
			generationConfig["maxOutputTokens"] = v
		default:
			params[k] = v
		}
	}
	if len(generationConfig) > 0 {
		params["generationConfig"] = generationConfig
	}
	if tools, ok := params["tools"]; ok {
		params["tools"] = translateGeminiTools(tools)
	}
	if choice, ok := params["tool_choice"]; ok {
		delete(params, "tool_choice")
		params["toolConfig"] = translateGeminiToolChoice(choice)
	}
	return params
}

// stripUnsupportedSchemaFields recursively removes JSON Schema fields Gemini's
// API rejects (e.g. additionalProperties, strict).
func stripUnsupportedSchemaFields(schema any) any {
	switch v := schema.(type) {
	case map[string]any:
		cleaned := make(map[string]any, len(v))
		for k, val := range v {
			if k == "additionalProperties" || k == "strict" {
				continue
			}
			cleaned[k] = stripUnsupportedSchemaFields(val)
		}
		return cleaned
	case []any:
		cleaned := make([]any, len(v))
		for i, val := range v {
			cleaned[i] = stripUnsupportedSchemaFields(val)
		}
		return cleaned
	default:
		return schema
	}
}

// translateGeminiTools converts OpenAI-shaped function tools into Gemini's
// functionDeclarations shape. Native Gemini tool blocks (already containing
// "functionDeclarations") pass through unchanged, so callers who already
// speak Gemini's format directly aren't double-converted.
func translateGeminiTools(tools any) any {
	list, ok := tools.([]any)
	if !ok {
		return tools
	}

	var declarations []map[string]any
	passthrough := make([]any, 0, len(list))

	for _, tool := range list {
		t, ok := tool.(map[string]any)
		if !ok {
			passthrough = append(passthrough, tool)
			continue
		}
		if _, isNative := t["functionDeclarations"]; isNative {
			passthrough = append(passthrough, tool)
			continue
		}
		fn, ok := t["function"].(map[string]any)
		if t["type"] != "function" || !ok {
			passthrough = append(passthrough, tool)
			continue
		}
		declaration := map[string]any{"name": fn["name"]}
		if desc, ok := fn["description"]; ok {
			declaration["description"] = desc
		}
		if params, ok := fn["parameters"]; ok {
			declaration["parameters"] = stripUnsupportedSchemaFields(params)
		}
		declarations = append(declarations, declaration)
	}

	result := passthrough
	if len(declarations) > 0 {
		result = append(result, map[string]any{"functionDeclarations": declarations})
	}
	return result
}

// parseExecuteResponse decodes a gateway response body into ExecuteResponse or an error.
func parseExecuteResponse(statusCode int, body []byte) (*ExecuteResponse, error) {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, &GatewayError{
			Message:    fmt.Sprintf("invalid JSON response (status %d)", statusCode),
			StatusCode: statusCode,
		}
	}

	// Check for policy denial.
	if decision, _ := raw["decision"].(string); decision == "deny" {
		reason, _ := raw["reason"].(string)
		recordID, _ := raw["record_id"].(string)
		trace, _ := raw["trace"].(map[string]any)
		return nil, &PolicyDeniedError{
			GatewayError: GatewayError{
				Message:      fmt.Sprintf("policy denied: %s", reason),
				StatusCode:   statusCode,
				ResponseBody: raw,
			},
			Reason:   reason,
			Trace:    trace,
			RecordID: recordID,
		}
	}

	// Check for quota exceeded.
	if statusCode == http.StatusPaymentRequired || statusCode == http.StatusTooManyRequests {
		msg, _ := raw["message"].(string)
		if msg == "" {
			msg = fmt.Sprintf("quota exceeded (status %d)", statusCode)
		}
		upgradeURL, _ := raw["upgrade_url"].(string)
		retryAfter, _ := raw["retry_after"].(float64)
		code, _ := raw["code"].(string)
		return nil, &QuotaExceededError{
			GatewayError: GatewayError{
				Message:      msg,
				StatusCode:   statusCode,
				ResponseBody: raw,
			},
			UpgradeURL: upgradeURL,
			RetryAfter: int(retryAfter),
			Code:       code,
		}
	}

	// Check for gateway timeout.
	if statusCode == http.StatusGatewayTimeout {
		return nil, &GatewayTimeoutError{}
	}

	// Generic non-2xx error.
	if statusCode < 200 || statusCode >= 300 {
		msg, _ := raw["message"].(string)
		if msg == "" {
			msg = fmt.Sprintf("gateway error (status %d)", statusCode)
		}
		return nil, &GatewayError{
			Message:      msg,
			StatusCode:   statusCode,
			ResponseBody: raw,
		}
	}

	// The gateway's own HTTP status only reflects the gateway request itself —
	// a policy "allow" is still wrapped in a 200 even when the upstream
	// provider rejected the request (e.g. Anthropic 400s on a missing
	// max_tokens). That failure only shows up nested in result.status_code,
	// so it must be checked explicitly or it silently reads as success with
	// empty content and zero metering.
	var resultObj map[string]any
	if ro, ok := raw["result"].(map[string]any); ok {
		resultObj = ro
		if upstreamStatus, ok := resultObj["status_code"].(float64); ok && upstreamStatus >= 400 {
			bodyObj, _ := resultObj["body"].(map[string]any)
			return nil, &GatewayError{
				Message:      fmt.Sprintf("upstream provider returned %d: %s", int(upstreamStatus), extractErrorMessage(bodyObj)),
				StatusCode:   int(upstreamStatus),
				ResponseBody: bodyObj,
			}
		}
	}

	// Happy path: decode the response.
	resp := &ExecuteResponse{}

	resp.RecordID, _ = raw["record_id"].(string)
	resp.RecordHash, _ = raw["record_hash"].(string)
	resp.Provider, _ = raw["provider"].(string)

	// Gateway returns the provider body in result.body.
	if bodyObj, ok := resultObj["body"].(map[string]any); ok {
		resp.ProviderResponse = bodyObj
		resp.Model, _ = bodyObj["model"].(string)
	}

	resp.Content = extractContent(raw)
	resp.ToolCalls = extractToolCalls(raw)

	if mRaw, ok := raw["metering"]; ok {
		mBytes, err := json.Marshal(mRaw)
		if err == nil {
			_ = json.Unmarshal(mBytes, &resp.Metering)
		}
	}

	return resp, nil
}

// extractContent pulls the assistant text from a gateway response map.
// The gateway places the provider body in result.body; falls back to a
// legacy top-level provider_response field for compatibility.
func extractContent(raw map[string]any) string {
	// Top-level "content" shortcut (gateway may pre-extract in some modes).
	if c, ok := raw["content"].(string); ok && c != "" {
		return c
	}

	// Standard gateway shape: result.body
	var body map[string]any
	if resultObj, ok := raw["result"].(map[string]any); ok {
		body, _ = resultObj["body"].(map[string]any)
	}
	// Legacy fallback: top-level provider_response
	if body == nil {
		body, _ = raw["provider_response"].(map[string]any)
	}
	if body == nil {
		return ""
	}

	// Anthropic: content[] is an array of blocks (text, tool_use, thinking, ...);
	// concatenate every text block rather than reading only the first, since a
	// single response can carry multiple text blocks (e.g. interleaved thinking).
	if contents, ok := body["content"].([]any); ok && len(contents) > 0 {
		var text strings.Builder
		found := false
		for _, c := range contents {
			block, ok := c.(map[string]any)
			if !ok || block["type"] != "text" {
				continue
			}
			if t, ok := block["text"].(string); ok {
				text.WriteString(t)
				found = true
			}
		}
		if found {
			return text.String()
		}
	}

	// Gemini: candidates[0].content.parts[].text, concatenated.
	if candidates, ok := body["candidates"].([]any); ok && len(candidates) > 0 {
		if candidate, ok := candidates[0].(map[string]any); ok {
			if content, ok := candidate["content"].(map[string]any); ok {
				if parts, ok := content["parts"].([]any); ok {
					var text strings.Builder
					for _, p := range parts {
						if part, ok := p.(map[string]any); ok {
							if t, ok := part["text"].(string); ok {
								text.WriteString(t)
							}
						}
					}
					return text.String()
				}
			}
		}
	}

	// Cohere: message.content[] is an array of blocks (like Anthropic), not
	// a plain string like OpenAI, and there is no top-level "choices" array
	// at all. Fixture-verified against mvgc's own captured response
	// (internal/connectors/cohere/testdata/chat_plain.json); the connector
	// is pure passthrough, so this is exactly what callers receive.
	if message, ok := body["message"].(map[string]any); ok {
		if contents, ok := message["content"].([]any); ok && len(contents) > 0 {
			var text strings.Builder
			for _, c := range contents {
				if block, ok := c.(map[string]any); ok && block["type"] == "text" {
					if t, ok := block["text"].(string); ok {
						text.WriteString(t)
					}
				}
			}
			return text.String()
		}
	}

	// OpenAI: choices[0].message.content
	if choices, ok := body["choices"].([]any); ok && len(choices) > 0 {
		if choice, ok := choices[0].(map[string]any); ok {
			if msg, ok := choice["message"].(map[string]any); ok {
				return extractDeltaContentText(msg["content"])
			}
		}
	}

	return ""
}

// extractToolCalls pulls normalized tool/function calls out of a gateway
// response map. Mirrors extractContent's shape-detection and fallback path.
func extractToolCalls(raw map[string]any) []ToolCall {
	var body map[string]any
	if resultObj, ok := raw["result"].(map[string]any); ok {
		body, _ = resultObj["body"].(map[string]any)
	}
	if body == nil {
		body, _ = raw["provider_response"].(map[string]any)
	}
	if body == nil {
		return nil
	}

	// Anthropic: content[] blocks with type "tool_use".
	if contents, ok := body["content"].([]any); ok && len(contents) > 0 {
		var calls []ToolCall
		for _, c := range contents {
			block, ok := c.(map[string]any)
			if !ok || block["type"] != "tool_use" {
				continue
			}
			id, _ := block["id"].(string)
			name, _ := block["name"].(string)
			argsBytes, _ := json.Marshal(block["input"])
			calls = append(calls, ToolCall{ID: id, Name: name, Arguments: string(argsBytes)})
		}
		if calls != nil {
			return calls
		}
	}

	// Gemini: candidates[0].content.parts[] with a "functionCall" key.
	if candidates, ok := body["candidates"].([]any); ok && len(candidates) > 0 {
		if candidate, ok := candidates[0].(map[string]any); ok {
			if content, ok := candidate["content"].(map[string]any); ok {
				if parts, ok := content["parts"].([]any); ok {
					var calls []ToolCall
					for _, p := range parts {
						part, ok := p.(map[string]any)
						if !ok {
							continue
						}
						fc, ok := part["functionCall"].(map[string]any)
						if !ok {
							continue
						}
						id, _ := fc["id"].(string)
						if id == "" {
							id = "call_" + strings.ReplaceAll(uuid.New().String(), "-", "")
						}
						name, _ := fc["name"].(string)
						argsBytes, _ := json.Marshal(fc["args"])
						calls = append(calls, ToolCall{ID: id, Name: name, Arguments: string(argsBytes)})
					}
					return calls
				}
			}
		}
	}

	// Cohere: message.tool_calls[], same per-item shape as OpenAI
	// ({id, type:"function", function:{name,arguments}}) but living at the
	// top-level "message" rather than "choices[0].message". NOT fixture-
	// verified (no live Cohere credential was available to capture a real
	// tool-calling response) — based on Cohere's documented v2 API. See
	// axemere-sdks#11 Group C.
	if message, ok := body["message"].(map[string]any); ok {
		if rawCalls, ok := message["tool_calls"].([]any); ok {
			var calls []ToolCall
			for _, rc := range rawCalls {
				c, ok := rc.(map[string]any)
				if !ok {
					continue
				}
				id, _ := c["id"].(string)
				var name, arguments string
				if fn, ok := c["function"].(map[string]any); ok {
					name, _ = fn["name"].(string)
					arguments, _ = fn["arguments"].(string)
				}
				calls = append(calls, ToolCall{ID: id, Name: name, Arguments: arguments})
			}
			return calls
		}
	}

	// OpenAI: choices[0].message.tool_calls
	if choices, ok := body["choices"].([]any); ok && len(choices) > 0 {
		if choice, ok := choices[0].(map[string]any); ok {
			if msg, ok := choice["message"].(map[string]any); ok {
				if rawCalls, ok := msg["tool_calls"].([]any); ok {
					var calls []ToolCall
					for _, rc := range rawCalls {
						c, ok := rc.(map[string]any)
						if !ok {
							continue
						}
						id, _ := c["id"].(string)
						var name, arguments string
						if fn, ok := c["function"].(map[string]any); ok {
							name, _ = fn["name"].(string)
							arguments, _ = fn["arguments"].(string)
						}
						calls = append(calls, ToolCall{ID: id, Name: name, Arguments: arguments})
					}
					return calls
				}
			}
		}
	}

	return nil
}

// extractErrorMessage pulls a human-readable message out of a provider error
// body shaped like {"error": {"message": "..."}} (OpenAI/Anthropic) or
// {"error": "..."}. Falls back to the raw body when neither shape matches.
// extractDeltaContentText extracts plain text from an OpenAI-format
// content/delta.content value, which is usually a string but can be a list
// of typed blocks for reasoning models (e.g. mistral-large-latest sends
// {"type": "thinking", ...} alongside {"type": "text", ...}). Returns "" for
// anything else rather than a lossy conversion, so callers never get
// garbage where a string is promised.
func extractDeltaContentText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	blocks, ok := content.([]any)
	if !ok {
		return ""
	}
	var text strings.Builder
	for _, b := range blocks {
		block, ok := b.(map[string]any)
		if !ok || block["type"] != "text" {
			continue
		}
		if t, ok := block["text"].(string); ok {
			text.WriteString(t)
		}
	}
	return text.String()
}

func extractErrorMessage(body map[string]any) string {
	if body == nil {
		return ""
	}
	switch e := body["error"].(type) {
	case map[string]any:
		if msg, ok := e["message"].(string); ok {
			return msg
		}
		return fmt.Sprintf("%v", e)
	case string:
		return e
	}
	return fmt.Sprintf("%v", body)
}

// readSSE reads Server-Sent Events from r and sends StreamChunk values to ch.
// It is run in a goroutine; ch is closed by the caller after this returns.
// labelsDropped was parsed from the initial response headers (it is not a
// per-event field) and is attached to every final chunk this function sends.
func readSSE(ctx context.Context, r io.Reader, ch chan<- StreamChunk, labelsDropped *LabelsDropped) {
	scanner := bufio.NewScanner(r)
	// Raise the per-line cap to 1MB; SSE data lines (full JSON events) can exceed
	// the default 64KB bufio.Scanner limit and would otherwise abort the stream.
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var recordID string
	var metering *Metering

	send := func(chunk StreamChunk) bool {
		select {
		case <-ctx.Done():
			return false
		case ch <- chunk:
			return true
		}
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			send(StreamChunk{Err: ctx.Err()})
			return
		}

		line := scanner.Text()

		// Skip comment lines and empty lines.
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}

		if !strings.HasPrefix(line, "data: ") {
			continue
		}

		data := strings.TrimPrefix(line, "data: ")

		if data == "[DONE]" {
			send(StreamChunk{IsFinal: true, RecordID: recordID, Metering: metering, LabelsDropped: labelsDropped})
			return
		}

		var event map[string]any
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			continue
		}

		// Metering event: capture and do NOT forward as a content chunk.
		if evType, _ := event["type"].(string); evType == "mvgc_metering" {
			if rid, ok := event["record_id"].(string); ok {
				recordID = rid
			}
			if mRaw, ok := event["metering"]; ok {
				mBytes, err := json.Marshal(mRaw)
				if err == nil {
					m := &Metering{}
					if err := json.Unmarshal(mBytes, m); err == nil {
						metering = m
					}
				}
			}
			continue
		}

		// Standard OpenAI-style delta.
		if choices, ok := event["choices"].([]any); ok && len(choices) > 0 {
			choice, _ := choices[0].(map[string]any)
			delta, _ := choice["delta"].(map[string]any)
			content := extractDeltaContentText(delta["content"])
			finishReason, _ := choice["finish_reason"].(string)

			if content != "" {
				if !send(StreamChunk{Content: content}) {
					return
				}
			}

			if finishReason != "" && finishReason != "null" {
				send(StreamChunk{IsFinal: true, RecordID: recordID, Metering: metering, LabelsDropped: labelsDropped})
				return
			}
			continue
		}

		// Anthropic-style content_block_delta.
		if evType, _ := event["type"].(string); evType == "content_block_delta" {
			if delta, ok := event["delta"].(map[string]any); ok {
				if text, ok := delta["text"].(string); ok && text != "" {
					if !send(StreamChunk{Content: text}) {
						return
					}
				}
			}
			continue
		}

		// Anthropic message_stop signals end of stream.
		if evType, _ := event["type"].(string); evType == "message_stop" {
			send(StreamChunk{IsFinal: true, RecordID: recordID, Metering: metering, LabelsDropped: labelsDropped})
			return
		}
	}

	if err := scanner.Err(); err != nil {
		send(StreamChunk{Err: err})
		return
	}

	// Reached EOF without [DONE]; send final chunk anyway.
	send(StreamChunk{IsFinal: true, RecordID: recordID, Metering: metering, LabelsDropped: labelsDropped})
}

// logLabelsDropped emits a warning via the standard slog default logger when
// the gateway reports dropped labels, so a caller who never reads
// ExecuteResponse.LabelsDropped / StreamChunk.LabelsDropped still sees it
// surfaced somewhere. Uses slog rather than adding a logging dependency; a
// caller that wants this silenced can configure slog's default handler/level.
func logLabelsDropped(d *LabelsDropped) {
	if d == nil {
		return
	}
	slog.Warn("axemere gateway dropped attribution labels",
		"count", d.Count,
		"reasons", d.Reasons,
		"keys", d.Keys,
	)
}

// parseLabelsDroppedHeader parses the X-MVGC-Labels-Dropped response header,
// formatted as "<count>; reasons=<csv>; keys=<csv>" (keys only — label values
// are never included). Returns nil when raw is empty (nothing was dropped).
//
// Parsing is lenient: an unparseable count defaults to 0 rather than
// discarding the whole header, since the gateway is the sole producer of
// this format and a strict parser would only turn a minor server-side
// formatting change into a client-side crash.
func parseLabelsDroppedHeader(raw string) *LabelsDropped {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}

	d := &LabelsDropped{}
	for i, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if i == 0 {
			d.Count, _ = strconv.Atoi(part)
			continue
		}
		key, value, found := strings.Cut(part, "=")
		if !found {
			continue
		}
		switch strings.TrimSpace(key) {
		case "reasons":
			d.Reasons = splitTrimmedCSV(value)
		case "keys":
			d.Keys = splitTrimmedCSV(value)
		}
	}
	return d
}

// splitTrimmedCSV splits a comma-separated header value into trimmed,
// non-empty parts.
func splitTrimmedCSV(value string) []string {
	var result []string
	for part := range strings.SplitSeq(value, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			result = append(result, part)
		}
	}
	return result
}

// isTimeoutErr reports whether err is a deadline exceeded / timeout error.
// It relies on the error chain (errors.Is / errors.As) rather than string
// matching, so it correctly identifies context deadlines and net.Error timeouts.
func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return false
}
