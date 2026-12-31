package gateway_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Axemere-LLC/axemere-go/v2/gateway"
)

// makeClient creates a Client pointed at the given server URL.
func makeClient(t *testing.T, serverURL string, opts ...gateway.Option) *gateway.Client {
	t.Helper()
	allOpts := append([]gateway.Option{
		gateway.WithGatewayURL(serverURL),
		gateway.WithGatewayToken("tok_test"),
	}, opts...)
	cfg, err := gateway.NewConfig(allOpts...)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	c, err := gateway.NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

func TestExecute_MissingProvider(t *testing.T) {
	cfg, _ := gateway.NewConfig(gateway.WithGatewayURL("http://localhost"))
	c, _ := gateway.NewClient(cfg)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Model:    "gpt-4o",
		// Provider intentionally omitted
	})
	if err == nil {
		t.Fatal("expected error for missing provider, got nil")
	}
	var gErr *gateway.GatewayError
	if !errors.As(err, &gErr) {
		t.Errorf("want *GatewayError, got %T: %v", err, err)
	}
}

func TestExecute_MissingModel(t *testing.T) {
	cfg, _ := gateway.NewConfig(gateway.WithGatewayURL("http://localhost"))
	c, _ := gateway.NewClient(cfg)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "openai",
		// Model intentionally omitted
	})
	if err == nil {
		t.Fatal("expected error for missing model, got nil")
	}
	var gErr *gateway.GatewayError
	if !errors.As(err, &gErr) {
		t.Errorf("want *GatewayError, got %T: %v", err, err)
	}
}

func TestExecute_UnknownProvider(t *testing.T) {
	cfg, _ := gateway.NewConfig(gateway.WithGatewayURL("http://localhost"))
	c, _ := gateway.NewClient(cfg)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "does-not-exist",
		Model:    "some-model",
	})
	if err == nil {
		t.Fatal("expected error for unknown provider, got nil")
	}
	var gErr *gateway.GatewayError
	if !errors.As(err, &gErr) {
		t.Errorf("want *GatewayError, got %T: %v", err, err)
	}
}

func TestExecute_Success_OpenAIStyle(t *testing.T) {
	response := map[string]any{
		"record_id":   "rec_123",
		"record_hash": "sha256:abc",
		"provider":    "openai",
		"model":       "gpt-4o",
		"provider_response": map[string]any{
			"choices": []any{
				map[string]any{
					"message": map[string]any{
						"role":    "assistant",
						"content": "Hello from OpenAI",
					},
				},
			},
		},
		"metering": map[string]any{
			"cost_usd":   "0.001",
			"tokens_in":  10,
			"tokens_out": 20,
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/actions:execute" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok_test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "openai",
		Model:    "gpt-4o",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Content != "Hello from OpenAI" {
		t.Errorf("want content %q, got %q", "Hello from OpenAI", resp.Content)
	}
	if resp.RecordID != "rec_123" {
		t.Errorf("want RecordID rec_123, got %q", resp.RecordID)
	}
	if resp.Metering.TokensIn != 10 {
		t.Errorf("want TokensIn=10, got %d", resp.Metering.TokensIn)
	}
	if resp.Metering.TokensOut != 20 {
		t.Errorf("want TokensOut=20, got %d", resp.Metering.TokensOut)
	}
}

func TestExecute_OpenAIFormat_ListContent_ExtractsTextSkipsThinking(t *testing.T) {
	// axemere-sdks#56: reasoning models (e.g. mistral-large-latest) send
	// message.content as a list of typed blocks instead of a plain string.
	response := map[string]any{
		"record_id": "rec_mistral_1",
		"provider":  "mistral",
		"model":     "mistral-large-latest",
		"provider_response": map[string]any{
			"choices": []any{
				map[string]any{
					"message": map[string]any{
						"content": []any{
							map[string]any{
								"type":     "thinking",
								"thinking": []any{map[string]any{"type": "text", "text": "reasoning..."}},
							},
							map[string]any{"type": "text", "text": "Hello there!"},
						},
					},
				},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "mistral",
		Model:    "mistral-large-latest",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Content != "Hello there!" {
		t.Errorf("want content %q, got %q", "Hello there!", resp.Content)
	}
}

func TestExecute_LabelsDropped(t *testing.T) {
	tests := []struct {
		name       string
		header     string // empty means no header is set at all
		wantNil    bool
		wantCount  int
		wantReason []string
		wantKeys   []string
	}{
		{
			name:    "no header means nothing dropped",
			header:  "",
			wantNil: true,
		},
		{
			name:       "well-formed header",
			header:     "3; reasons=over_cap,invalid; keys=foo,bar,baz",
			wantCount:  3,
			wantReason: []string{"over_cap", "invalid"},
			wantKeys:   []string{"foo", "bar", "baz"},
		},
		{
			name:      "count only, no reasons or keys segments",
			header:    "5",
			wantCount: 5,
		},
		{
			name:       "unparseable count defaults to zero but reasons/keys still parse",
			header:     "notanumber; reasons=invalid; keys=foo",
			wantCount:  0,
			wantReason: []string{"invalid"},
			wantKeys:   []string{"foo"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.header != "" {
					w.Header().Set("X-MVGC-Labels-Dropped", tt.header)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"record_id": "rec_labels",
					"provider":  "openai",
					"model":     "gpt-4o",
				})
			}))
			defer srv.Close()

			c := makeClient(t, srv.URL)
			resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
				Messages: []gateway.Message{{Role: "user", Content: "hi"}},
				Provider: "openai",
				Model:    "gpt-4o",
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}

			if tt.wantNil {
				if resp.LabelsDropped != nil {
					t.Fatalf("want nil LabelsDropped, got %+v", resp.LabelsDropped)
				}
				return
			}

			if resp.LabelsDropped == nil {
				t.Fatal("want non-nil LabelsDropped, got nil")
			}
			if resp.LabelsDropped.Count != tt.wantCount {
				t.Errorf("want Count=%d, got %d", tt.wantCount, resp.LabelsDropped.Count)
			}
			if !slices.Equal(resp.LabelsDropped.Reasons, tt.wantReason) {
				t.Errorf("want Reasons=%v, got %v", tt.wantReason, resp.LabelsDropped.Reasons)
			}
			if !slices.Equal(resp.LabelsDropped.Keys, tt.wantKeys) {
				t.Errorf("want Keys=%v, got %v", tt.wantKeys, resp.LabelsDropped.Keys)
			}
		})
	}
}

func TestExecute_Success_AnthropicStyle(t *testing.T) {
	response := map[string]any{
		"record_id": "rec_ant_1",
		"provider":  "anthropic",
		"model":     "claude-3-opus-20240229",
		"provider_response": map[string]any{
			"content": []any{
				map[string]any{"type": "text", "text": "Hello from Anthropic"},
			},
		},
		"metering": map[string]any{
			"cost_usd": "0.002",
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "anthropic",
		Model:    "claude-3-opus-20240229",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Content != "Hello from Anthropic" {
		t.Errorf("want content %q, got %q", "Hello from Anthropic", resp.Content)
	}
}

func TestExecute_Anthropic_DefaultsMaxTokensAndSeparatesSystem(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		response := map[string]any{
			"record_id": "rec_ant_sys",
			"provider":  "anthropic",
			"model":     "claude-3-opus-20240229",
			"provider_response": map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "hi"}},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{
			{Role: "system", Content: "be terse"},
			{Role: "user", Content: "hi"},
		},
		Provider: "anthropic",
		Model:    "claude-3-opus-20240229",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	action, ok := captured["action"].(map[string]any)
	if !ok {
		t.Fatalf("action missing or wrong shape: %v", captured["action"])
	}
	params, ok := action["params"].(map[string]any)
	if !ok {
		t.Fatalf("params missing or wrong shape: %v", action["params"])
	}

	if params["max_tokens"] == nil {
		t.Error("want a default max_tokens for anthropic, got nil")
	}
	if params["system"] != "be terse" {
		t.Errorf("want system %q lifted out of messages, got %v", "be terse", params["system"])
	}
	msgs, ok := params["messages"].([]any)
	if !ok {
		t.Fatalf("messages missing or wrong shape: %v", params["messages"])
	}
	if len(msgs) != 1 {
		t.Fatalf("want 1 message after extracting system, got %d: %v", len(msgs), msgs)
	}
	if msg, ok := msgs[0].(map[string]any); !ok || msg["role"] != "user" {
		t.Errorf("want remaining message to have role=user, got %v", msgs[0])
	}
}

func TestExecute_Anthropic_CallerMaxTokensOverridesDefault(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		response := map[string]any{
			"record_id": "rec_ant_override",
			"provider":  "anthropic",
			"provider_response": map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "hi"}},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "anthropic",
		Model:    "claude-3-opus-20240229",
		Params:   map[string]any{"max_tokens": 2048},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	action := captured["action"].(map[string]any)
	params := action["params"].(map[string]any)
	if params["max_tokens"] != float64(2048) {
		t.Errorf("want caller-supplied max_tokens=2048 to win, got %v", params["max_tokens"])
	}
}

func TestExecute_Gemini_BuildsContentsShape(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		response := map[string]any{
			"record_id": "rec_gem_1",
			"provider_response": map[string]any{
				"candidates": []any{
					map[string]any{"content": map[string]any{"parts": []any{
						map[string]any{"text": "hi from gemini"},
					}}},
				},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "hi there"},
		},
		Provider: "gemini",
		Model:    "gemini-1.5-pro",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	action := captured["action"].(map[string]any)
	params := action["params"].(map[string]any)

	if _, hasMessages := params["messages"]; hasMessages {
		t.Error("gemini params must not contain a \"messages\" key — the API has no such field")
	}
	contents, ok := params["contents"].([]any)
	if !ok || len(contents) != 2 {
		t.Fatalf("want contents array of len 2, got %v", params["contents"])
	}
	first := contents[0].(map[string]any)
	if first["role"] != "user" {
		t.Errorf("want first content role=user, got %v", first["role"])
	}
	firstParts := first["parts"].([]any)[0].(map[string]any)
	if firstParts["text"] != "hello" {
		t.Errorf("want first part text=hello, got %v", firstParts["text"])
	}
	second := contents[1].(map[string]any)
	if second["role"] != "model" {
		t.Errorf("want assistant role mapped to \"model\", got %v", second["role"])
	}

	if resp.Content != "hi from gemini" {
		t.Errorf("want content %q, got %q", "hi from gemini", resp.Content)
	}
}

func TestExecute_Gemini_FoldsTemperatureAndMaxTokensIntoGenerationConfig(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"record_id": "rec_gem_2"})
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "gemini",
		Model:    "gemini-1.5-pro",
		Params: map[string]any{
			"temperature": 0.7,
			"max_tokens":  500,
			"topP":        0.9,
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	action := captured["action"].(map[string]any)
	params := action["params"].(map[string]any)

	if _, hasTemp := params["temperature"]; hasTemp {
		t.Error("temperature must not be a top-level gemini param — Gemini's API rejects unknown top-level fields")
	}
	if _, hasMaxTokens := params["max_tokens"]; hasMaxTokens {
		t.Error("max_tokens must not be a top-level gemini param")
	}

	genConfig, ok := params["generationConfig"].(map[string]any)
	if !ok {
		t.Fatalf("want generationConfig map, got %v", params["generationConfig"])
	}
	if genConfig["temperature"] != 0.7 {
		t.Errorf("want generationConfig.temperature=0.7, got %v", genConfig["temperature"])
	}
	if genConfig["maxOutputTokens"] != float64(500) {
		t.Errorf("want generationConfig.maxOutputTokens=500, got %v", genConfig["maxOutputTokens"])
	}
	if params["topP"] != 0.9 {
		t.Errorf("want unrelated extra param topP to pass through unchanged, got %v", params["topP"])
	}
}

func TestExecute_Success_AnthropicStyle_ConcatenatesMultipleTextBlocks(t *testing.T) {
	// Reproduces axemere-sdks#13: extended-thinking / interleaved-thinking
	// responses carry multiple blocks in "content"; only the first was being
	// read, silently dropping the rest.
	response := map[string]any{
		"record_id": "rec_ant_multi",
		"provider_response": map[string]any{
			"content": []any{
				map[string]any{"type": "thinking", "thinking": "reasoning..."},
				map[string]any{"type": "text", "text": "a"},
				map[string]any{"type": "text", "text": "b"},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "anthropic",
		Model:    "claude-3-opus-20240229",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Content != "ab" {
		t.Errorf("want concatenated content %q, got %q", "ab", resp.Content)
	}
}

func TestExecute_Success_GeminiStyle(t *testing.T) {
	// Reproduces axemere-sdks#12 for Go: extractContent had no Gemini branch
	// at all, so a successful Gemini response silently came back empty.
	response := map[string]any{
		"record_id": "rec_gem_content",
		"provider_response": map[string]any{
			"candidates": []any{
				map[string]any{"content": map[string]any{"parts": []any{
					map[string]any{"text": "Hello "},
					map[string]any{"text": "from Gemini"},
				}}},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "gemini",
		Model:    "gemini-1.5-pro",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Content != "Hello from Gemini" {
		t.Errorf("want concatenated content %q, got %q", "Hello from Gemini", resp.Content)
	}
}

func TestExecute_OpenAI_ToolCallsPassThrough(t *testing.T) {
	response := map[string]any{
		"record_id": "rec_tc_openai",
		"result": map[string]any{
			"status_code": 200,
			"body": map[string]any{
				"choices": []any{
					map[string]any{"message": map[string]any{
						"content": nil,
						"tool_calls": []any{
							map[string]any{
								"id":   "call_abc123",
								"type": "function",
								"function": map[string]any{
									"name":      "get_weather",
									"arguments": `{"city":"NYC"}`,
								},
							},
						},
					}},
				},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "weather in NYC?"}},
		Provider: "openai",
		Model:    "gpt-4o",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("want 1 tool call, got %d", len(resp.ToolCalls))
	}
	tc := resp.ToolCalls[0]
	if tc.ID != "call_abc123" || tc.Name != "get_weather" || tc.Arguments != `{"city":"NYC"}` {
		t.Errorf("unexpected tool call: %+v", tc)
	}
}

func TestExecute_BedrockVertex_ToolCallsPassThrough(t *testing.T) {
	// Pins mvgc#619's fix: bedrock/vertex rewrite native (Claude-on-Bedrock,
	// Claude/Gemini-on-Vertex) responses into OpenAI chat-completion shape
	// server-side, now including tool_calls, so these route through the same
	// OpenAI-shape extraction branch as native openai. Shape taken verbatim
	// from a real gateway response and independently live-verified through
	// this SDK's own Execute() (not just the proxy route) once mvgc#633 (the
	// Execute-path request-construction gap) was fixed — see
	// TestLive_BedrockVertex_ToolCalls in live_test.go for the live
	// round-trip; this one just pins client-side parsing with a mock server.
	for _, provider := range []string{"bedrock", "vertex"} {
		t.Run(provider, func(t *testing.T) {
			response := map[string]any{
				"record_id": "rec_tc_bedrock",
				"result": map[string]any{
					"status_code": 200,
					"body": map[string]any{
						"choices": []any{
							map[string]any{
								"message": map[string]any{
									"content": nil,
									"tool_calls": []any{
										map[string]any{
											"id":   "tooluse_UC3P3eQqEs631dzYUXuobf",
											"type": "function",
											"function": map[string]any{
												"name":      "get_weather",
												"arguments": `{"location":"Boston"}`,
											},
										},
									},
								},
								"finish_reason": "tool_calls",
							},
						},
					},
				},
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(response)
			}))
			defer srv.Close()

			c := makeClient(t, srv.URL)
			resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
				Messages: []gateway.Message{{Role: "user", Content: "weather in Boston?"}},
				Provider: provider,
				Model:    "us.anthropic.claude-haiku-4-5-20251001-v1:0",
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if len(resp.ToolCalls) != 1 {
				t.Fatalf("want 1 tool call, got %d", len(resp.ToolCalls))
			}
			tc := resp.ToolCalls[0]
			if tc.ID != "tooluse_UC3P3eQqEs631dzYUXuobf" || tc.Name != "get_weather" || tc.Arguments != `{"location":"Boston"}` {
				t.Errorf("unexpected tool call: %+v", tc)
			}
		})
	}
}

func TestExecute_Cohere_ExtractsContentFromMessageBlock(t *testing.T) {
	// Fixture-verified: this is mvgc's own captured response
	// (internal/connectors/cohere/testdata/chat_plain.json). Cohere's v2
	// /v2/chat has NO "choices" array — message sits at the top level, and
	// its content is an array of blocks (like Anthropic), not a plain
	// string like OpenAI.
	response := map[string]any{
		"record_id": "rec_cohere",
		"result": map[string]any{
			"status_code": 200,
			"body": map[string]any{
				"id": "7f657b27-0a03-4b3a-bd46-a43359a8d0a7",
				"message": map[string]any{
					"role":    "assistant",
					"content": []any{map[string]any{"type": "text", "text": "Hello there, human!"}},
				},
				"finish_reason": "COMPLETE",
				"usage": map[string]any{
					"billed_units": map[string]any{"input_tokens": 7, "output_tokens": 5},
					"tokens":       map[string]any{"input_tokens": 208, "output_tokens": 6},
				},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "cohere",
		Model:    "command-r",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Content != "Hello there, human!" {
		t.Errorf("want content %q, got %q", "Hello there, human!", resp.Content)
	}
}

func TestExecute_Cohere_ToolCallsExtractedFromMessageBlock(t *testing.T) {
	// NOT fixture-verified (no live Cohere credential was available to
	// capture a real tool-calling response) — based on Cohere's documented
	// v2 API, which deliberately mirrors OpenAI's tool_calls shape at
	// message.tool_calls[]. Re-verify against a live response if this ever
	// becomes available; see axemere-sdks#11 Group C.
	response := map[string]any{
		"record_id": "rec_cohere_tc",
		"result": map[string]any{
			"status_code": 200,
			"body": map[string]any{
				"message": map[string]any{
					"role":      "assistant",
					"tool_plan": "I will check the weather.",
					"tool_calls": []any{
						map[string]any{
							"id":   "get_weather_1",
							"type": "function",
							"function": map[string]any{
								"name":      "get_weather",
								"arguments": `{"location":"Boston"}`,
							},
						},
					},
				},
				"finish_reason": "TOOL_CALL",
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "weather in Boston?"}},
		Provider: "cohere",
		Model:    "command-r",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("want 1 tool call, got %d", len(resp.ToolCalls))
	}
	tc := resp.ToolCalls[0]
	if tc.ID != "get_weather_1" || tc.Name != "get_weather" || tc.Arguments != `{"location":"Boston"}` {
		t.Errorf("unexpected tool call: %+v", tc)
	}
}

func TestExecute_Anthropic_ToolUseBlocksExtracted(t *testing.T) {
	response := map[string]any{
		"record_id": "rec_tc_ant",
		"provider_response": map[string]any{
			"content": []any{
				map[string]any{"type": "text", "text": "Let me check."},
				map[string]any{"type": "tool_use", "id": "toolu_1", "name": "get_weather", "input": map[string]any{"city": "NYC"}},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "weather in NYC?"}},
		Provider: "anthropic",
		Model:    "claude-3-5-sonnet-20241022",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("want 1 tool call, got %d", len(resp.ToolCalls))
	}
	tc := resp.ToolCalls[0]
	if tc.ID != "toolu_1" || tc.Name != "get_weather" {
		t.Errorf("unexpected tool call: %+v", tc)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(tc.Arguments), &args); err != nil || args["city"] != "NYC" {
		t.Errorf("want arguments {\"city\":\"NYC\"}, got %q", tc.Arguments)
	}
}

func TestExecute_Gemini_FunctionCallExtractedWithSynthesizedID(t *testing.T) {
	response := map[string]any{
		"record_id": "rec_tc_gem",
		"provider_response": map[string]any{
			"candidates": []any{
				map[string]any{"content": map[string]any{"parts": []any{
					map[string]any{"functionCall": map[string]any{"name": "get_weather", "args": map[string]any{"city": "NYC"}}},
				}}},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "weather in NYC?"}},
		Provider: "gemini",
		Model:    "gemini-2.0-flash",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("want 1 tool call, got %d", len(resp.ToolCalls))
	}
	tc := resp.ToolCalls[0]
	if !strings.HasPrefix(tc.ID, "call_") {
		t.Errorf("want synthesized id with call_ prefix, got %q", tc.ID)
	}
	if tc.Name != "get_weather" {
		t.Errorf("want name get_weather, got %q", tc.Name)
	}
}

func TestExecute_Gemini_FunctionCallPreservesExistingID(t *testing.T) {
	response := map[string]any{
		"record_id": "rec_tc_gem_id",
		"provider_response": map[string]any{
			"candidates": []any{
				map[string]any{"content": map[string]any{"parts": []any{
					map[string]any{"functionCall": map[string]any{"id": "gem_call_1", "name": "get_weather", "args": map[string]any{}}},
				}}},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "weather?"}},
		Provider: "gemini",
		Model:    "gemini-2.0-flash",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.ToolCalls[0].ID != "gem_call_1" {
		t.Errorf("want preserved id gem_call_1, got %q", resp.ToolCalls[0].ID)
	}
}

func TestExecute_NoToolCalls_ReturnsNil(t *testing.T) {
	response := map[string]any{
		"record_id": "rec_no_tc",
		"result": map[string]any{
			"status_code": 200,
			"body":        map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "hello"}}}},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	resp, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "openai",
		Model:    "gpt-4o",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(resp.ToolCalls) != 0 {
		t.Errorf("want no tool calls, got %+v", resp.ToolCalls)
	}
}

func TestExecute_Gemini_TranslatesOpenAIShapedTools(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"record_id": "rec_gem_tools"})
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "weather?"}},
		Provider: "gemini",
		Model:    "gemini-2.0-flash",
		Params: map[string]any{
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":        "get_weather",
						"description": "Get the weather",
						"parameters": map[string]any{
							"type":                 "object",
							"properties":           map[string]any{"city": map[string]any{"type": "string"}},
							"additionalProperties": false,
						},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	action := captured["action"].(map[string]any)
	params := action["params"].(map[string]any)
	tools := params["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("want 1 tool entry, got %d", len(tools))
	}
	toolBlock := tools[0].(map[string]any)
	declarations := toolBlock["functionDeclarations"].([]any)
	if len(declarations) != 1 {
		t.Fatalf("want 1 functionDeclaration, got %d", len(declarations))
	}
	decl := declarations[0].(map[string]any)
	if decl["name"] != "get_weather" || decl["description"] != "Get the weather" {
		t.Errorf("unexpected declaration: %+v", decl)
	}
	declParams := decl["parameters"].(map[string]any)
	if _, has := declParams["additionalProperties"]; has {
		t.Error("additionalProperties must be stripped from Gemini function parameters")
	}
}

func TestExecute_Gemini_StripsUnsupportedSchemaFieldsRecursively(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"record_id": "rec_gem_tools_nested"})
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "gemini",
		Model:    "gemini-2.0-flash",
		Params: map[string]any{
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name": "nested",
						"parameters": map[string]any{
							"type":                 "object",
							"additionalProperties": false,
							"strict":               true,
							"properties": map[string]any{
								"address": map[string]any{
									"type":                 "object",
									"additionalProperties": false,
									"properties":           map[string]any{"city": map[string]any{"type": "string"}},
								},
							},
						},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	action := captured["action"].(map[string]any)
	params := action["params"].(map[string]any)
	decl := params["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)[0].(map[string]any)
	declParams := decl["parameters"].(map[string]any)
	if _, has := declParams["additionalProperties"]; has {
		t.Error("additionalProperties must be stripped at the top level")
	}
	if _, has := declParams["strict"]; has {
		t.Error("strict must be stripped")
	}
	address := declParams["properties"].(map[string]any)["address"].(map[string]any)
	if _, has := address["additionalProperties"]; has {
		t.Error("additionalProperties must be stripped recursively from nested schemas")
	}
}

func TestExecute_Gemini_LeavesNativeToolBlocksUnchanged(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"record_id": "rec_gem_tools_native"})
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "gemini",
		Model:    "gemini-2.0-flash",
		Params: map[string]any{
			"tools": []any{
				map[string]any{"functionDeclarations": []any{map[string]any{"name": "already_native"}}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	action := captured["action"].(map[string]any)
	params := action["params"].(map[string]any)
	tools := params["tools"].([]any)
	toolBlock := tools[0].(map[string]any)
	if _, isNative := toolBlock["functionDeclarations"]; !isNative {
		t.Errorf("want native tool block left unchanged, got %+v", toolBlock)
	}
}

func TestExecute_Gemini_TranslatesToolChoiceIntoToolConfig(t *testing.T) {
	// Live-verified: Gemini's real API rejects a top-level tool_choice field
	// outright with a 400 ("Unknown name \"tool_choice\": Cannot find
	// field."). All four shapes below are live-verified to produce the
	// expected behavior, including "none" genuinely suppressing tool use
	// (unlike Anthropic's tool_choice="none", which doesn't).
	tests := []struct {
		name       string
		openai     any
		wantConfig map[string]any
	}{
		{"auto", "auto", map[string]any{"mode": "AUTO"}},
		{"required", "required", map[string]any{"mode": "ANY"}},
		{"none", "none", map[string]any{"mode": "NONE"}},
		{
			"force-specific-tool",
			map[string]any{"type": "function", "function": map[string]any{"name": "get_weather"}},
			map[string]any{"mode": "ANY", "allowedFunctionNames": []any{"get_weather"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var captured map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&captured)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"record_id": "rec_gem_tool_choice"})
			}))
			defer srv.Close()

			c := makeClient(t, srv.URL)
			_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
				Messages: []gateway.Message{{Role: "user", Content: "hi"}},
				Provider: "gemini",
				Model:    "gemini-3.8-flash",
				Params:   map[string]any{"tool_choice": tc.openai},
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}

			action := captured["action"].(map[string]any)
			params := action["params"].(map[string]any)
			if _, has := params["tool_choice"]; has {
				t.Error("want tool_choice key removed from outgoing params")
			}
			toolConfig := params["toolConfig"].(map[string]any)
			fcc := toolConfig["functionCallingConfig"].(map[string]any)
			if fcc["mode"] != tc.wantConfig["mode"] {
				t.Errorf("mode = %v, want %v", fcc["mode"], tc.wantConfig["mode"])
			}
			if want, ok := tc.wantConfig["allowedFunctionNames"]; ok {
				got, _ := json.Marshal(fcc["allowedFunctionNames"])
				wantJSON, _ := json.Marshal(want)
				if string(got) != string(wantJSON) {
					t.Errorf("allowedFunctionNames = %s, want %s", got, wantJSON)
				}
			}
		})
	}
}

func TestExecute_NonGemini_ToolsPassThroughUntouched(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"record_id": "rec_openai_tools"})
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "openai",
		Model:    "gpt-4o",
		Params: map[string]any{
			"tools": []any{
				map[string]any{"type": "function", "function": map[string]any{"name": "get_weather", "parameters": map[string]any{}}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	action := captured["action"].(map[string]any)
	params := action["params"].(map[string]any)
	tools := params["tools"].([]any)
	tool := tools[0].(map[string]any)
	if tool["type"] != "function" {
		t.Errorf("want openai tool shape left untouched, got %+v", tool)
	}
}

func TestExecute_Anthropic_TranslatesOpenAIShapedTools(t *testing.T) {
	// Live-verified: Anthropic's real API rejects OpenAI-shaped tools
	// outright with a 400 ("Input tag 'function' ... does not match any of
	// the expected tags"). This translation is what makes a real tool call
	// work at all.
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"record_id": "rec_ant_tools"})
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "weather?"}},
		Provider: "anthropic",
		Model:    "claude-haiku-4-5-20251001",
		Params: map[string]any{
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":        "get_weather",
						"description": "Get the weather",
						"parameters": map[string]any{
							"type":       "object",
							"properties": map[string]any{"city": map[string]any{"type": "string"}},
						},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	action := captured["action"].(map[string]any)
	params := action["params"].(map[string]any)
	tools := params["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("want 1 tool entry, got %d", len(tools))
	}
	tool := tools[0].(map[string]any)
	if tool["name"] != "get_weather" || tool["description"] != "Get the weather" {
		t.Errorf("unexpected tool: %+v", tool)
	}
	if _, has := tool["input_schema"]; !has {
		t.Error("want parameters renamed to input_schema")
	}
	if _, has := tool["type"]; has {
		t.Error("want the OpenAI type/function wrapper removed")
	}
}

func TestExecute_Anthropic_LeavesNativeToolBlocksUnchanged(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"record_id": "rec_ant_tools_native"})
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "anthropic",
		Model:    "claude-haiku-4-5-20251001",
		Params: map[string]any{
			"tools": []any{
				map[string]any{"name": "already_native", "input_schema": map[string]any{"type": "object"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	action := captured["action"].(map[string]any)
	params := action["params"].(map[string]any)
	tool := params["tools"].([]any)[0].(map[string]any)
	if tool["name"] != "already_native" {
		t.Errorf("want native tool block left unchanged, got %+v", tool)
	}
}

func TestExecute_Anthropic_TranslatesToolChoice(t *testing.T) {
	// "auto" and "required"/force-specific are live-verified to produce the
	// expected behavior; "none" is live-verified only as syntactically
	// accepted (no 400) — see translateAnthropicToolChoice's doc comment.
	tests := []struct {
		name       string
		openai     any
		wantChoice map[string]any
	}{
		{"auto", "auto", map[string]any{"type": "auto"}},
		{"required", "required", map[string]any{"type": "any"}},
		{"none", "none", map[string]any{"type": "none"}},
		{
			"force-specific-tool",
			map[string]any{"type": "function", "function": map[string]any{"name": "get_weather"}},
			map[string]any{"type": "tool", "name": "get_weather"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var captured map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&captured)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"record_id": "rec_ant_tool_choice"})
			}))
			defer srv.Close()

			c := makeClient(t, srv.URL)
			_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
				Messages: []gateway.Message{{Role: "user", Content: "hi"}},
				Provider: "anthropic",
				Model:    "claude-haiku-4-5-20251001",
				Params:   map[string]any{"tool_choice": tc.openai},
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}

			action := captured["action"].(map[string]any)
			params := action["params"].(map[string]any)
			got := params["tool_choice"].(map[string]any)
			if got["type"] != tc.wantChoice["type"] || got["name"] != tc.wantChoice["name"] {
				t.Errorf("tool_choice = %+v, want %+v", got, tc.wantChoice)
			}
		})
	}
}

func TestExecute_Anthropic_ToolChoicePassthroughWhenAlreadyNative(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"record_id": "rec_ant_tool_choice_native"})
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "anthropic",
		Model:    "claude-haiku-4-5-20251001",
		Params:   map[string]any{"tool_choice": map[string]any{"type": "tool", "name": "get_weather"}},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	action := captured["action"].(map[string]any)
	params := action["params"].(map[string]any)
	got := params["tool_choice"].(map[string]any)
	if got["type"] != "tool" || got["name"] != "get_weather" {
		t.Errorf("want native tool_choice left unchanged, got %+v", got)
	}
}

func TestExecute_UpstreamProviderError(t *testing.T) {
	// Reproduces a real gateway response: the gateway's own HTTP status and
	// decision are both "success" (200, allow), but the upstream provider
	// rejected the request — that failure only appears nested in
	// result.status_code/result.body. Without checking it explicitly, this
	// silently reads as a successful empty response instead of an error.
	response := map[string]any{
		"record_id": "rec_upstream_err",
		"decision":  "allow",
		"result": map[string]any{
			"status_code": 400,
			"body": map[string]any{
				"type": "error",
				"error": map[string]any{
					"type":    "invalid_request_error",
					"message": "max_tokens: Field required",
				},
			},
		},
		"metering": map[string]any{"tokens_in": 0, "tokens_out": 0},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "anthropic",
		Model:    "claude-3-opus-20240229",
	})
	if err == nil {
		t.Fatal("expected GatewayError for a nested upstream 400, got nil")
	}
	var gErr *gateway.GatewayError
	if !errors.As(err, &gErr) {
		t.Fatalf("want *GatewayError, got %T: %v", err, err)
	}
	if gErr.StatusCode != 400 {
		t.Errorf("want StatusCode 400, got %d", gErr.StatusCode)
	}
	if !strings.Contains(gErr.Error(), "max_tokens: Field required") {
		t.Errorf("want error message to include the upstream message, got %q", gErr.Error())
	}
}

func TestExecute_PolicyDenied(t *testing.T) {
	response := map[string]any{
		"decision":  "deny",
		"reason":    "policy: blocked by rule test-rule",
		"record_id": "rec_deny_1",
		"trace":     map[string]any{"rule": "test-rule"},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "do something blocked"}},
		Provider: "openai",
		Model:    "gpt-4o",
	})
	if err == nil {
		t.Fatal("expected PolicyDeniedError, got nil")
	}
	var pErr *gateway.PolicyDeniedError
	if !errors.As(err, &pErr) {
		t.Errorf("want *PolicyDeniedError, got %T: %v", err, err)
	}
	if pErr.RecordID != "rec_deny_1" {
		t.Errorf("want RecordID rec_deny_1, got %q", pErr.RecordID)
	}
	if !strings.Contains(pErr.Error(), "policy denied") {
		t.Errorf("error message should contain 'policy denied', got %q", pErr.Error())
	}
}

func TestExecute_QuotaExceeded(t *testing.T) {
	response := map[string]any{
		"message":     "quota exceeded",
		"upgrade_url": "https://axemere.ai/upgrade",
		"retry_after": float64(60),
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "openai",
		Model:    "gpt-4o",
	})
	if err == nil {
		t.Fatal("expected QuotaExceededError, got nil")
	}
	var qErr *gateway.QuotaExceededError
	if !errors.As(err, &qErr) {
		t.Errorf("want *QuotaExceededError, got %T: %v", err, err)
	}
	if qErr.UpgradeURL != "https://axemere.ai/upgrade" {
		t.Errorf("want UpgradeURL, got %q", qErr.UpgradeURL)
	}
	if qErr.RetryAfter != 60 {
		t.Errorf("want RetryAfter=60, got %d", qErr.RetryAfter)
	}
	if qErr.Code != "" {
		t.Errorf("want empty Code when the gateway omits one, got %q", qErr.Code)
	}
}

func TestExecute_QuotaExceeded_Code(t *testing.T) {
	// mvgc#815 follow-up (axemere-sdks#37): "code" distinguishes a
	// subscription-state denial from an actual usage-based rate limit.
	// Exact shape confirmed live against dev gateway/v0.79.111.
	for _, code := range []string{"no_subscription", "rate_limited"} {
		t.Run(code, func(t *testing.T) {
			response := map[string]any{
				"error":       "quota_exceeded",
				"source":      "axemere",
				"org_id":      "org_x",
				"message":     "Axemere quota for organization org_x: ...",
				"upgrade_url": "https://up",
				"code":        code,
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(response)
			}))
			defer srv.Close()

			c := makeClient(t, srv.URL)
			_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
				Messages: []gateway.Message{{Role: "user", Content: "hi"}},
				Provider: "openai",
				Model:    "gpt-4o",
			})
			var qErr *gateway.QuotaExceededError
			if !errors.As(err, &qErr) {
				t.Fatalf("want *QuotaExceededError, got %T: %v", err, err)
			}
			if qErr.Code != code {
				t.Errorf("want Code=%q, got %q", code, qErr.Code)
			}
		})
	}
}

func TestExecute_GatewayTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGatewayTimeout)
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "openai",
		Model:    "gpt-4o",
	})
	if err == nil {
		t.Fatal("expected GatewayTimeoutError, got nil")
	}
	var tErr *gateway.GatewayTimeoutError
	if !errors.As(err, &tErr) {
		t.Errorf("want *GatewayTimeoutError, got %T: %v", err, err)
	}
}

func TestExecute_GenericError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"message":"internal server error"}`)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "openai",
		Model:    "gpt-4o",
	})
	if err == nil {
		t.Fatal("expected GatewayError, got nil")
	}
	var gErr *gateway.GatewayError
	if !errors.As(err, &gErr) {
		t.Errorf("want *GatewayError, got %T: %v", err, err)
	}
	if gErr.StatusCode != http.StatusInternalServerError {
		t.Errorf("want StatusCode 500, got %d", gErr.StatusCode)
	}
}

func TestExecute_VerifiesRequestBody(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		response := map[string]any{
			"record_id": "rec_check",
			"provider":  "openai",
			"model":     "gpt-4o",
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL,
		gateway.WithWorkloadID("wl_unit"),
		gateway.WithProjectID("proj_unit"),
	)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages:   []gateway.Message{{Role: "user", Content: "hello"}},
		Provider:   "openai",
		Model:      "gpt-4o",
		WorkloadID: "wl_override",
		Labels:     map[string]string{"test": "true"},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if captured["schema"] != "mvgc.action_request.v2" {
		t.Errorf("want schema mvgc.action_request.v2, got %v", captured["schema"])
	}
	if captured["ingress_mode"] != "explicit_action_request" {
		t.Errorf("want ingress_mode explicit_action_request, got %v", captured["ingress_mode"])
	}
	if captured["workload_id"] != "wl_override" {
		t.Errorf("want workload_id wl_override (per-call override), got %v", captured["workload_id"])
	}
	if captured["request_id"] == "" {
		t.Error("want non-empty request_id")
	}

	action, _ := captured["action"].(map[string]any)
	if action["target_host"] != "api.openai.com" {
		t.Errorf("want target_host api.openai.com, got %v", action["target_host"])
	}

	attribution, _ := captured["attribution"].(map[string]any)
	if attribution["project_id"] != "proj_unit" {
		t.Errorf("want project_id proj_unit (from config), got %v", attribution["project_id"])
	}
}

func TestStream_BasicSSE(t *testing.T) {
	sseBody := "data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\" world\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"type\":\"mvgc_metering\",\"record_id\":\"rec_stream_1\",\"metering\":{\"cost_usd\":\"0.001\",\"tokens_in\":5,\"tokens_out\":2}}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, sseBody)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	ch, err := c.Stream(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "openai",
		Model:    "gpt-4o",
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	var content strings.Builder
	var finalChunk *gateway.StreamChunk

	for chunk := range ch {
		if chunk.Err != nil {
			t.Fatalf("stream error: %v", chunk.Err)
		}
		if chunk.IsFinal {
			c := chunk
			finalChunk = &c
		} else {
			content.WriteString(chunk.Content)
		}
	}

	if content.String() != "Hello world" {
		t.Errorf("want content %q, got %q", "Hello world", content.String())
	}
	if finalChunk == nil {
		t.Fatal("expected final chunk")
	}
	if finalChunk.RecordID != "rec_stream_1" {
		t.Errorf("want RecordID rec_stream_1, got %q", finalChunk.RecordID)
	}
	if finalChunk.Metering == nil {
		t.Fatal("expected non-nil Metering on final chunk")
	}
	if finalChunk.Metering.TokensIn != 5 {
		t.Errorf("want TokensIn=5, got %d", finalChunk.Metering.TokensIn)
	}
}

func TestStream_OpenAIFormat_ListContent_ExtractsTextSkipsThinking(t *testing.T) {
	// axemere-sdks#56: reasoning models (e.g. mistral-large-latest) send
	// delta.content as a list of typed blocks instead of a plain string.
	sseBody := `data: {"choices":[{"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"reasoning..."}]}]},"finish_reason":null}]}

data: {"choices":[{"delta":{"content":[{"type":"thinking","thinking":[]},{"type":"text","text":"Hello there!"}]},"finish_reason":"stop"}]}

`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, sseBody)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	ch, err := c.Stream(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "mistral",
		Model:    "mistral-large-latest",
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	var content strings.Builder
	for chunk := range ch {
		if chunk.Err != nil {
			t.Fatalf("stream error: %v", chunk.Err)
		}
		if !chunk.IsFinal {
			content.WriteString(chunk.Content)
		}
	}

	if content.String() != "Hello there!" {
		t.Errorf("want content %q, got %q", "Hello there!", content.String())
	}
}

func TestStream_LabelsDropped_OnlyOnFinalChunk(t *testing.T) {
	sseBody := "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-MVGC-Labels-Dropped", "2; reasons=over_cap; keys=foo,bar")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, sseBody)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	ch, err := c.Stream(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "openai",
		Model:    "gpt-4o",
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	var finalChunk *gateway.StreamChunk
	for chunk := range ch {
		if chunk.Err != nil {
			t.Fatalf("stream error: %v", chunk.Err)
		}
		if chunk.IsFinal {
			c := chunk
			finalChunk = &c
			continue
		}
		if chunk.LabelsDropped != nil {
			t.Errorf("want nil LabelsDropped on non-final chunk, got %+v", chunk.LabelsDropped)
		}
	}

	if finalChunk == nil {
		t.Fatal("expected final chunk")
	}
	if finalChunk.LabelsDropped == nil {
		t.Fatal("want non-nil LabelsDropped on final chunk")
	}
	if finalChunk.LabelsDropped.Count != 2 {
		t.Errorf("want Count=2, got %d", finalChunk.LabelsDropped.Count)
	}
	if !slices.Equal(finalChunk.LabelsDropped.Reasons, []string{"over_cap"}) {
		t.Errorf("want Reasons=[over_cap], got %v", finalChunk.LabelsDropped.Reasons)
	}
	if !slices.Equal(finalChunk.LabelsDropped.Keys, []string{"foo", "bar"}) {
		t.Errorf("want Keys=[foo bar], got %v", finalChunk.LabelsDropped.Keys)
	}
}

func TestStream_PolicyDeniedOnConnect(t *testing.T) {
	response := map[string]any{
		"decision": "deny",
		"reason":   "blocked by policy",
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Stream(context.Background(), gateway.ExecuteRequest{
		Messages: []gateway.Message{{Role: "user", Content: "hi"}},
		Provider: "openai",
		Model:    "gpt-4o",
	})
	if err == nil {
		t.Fatal("expected PolicyDeniedError, got nil")
	}
	var pErr *gateway.PolicyDeniedError
	if !errors.As(err, &pErr) {
		t.Errorf("want *PolicyDeniedError, got %T: %v", err, err)
	}
}

func TestExecute_CredentialHint(t *testing.T) {
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"record_id": "rec_cred",
			"metering":  map[string]any{"cost_usd": "0", "tokens_in": 0, "tokens_out": 0},
			"provider_response": map[string]any{
				"choices": []any{map[string]any{"message": map[string]any{"content": "ok"}}},
			},
		})
	}))
	defer srv.Close()

	c := makeClient(t, srv.URL)
	_, err := c.Execute(context.Background(), gateway.ExecuteRequest{
		Messages:       []gateway.Message{{Role: "user", Content: "hi"}},
		Provider:       "openai",
		Model:          "gpt-4o",
		ProviderAPIKey: "sk-byok-test",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if captured["credential_hint"] != "sk-byok-test" {
		t.Errorf("want credential_hint sk-byok-test, got %v", captured["credential_hint"])
	}
}

func TestNewClient_NilConfig(t *testing.T) {
	_, err := gateway.NewClient(nil)
	if err == nil {
		t.Fatal("expected error for nil config, got nil")
	}
}
