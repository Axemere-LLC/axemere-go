// Package main demonstrates using the official google.golang.org/genai SDK through the
// Axemere gateway in proxy mode. Unlike OpenAI/Anthropic, Gemini's SDK sends its credential
// via a fixed "x-goog-api-key" header with no way to override or remove it through the
// public API — a custom http.Client Transport is used to strip it, so the placeholder key
// never reaches the gateway as a (rejected) real credential. See axemere-sdks#22 for the
// equivalent bug and fix in the Node SDK.
package main

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"

	"google.golang.org/genai"

	"github.com/Axemere-LLC/axemere-go/v2/gateway"
)

const model = "gemini-3.8-flash"

// stripGoogAPIKeyTransport removes the SDK-set "x-goog-api-key" header before
// the request leaves the process. Without this, the gateway treats its
// presence as a BYOK (bring-your-own-key) declaration and forwards the
// placeholder to Google verbatim, which Google then rejects as invalid.
type stripGoogAPIKeyTransport struct {
	base http.RoundTripper
}

func (t *stripGoogAPIKeyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Del("x-goog-api-key")
	return t.base.RoundTrip(req)
}

func demoSingleGeneration(ctx context.Context, client *genai.Client) {
	fmt.Println("\n--- Single generation ---")
	resp, err := client.Models.GenerateContent(ctx, model,
		[]*genai.Content{genai.NewContentFromText("What is 2 + 2? Answer in one sentence.", genai.RoleUser)},
		nil)
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return
	}
	fmt.Printf("Response: %s\n", resp.Text())
}

func demoMultiTurn(ctx context.Context, client *genai.Client) {
	fmt.Println("\n--- Multi-turn conversation ---")
	chat, err := client.Chats.Create(ctx, model, nil, nil)
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return
	}

	first, err := chat.SendMessage(ctx, *genai.NewPartFromText("Name the three primary colors."))
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return
	}
	fmt.Printf("Round 1 -- Model: %s\n", first.Text())

	second, err := chat.SendMessage(ctx, *genai.NewPartFromText("Which of those do you get by mixing red and blue?"))
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return
	}
	fmt.Printf("Round 2 -- Model: %s\n", second.Text())
}

func main() {
	loadDotEnv(".env")

	cfg, err := gateway.NewConfig()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	proxyBase := cfg.ProxyURL("gemini")
	fmt.Printf("Gateway: %s\n", cfg.GatewayURL)
	fmt.Printf("Workload: %s  Project: %s\n", cfg.WorkloadID, cfg.ProjectID)
	// The gateway token is embedded in the proxy URL path (/k/<token>); never log
	// the raw URL. Print a redacted form for visibility only.
	fmt.Printf("Proxy base URL: %s\n", redactProxyURL(proxyBase))

	ctx := context.Background()
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		// Any non-empty value satisfies the SDK — the real credential is held by
		// the gateway. stripGoogAPIKeyTransport ensures this placeholder never
		// actually reaches the gateway as a header value.
		APIKey:     "axemere-proxy-managed",
		HTTPClient: &http.Client{Transport: &stripGoogAPIKeyTransport{base: http.DefaultTransport}},
		HTTPOptions: genai.HTTPOptions{
			BaseURL: proxyBase,
		},
	})
	if err != nil {
		log.Fatalf("client: %v", err)
	}

	// Check connectivity before the demos.
	_, connErr := client.Models.GenerateContent(ctx, model,
		[]*genai.Content{genai.NewContentFromText("ping", genai.RoleUser)}, nil)
	if connErr != nil {
		msg := strings.ToLower(connErr.Error())
		if strings.Contains(msg, "connection refused") || strings.Contains(msg, "no such host") || strings.Contains(msg, "connect:") {
			fmt.Printf("\nGateway not reachable: %v\n", connErr)
			fmt.Println("Is the gateway running? Try: docker compose up -d")
			os.Exit(0)
		}
	}

	demoSingleGeneration(ctx, client)
	demoMultiTurn(ctx, client)
}

// redactProxyURL masks the token segment (/k/<token>) in a proxy URL so it can
// be logged safely. The gateway token lives in the URL path and must never be
// written to logs, terminals, or error messages in full.
func redactProxyURL(u string) string {
	parts := strings.Split(u, "/")
	for i := 0; i < len(parts)-1; i++ {
		if parts[i] == "k" {
			parts[i+1] = "***"
		}
	}
	return strings.Join(parts, "/")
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
		val := strings.Trim(strings.TrimSpace(parts[1]), `"`)
		if _, exists := os.LookupEnv(key); !exists {
			os.Setenv(key, val)
		}
	}
}
