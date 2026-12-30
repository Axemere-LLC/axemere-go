// Package main demonstrates Cohere via the Axemere gateway using raw net/http.
// No official Cohere Go SDK wrapper exists in this SDK (same as Python/Node) — raw HTTP is
// the right tool for any API without a dedicated wrapper. The request goes to the gateway's
// own URL (not a /proxy/cohere/ prefix) with X-MVGC-Target-Host telling the gateway where to
// forward it; the gateway injects the real Cohere credential, so no Cohere API key is needed
// in this process.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Axemere-LLC/axemere-go/v2/gateway"
)

const (
	model            = "command-a-03-2025"
	cohereTargetHost = "api.cohere.com"
)

type cohereMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type cohereResponse struct {
	Message struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

func cohereChat(ctx context.Context, cfg *gateway.Config, httpClient *http.Client, messages []cohereMessage) (string, error) {
	body, err := json.Marshal(map[string]any{
		"model":      model,
		"messages":   messages,
		"max_tokens": 64,
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.GatewayURL, "/")+"/v2/chat", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-MVGC-Target-Host", cohereTargetHost)
	if cfg.GatewayToken != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.GatewayToken)
	}
	if cfg.WorkloadID != "" {
		req.Header.Set("X-MVGC-Workload-ID", cfg.WorkloadID)
	}
	if cfg.ProjectID != "" {
		req.Header.Set("X-MVGC-Project-ID", cfg.ProjectID)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(respBytes)[:min(len(respBytes), 300)])
	}

	var parsed cohereResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return "", err
	}
	if len(parsed.Message.Content) == 0 {
		return "[no content]", nil
	}
	return parsed.Message.Content[0].Text, nil
}

func main() {
	loadDotEnv(".env")

	cfg, err := gateway.NewConfig()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	fmt.Printf("Gateway:  %s\n", cfg.GatewayURL)
	fmt.Printf("Workload: %s  Project: %s\n", cfg.WorkloadID, cfg.ProjectID)
	fmt.Println("(Cohere API key is managed by the gateway — no key needed in this process)")

	ctx := context.Background()
	httpClient := &http.Client{Timeout: 30 * time.Second}

	fmt.Println("\n--- Single chat ---")
	reply, err := cohereChat(ctx, cfg, httpClient, []cohereMessage{
		{Role: "user", Content: "What is 2 + 2? Answer in one sentence."},
	})
	if err != nil {
		if isConnRefused(err) {
			fmt.Printf("Gateway not reachable: %v\n", err)
			os.Exit(0)
		}
		log.Fatalf("Error: %v", err)
	}
	fmt.Printf("Response: %s\n", reply)

	fmt.Println("\n--- Multi-turn conversation ---")
	messages := []cohereMessage{
		{Role: "user", Content: "Name three programming languages invented before 1990."},
	}
	first, err := cohereChat(ctx, cfg, httpClient, messages)
	if err != nil {
		log.Fatalf("Error: %v", err)
	}
	fmt.Printf("Round 1 -- Assistant: %s\n", first)

	messages = append(messages, cohereMessage{Role: "assistant", Content: first})
	messages = append(messages, cohereMessage{Role: "user", Content: "Which of those is most commonly used today?"})

	second, err := cohereChat(ctx, cfg, httpClient, messages)
	if err != nil {
		log.Fatalf("Error: %v", err)
	}
	fmt.Printf("Round 2 -- Assistant: %s\n", second)
}

func isConnRefused(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "connection refused") || strings.Contains(s, "no such host")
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
