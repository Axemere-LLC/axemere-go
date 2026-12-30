// Package main demonstrates Gemini via explicit mode using client.Execute().
// Go had no Gemini example of any kind before this (proxy-mode SDK wrapper or
// otherwise) — this fills that gap, mirroring 01_basic_chat's structure.
package main

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/Axemere-LLC/axemere-go/v2/gateway"
)

func main() {
	loadDotEnv(".env")

	cfg, err := gateway.NewConfig()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if cfg.GatewayURL == "" {
		cfg.GatewayURL = "http://localhost:7080"
	}

	fmt.Printf("Gateway:  %s\n", cfg.GatewayURL)
	fmt.Printf("Workload: %s  Project: %s\n\n", cfg.WorkloadID, cfg.ProjectID)

	client, err := gateway.NewClient(cfg)
	if err != nil {
		log.Fatalf("client: %v", err)
	}

	ctx := context.Background()

	// --- Single turn ---
	fmt.Println("=== Gemini gemini-3.8-flash (explicit mode) ===")
	resp, err := client.Execute(ctx, gateway.ExecuteRequest{
		Provider:   "gemini",
		Model:      "gemini-3.8-flash",
		WorkloadID: cfg.WorkloadID,
		ProjectID:  cfg.ProjectID,
		AccountID:  cfg.AccountID,
		CustomerID: cfg.CustomerID,
		Messages: []gateway.Message{
			{Role: "user", Content: "What is 2 + 2? Answer in one sentence."},
		},
		Params: map[string]any{"max_tokens": 200},
	})
	if err != nil {
		if isConnRefused(err) {
			fmt.Printf("Gateway not reachable: %v\n", err)
			fmt.Println("Is the gateway running? Try: docker compose up -d")
			os.Exit(0)
		}
		fmt.Printf("Gemini error: %v\n", err)
	} else {
		fmt.Printf("Response: %s\n\n", resp.Content)
	}

	// --- Tool calling ---
	// OpenAI-shaped tool definition — client.Execute() translates it into
	// Gemini's native functionDeclarations shape before sending it upstream.
	fmt.Println("=== Gemini tool calling (explicit mode) ===")
	resp, err = client.Execute(ctx, gateway.ExecuteRequest{
		Provider:   "gemini",
		Model:      "gemini-3.8-flash",
		WorkloadID: cfg.WorkloadID,
		ProjectID:  cfg.ProjectID,
		AccountID:  cfg.AccountID,
		CustomerID: cfg.CustomerID,
		Messages: []gateway.Message{
			{Role: "user", Content: "What is the weather in Boston?"},
		},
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
		},
	})
	if err != nil {
		if isConnRefused(err) {
			fmt.Printf("Gateway not reachable: %v\n", err)
			os.Exit(0)
		}
		fmt.Printf("Gemini error: %v\n", err)
	} else if len(resp.ToolCalls) > 0 {
		call := resp.ToolCalls[0]
		fmt.Printf("Tool call: %s(%s)\n", call.Name, call.Arguments)
	} else {
		fmt.Printf("No tool call made. Response: %s\n", resp.Content)
	}
}

func isConnRefused(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "connection refused") || strings.Contains(s, "no such host")
}

// loadDotEnv reads KEY=VALUE lines from the named file and calls os.Setenv for each.
// Lines starting with # and blank lines are skipped. Missing file is silently ignored.
// Only sets variables that are not already present in the environment.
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
