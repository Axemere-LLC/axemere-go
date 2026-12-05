package gateway_test

// Live integration tests — require real gateway credentials.
//
// These tests run against the managed Axemere AI Gateway and are skipped
// automatically when AXEMERE_GATEWAY_TOKEN is not set. To run them:
//
//	source tests/.env
//	go test github.com/Axemere-LLC/axemere-go/gateway -run Live -v
//
// The gateway URL defaults to https://us.gw.axemere.ai unless
// AXEMERE_GATEWAY_URL is set.

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Axemere-LLC/axemere-go/gateway"
)

const liveProvider = "anthropic"
const liveModel = "claude-haiku-4-5-20251001"

func liveGatewayURL() string {
	if u := os.Getenv("AXEMERE_GATEWAY_URL"); u != "" {
		return u
	}
	return "https://us.gw.axemere.ai"
}

func makeLiveClient(t *testing.T, token string) *gateway.Client {
	t.Helper()
	cfg, err := gateway.NewConfig(
		gateway.WithGatewayURL(liveGatewayURL()),
		gateway.WithGatewayToken(token),
	)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	c, err := gateway.NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

func skipIfNoToken(t *testing.T) string {
	t.Helper()
	token := os.Getenv("AXEMERE_GATEWAY_TOKEN")
	if token == "" {
		t.Skip("AXEMERE_GATEWAY_TOKEN not set — skipping live gateway test")
	}
	return token
}

// TestLive_BasicCompletion verifies a minimal completion returns non-empty content.
func TestLive_BasicCompletion(t *testing.T) {
	token := skipIfNoToken(t)
	c := makeLiveClient(t, token)

	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Provider: liveProvider,
		Model:    liveModel,
		Messages: []gateway.Message{
			{Role: "user", Content: "Reply with the single word: pong"},
		},
		Params: map[string]any{"max_tokens": 10},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Content == "" {
		t.Error("expected non-empty content from live gateway")
	}
	if resp.RecordID == "" {
		t.Error("expected non-empty record_id from live gateway")
	}
	if resp.Metering.TokensOut == 0 {
		t.Error("expected tokens_out > 0")
	}
}

// TestLive_BasicCompletion_AcrossProviders exercises providers beyond
// Anthropic — the request/response shaping fixed in axemere-sdks#14 (Gemini's
// "contents" shape) and axemere-sdks#12 (Gemini content extraction) only
// matter once something actually calls Gemini live; Anthropic alone doesn't
// catch provider-specific shaping bugs since it was already correct.
func TestLive_BasicCompletion_AcrossProviders(t *testing.T) {
	token := skipIfNoToken(t)

	tests := []struct {
		provider   string
		model      string
		maxTokens  int
		targetHost string
	}{
		{"openai", "gpt-4o-mini", 10, ""},
		// gemini-3.8-flash spends part of its token budget on invisible
		// "thinking" tokens before producing visible output; 10 is consumed
		// entirely by thinking, leaving nothing for the actual reply.
		{"gemini", "gemini-3.8-flash", 200, ""},
		{"cohere", "command-a-03-2025", 10, ""},
		// azure_openai has no static host and no gateway-side path rewriting
		// (internal/connectors/azure_openai/connector.go just concatenates
		// host+TargetPath verbatim) — this is the one case that exercises
		// PROVIDER_ROUTES' Azure-specific deployment path, not just a bare
		// model name in a generic path.
		{"azure_openai", "gpt-4o", 10, "mvgc-provider-testing.openai.azure.com"},
	}

	for _, tc := range tests {
		t.Run(tc.provider, func(t *testing.T) {
			c := makeLiveClient(t, token)
			resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
				Provider:   tc.provider,
				Model:      tc.model,
				TargetHost: tc.targetHost,
				Messages: []gateway.Message{
					{Role: "user", Content: "Reply with the single word: pong"},
				},
				Params: map[string]any{"max_tokens": tc.maxTokens},
			})
			if err != nil {
				// This gateway test account only has a BYOK/OAuth credential
				// configured for Anthropic; providers it has no credential
				// for fail policy evaluation before the request ever reaches
				// the upstream provider. That's an account-configuration gap,
				// not a code regression, so skip rather than fail — any real
				// request/response shaping bug would surface as a different
				// error (an upstream 4xx) once a credential is configured.
				var policyErr *gateway.PolicyDeniedError
				if errors.As(err, &policyErr) && strings.Contains(policyErr.Reason, "credential") {
					t.Skipf("no %s credential configured on this gateway test account: %v", tc.provider, err)
				}
				t.Fatalf("Execute: %v", err)
			}
			if resp.Content == "" {
				t.Error("expected non-empty content from live gateway")
			}
			if resp.RecordID == "" {
				t.Error("expected non-empty record_id from live gateway")
			}
		})
	}
}

// TestLive_Streaming verifies streaming delivers content chunks and a final chunk with metering.
func TestLive_Streaming(t *testing.T) {
	token := skipIfNoToken(t)
	c := makeLiveClient(t, token)

	ch, err := c.Stream(context.Background(), gateway.ExecuteRequest{
		Provider: liveProvider,
		Model:    liveModel,
		Messages: []gateway.Message{
			{Role: "user", Content: "Count to three: 1, 2, 3."},
		},
		Params: map[string]any{"max_tokens": 20},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	var sb strings.Builder
	var finalChunk *gateway.StreamChunk

	for chunk := range ch {
		if chunk.Err != nil {
			t.Fatalf("stream error: %v", chunk.Err)
		}
		if chunk.IsFinal {
			c := chunk
			finalChunk = &c
		} else {
			sb.WriteString(chunk.Content)
		}
	}

	if sb.Len() == 0 {
		t.Error("expected non-empty assembled content from stream")
	}
	if finalChunk == nil {
		t.Fatal("expected a final chunk marking end of stream")
	}
	if finalChunk.Metering == nil {
		t.Error("expected metering data on final streaming chunk")
	}
}

// TestLive_BedrockVertex_ToolCalls exercises bedrock/vertex through Execute()
// itself, both plain and with a real tool definition — these previously
// failed on every request, tools or not, due to mvgc#633 (neither connector
// built its upstream request from action.Params at all). Fixed and
// independently re-verified live; this pins the fix against a regression.
func TestLive_BedrockVertex_ToolCalls(t *testing.T) {
	token := skipIfNoToken(t)

	tools := []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "get_weather",
				"description": "Get the current weather for a location",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"location": map[string]any{"type": "string", "description": "City name"},
					},
					"required": []any{"location"},
				},
			},
		},
	}

	tests := []struct {
		provider       string
		model          string
		plainMaxTokens int
	}{
		{"bedrock", "us.anthropic.claude-haiku-4-5-20251001-v1:0", 10},
		// gemini-3.8-flash spends part of its token budget on invisible
		// "thinking" tokens before producing visible output; 10 is consumed
		// entirely by thinking, leaving nothing for the actual reply.
		{"vertex", "gemini-3.8-flash", 200},
	}

	for _, tc := range tests {
		t.Run(tc.provider+"/plain", func(t *testing.T) {
			c := makeLiveClient(t, token)
			resp := executeOrSkipMissingCredential(t, c, tc.provider, gateway.ExecuteRequest{
				Provider: tc.provider,
				Model:    tc.model,
				Messages: []gateway.Message{{Role: "user", Content: "Reply with the single word: pong"}},
				Params:   map[string]any{"max_tokens": tc.plainMaxTokens},
			})
			if resp.Content == "" {
				t.Error("expected non-empty content from live gateway")
			}
		})

		t.Run(tc.provider+"/tools", func(t *testing.T) {
			c := makeLiveClient(t, token)
			resp := executeOrSkipMissingCredential(t, c, tc.provider, gateway.ExecuteRequest{
				Provider: tc.provider,
				Model:    tc.model,
				Messages: []gateway.Message{{Role: "user", Content: "What is the weather in Boston?"}},
				Params:   map[string]any{"max_tokens": 200, "tools": tools},
			})
			if len(resp.ToolCalls) != 1 {
				t.Fatalf("want 1 tool call, got %d: %+v", len(resp.ToolCalls), resp.ToolCalls)
			}
			if resp.ToolCalls[0].Name != "get_weather" {
				t.Errorf("want tool name get_weather, got %q", resp.ToolCalls[0].Name)
			}
		})
	}
}

// TestLive_Cohere_ToolCalls pins a fix: Cohere's explicit-mode connector used
// to drop every param besides model/messages/max_tokens, so tools/tool_choice
// never reached Cohere at all (mvgc#624). Fixed server-side and independently
// re-verified live against Execute() (not proxy mode, which mvgc's own fix
// verification used).
func TestLive_Cohere_ToolCalls(t *testing.T) {
	token := skipIfNoToken(t)
	c := makeLiveClient(t, token)

	resp := executeOrSkipMissingCredential(t, c, "cohere", gateway.ExecuteRequest{
		Provider: "cohere",
		Model:    "command-a-03-2025",
		Messages: []gateway.Message{{Role: "user", Content: "What is the weather in Boston? You MUST call the get_weather function."}},
		Params: map[string]any{
			"max_tokens": 200,
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":        "get_weather",
						"description": "Get the current weather for a location",
						"parameters": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"location": map[string]any{"type": "string", "description": "City name"},
							},
							"required": []any{"location"},
						},
					},
				},
			},
			"tool_choice": "required",
		},
	})
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("want 1 tool call, got %d: %+v", len(resp.ToolCalls), resp.ToolCalls)
	}
	if resp.ToolCalls[0].Name != "get_weather" {
		t.Errorf("want tool name get_weather, got %q", resp.ToolCalls[0].Name)
	}
}

// TestLive_Anthropic_ToolDefinitionTranslation pins the fix for a real bug:
// Anthropic's API rejects OpenAI-shaped tools outright with a 400 ("Input
// tag 'function' ... does not match any of the expected tags"). An
// OpenAI-shaped tool definition and a tool_choice="required" both get
// translated into Anthropic's native shape, and the model actually calls
// the tool.
func TestLive_Anthropic_ToolDefinitionTranslation(t *testing.T) {
	token := skipIfNoToken(t)
	c := makeLiveClient(t, token)

	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Provider: liveProvider,
		Model:    liveModel,
		Messages: []gateway.Message{{Role: "user", Content: "What is the weather in Boston?"}},
		Params: map[string]any{
			"max_tokens": 200,
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":        "get_weather",
						"description": "Get the current weather for a location",
						"parameters": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"location": map[string]any{"type": "string", "description": "City name"},
							},
							"required": []any{"location"},
						},
					},
				},
			},
			"tool_choice": "required",
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("want 1 tool call, got %d: %+v", len(resp.ToolCalls), resp.ToolCalls)
	}
	if resp.ToolCalls[0].Name != "get_weather" {
		t.Errorf("want tool name get_weather, got %q", resp.ToolCalls[0].Name)
	}
}

// TestLive_Gemini_ToolChoiceTranslation pins the fix for a real bug: Gemini's
// real API rejects a top-level tool_choice field outright with a 400
// ("Unknown name \"tool_choice\": Cannot find field."). tool_choice="none"
// is moved into toolConfig.functionCallingConfig and genuinely suppresses
// tool use (unlike Anthropic's tool_choice="none", which doesn't).
func TestLive_Gemini_ToolChoiceTranslation(t *testing.T) {
	token := skipIfNoToken(t)
	c := makeLiveClient(t, token)

	weatherTool := map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        "get_weather",
			"description": "Get the current weather for a location",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"location": map[string]any{"type": "string", "description": "City name"},
				},
				"required": []any{"location"},
			},
		},
	}

	t.Run("none suppresses tool use", func(t *testing.T) {
		resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
			Provider: "gemini",
			Model:    "gemini-3.8-flash",
			Messages: []gateway.Message{{Role: "user", Content: "What is the weather in Boston?"}},
			Params: map[string]any{
				"max_tokens":  200,
				"tools":       []any{weatherTool},
				"tool_choice": "none",
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if len(resp.ToolCalls) != 0 {
			t.Errorf("want no tool calls with tool_choice=none, got %+v", resp.ToolCalls)
		}
		if resp.Content == "" {
			t.Error("want non-empty text content when tool use is suppressed")
		}
	})

	t.Run("required forces tool use", func(t *testing.T) {
		resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
			Provider: "gemini",
			Model:    "gemini-3.8-flash",
			Messages: []gateway.Message{{Role: "user", Content: "What is the weather in Boston?"}},
			Params: map[string]any{
				"max_tokens":  200,
				"tools":       []any{weatherTool},
				"tool_choice": "required",
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if len(resp.ToolCalls) != 1 {
			t.Fatalf("want 1 tool call, got %d: %+v", len(resp.ToolCalls), resp.ToolCalls)
		}
	})
}

// executeOrSkipMissingCredential runs Execute, skipping the test outright
// when the failure is a missing-credential policy denial on this specific
// gateway test account (an account-configuration gap, not a regression), and
// failing it for any other error. Never returns nil — t.Skipf/t.Fatalf both
// halt the calling goroutine, so callers don't need to check for one.
func executeOrSkipMissingCredential(t *testing.T, c *gateway.Client, provider string, req gateway.ExecuteRequest) *gateway.ExecuteResponse {
	t.Helper()
	resp, err := c.Execute(context.Background(), req)
	if err != nil {
		var policyErr *gateway.PolicyDeniedError
		if errors.As(err, &policyErr) && strings.Contains(policyErr.Reason, "credential") {
			t.Skipf("no %s credential configured on this gateway test account: %v", provider, err)
		}
		t.Fatalf("Execute: %v", err)
	}
	return resp
}

// TestLive_BadToken verifies that an invalid token causes a GatewayError.
func TestLive_BadToken(t *testing.T) {
	skipIfNoToken(t)
	c := makeLiveClient(t, "axm_k_invalid_token_for_testing")

	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Provider: liveProvider,
		Model:    liveModel,
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Params:   map[string]any{"max_tokens": 5},
	})
	if err == nil {
		t.Fatal("expected error for invalid token, got nil")
	}
	var gErr *gateway.GatewayError
	if !errors.As(err, &gErr) {
		t.Errorf("expected *GatewayError, got %T: %v", err, err)
	}
}
