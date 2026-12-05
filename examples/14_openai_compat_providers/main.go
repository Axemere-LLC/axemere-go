// Package main demonstrates the generic pattern for any openai_compat provider: explicit
// mode via client.Execute() and proxy mode via the official openai-go SDK pointed at
// cfg.ProxyURL(provider). Both are provider-agnostic — swap provider/model and the same
// code works for any of: deepseek, mistral, xai, perplexity, groq, together, fireworks,
// openrouter, nvidia-nim, upstage, qwen, moonshot, minimax, bytedance, stepfun, zhipu.
// All of them share OpenAI's exact request/response shape server-side
// (internal/connectors/openai_compat), so one example covers all of them rather than
// needing one per provider.
package main

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"

	openai "github.com/openai/openai-go"
	"github.com/openai/openai-go/option"

	"github.com/Axemere-LLC/axemere-go/gateway"
)

// stripAuthTransport removes the SDK-set Authorization header before the
// request leaves the process. /k/{token} in the proxy URL is already
// sufficient gateway auth on its own — unlike "openai" itself, the shared
// openai_compat connector treats a client-supplied Authorization header as
// a BYOK (bring-your-own-key) declaration and forwards it upstream
// verbatim, which the real provider then rejects since it's the gateway's
// placeholder, not a real provider credential.
type stripAuthTransport struct {
	base http.RoundTripper
}

func (t *stripAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Del("Authorization")
	return t.base.RoundTrip(req)
}

// Pick any two openai_compat providers from the package comment above — the
// code below doesn't change.
var providers = []struct{ provider, model string }{
	{"deepseek", "deepseek-chat"},
	{"mistral", "mistral-small-latest"},
}

func demoExplicitMode(ctx context.Context, client *gateway.Client, cfg *gateway.Config, provider, model string) {
	fmt.Printf("\n--- Explicit mode: %s/%s ---\n", provider, model)
	resp, err := client.Execute(ctx, gateway.ExecuteRequest{
		Provider:   provider,
		Model:      model,
		WorkloadID: cfg.WorkloadID,
		ProjectID:  cfg.ProjectID,
		Messages: []gateway.Message{
			{Role: "user", Content: "Say 'explicit mode works' in one sentence."},
		},
		Params: map[string]any{"max_tokens": 64},
	})
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return
	}
	fmt.Printf("Response: %s\n", resp.Content)
}

func demoProxyMode(ctx context.Context, cfg *gateway.Config, provider, model string) {
	fmt.Printf("\n--- Proxy mode: %s/%s ---\n", provider, model)
	// No dedicated SDK wrapper exists for openai_compat providers (same
	// situation as Cohere) — the official openai-go SDK works directly
	// since these providers all speak OpenAI's exact request/response
	// shape, pointed at the gateway via cfg.ProxyURL(), same as
	// 09_openai_sdk does for "openai" itself. The SDK's own request path is
	// the relative "chat/completions" (no leading /v1) — some providers'
	// real APIs tolerate that, but others (mistral) strictly require /v1,
	// so it must be appended explicitly rather than relying on provider
	// leniency.
	proxyBase := strings.TrimRight(cfg.ProxyURL(provider), "/") + "/v1/"
	client := openai.NewClient(
		option.WithBaseURL(proxyBase),
		option.WithAPIKey("axemere-gateway"), // never actually sent — stripped below
		option.WithHTTPClient(&http.Client{Transport: &stripAuthTransport{base: http.DefaultTransport}}),
	)
	completion, err := client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
		Model:     model,
		MaxTokens: openai.Int(64),
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.UserMessage("Say 'proxy mode works' in one sentence."),
		},
	})
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return
	}
	fmt.Printf("Response: %s\n", completion.Choices[0].Message.Content)
}

func main() {
	loadDotEnv(".env")

	cfg, err := gateway.NewConfig()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	fmt.Printf("Gateway:  %s\n", cfg.GatewayURL)
	fmt.Printf("Workload: %s  Project: %s\n", cfg.WorkloadID, cfg.ProjectID)

	client, err := gateway.NewClient(cfg)
	if err != nil {
		log.Fatalf("client: %v", err)
	}

	ctx := context.Background()
	for _, p := range providers {
		demoExplicitMode(ctx, client, cfg, p.provider, p.model)
		demoProxyMode(ctx, cfg, p.provider, p.model)
	}
}

func loadDotEnv(filename string) {
	f, err := os.Open(filename)
	if err != nil {
		return
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		if _, exists := os.LookupEnv(key); !exists {
			os.Setenv(key, val)
		}
	}
}
