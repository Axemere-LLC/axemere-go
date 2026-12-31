# Changelog

All notable changes to the Axemere Go SDK are documented here.

Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
Versioning follows [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Fixed
- An OpenAI-format `message.content`/`delta.content` that's a list of typed blocks (reasoning
  models, e.g. `mistral-large-latest`, send `{"type": "thinking", ...}` alongside
  `{"type": "text", ...}`) failed its `.(string)` type assertion and silently resolved to an
  empty string — dropping all visible output for both buffered and streaming calls, with no
  error. Now extracts and concatenates only `{"type": "text", ...}` blocks, matching how the
  `anthropic`/`cohere` branches already handled block-shaped content.

---

## [2.0.0] - 2026-12-30

### Changed
- Version synchronized with the Python and Node SDKs at `v2.0.0` — all three support identical
  functionality, and version numbers will be kept in sync going forward.
- **BREAKING:** the import path changes to `github.com/Axemere-LLC/axemere-go/v2/gateway` (was
  `github.com/Axemere-LLC/axemere-go/gateway`). Required by Go's own semantic import versioning
  the moment a module reaches a major version ≥ 2 — not a stylistic choice. Existing code pinned
  to v0.x/v1.x keeps resolving exactly as before and needs no change; only upgrading to v2.0.0
  requires updating the import.

### Fixed
- `vertex`'s host was the regional `us-central1-aiplatform.googleapis.com`, which the gateway
  removed from its own registry (404s for every Gemini generation) — now the correct
  `aiplatform.googleapis.com`.

### Removed
- `bytedance` was never actually added to the gateway's provider registry — every call to it was
  routing to a provider the gateway doesn't recognize. Removed from the provider table.

### Added
- `ExecuteResponse.LabelsDropped` and the final `StreamChunk.LabelsDropped` now report when the
  gateway drops attribution labels (over the per-call cap, or invalid), with a warning logged via
  `log/slog`.
- `custom` provider support (BYOC/catalog routing) — needs no `TargetHost`, matching
  `bedrock`/`vertex`; the real destination is resolved server-side from the credential.
- `QuotaExceededError.Code` — `"no_subscription"` (the organization has no active subscription,
  or a trial ran out of capacity) or `"rate_limited"` (an actual usage-based limit), when the
  gateway sends one.

---

## [0.3.1] - 2026-12-05

### Fixed
- Cohere now fully supports tool calling — the upstream gateway fix landed, closing the gap called
  out in the 0.3.0 Known Issues.

---

## [0.3.0] - 2026-12-04

### Added
- One consistent way to use tool/function calling with every provider — OpenAI, Anthropic,
  Gemini, Bedrock, Vertex, and Cohere all return the same normalized `ToolCalls` list, so you
  write your integration once instead of per provider.
- Write your tool definitions once, in the standard OpenAI format, and use them with Anthropic
  and Gemini too — no more hand-converting schemas per provider.

### Fixed
- Azure OpenAI, Gemini, and Cohere requests all work correctly again.
- Fixed a Gemini error when combining tool calling with `tool_choice`.
- Anthropic responses with multiple content blocks (e.g. extended thinking) no longer silently
  drop part of the reply.

### Known Issues
- Cohere tool calling isn't available yet in explicit mode — this depends on an upstream gateway
  fix and will land in a future release. Plain-text Cohere requests are unaffected.

---

## [0.2.0] - 2026-08-12

### Fixed
- Requests to `minimax` no longer fail — its upstream host and path were incorrect (`api.minimax.chat` + legacy native path → `api.minimax.io` + `/v1/chat/completions`).
- `anthropic` requests no longer silently return empty content and zero metering — `max_tokens` is now sent automatically (Anthropic rejects requests that omit it), and `system`-role messages are moved out of `messages` into Anthropic's separate `system` field. Upstream provider errors (e.g. a rejected request) are now surfaced as a `GatewayError` instead of reading as an empty success.

### Added
- Support for six previously-missing providers: `azure_openai`, `qwen`, `bytedance`, `stepfun`, `bedrock`, `vertex`.
- `ExecuteRequest.TargetHost` overrides the provider's registry host — required for `azure_openai`, which has no default host.

### Changed
- Internal request labeling (`action.type`) is now consistently `"ai.infer"` for all provider requests (was `"http"`).

---

## [0.1.7] - 2026-07-03

### Fixed
- README now links to the Go-specific docs page (`/docs/sdks/go`) instead of the generic docs root.

---

## [0.1.6] - 2026-06-25

### Added
- `gateway.Client` with `Execute()` and `Stream()` methods for the Axemere AI Gateway Action API (`/v1/actions:execute`), supporting OpenAI-compatible, Anthropic, and Gemini providers.
- `gateway.NewConfig()` reads all settings from `AXEMERE_*` environment variables with functional option overrides (`WithGatewayToken()`, `WithDefaultProvider()`, etc.).
- Proxy mode URL builder (`Config.ProxyURL()`) that produces a drop-in base URL for provider SDKs such as the official Go OpenAI or Anthropic clients.
- `Stream()` returns a `<-chan StreamChunk` channel; the final chunk carries the record ID and metering data from the gateway.
- Per-request and config-level attribution fields (`WorkloadID`, `ProjectID`, `AccountID`, `CustomerID`, `Labels`) forwarded to the gateway for cost allocation and reporting.
- Typed errors (`*PolicyDeniedError`, `*QuotaExceededError`, `*GatewayTimeoutError`) implementing `errors.Is`/`errors.As` unwrapping so callers can match on each failure mode.
- Server-sent event streaming with a 1 MB scanner buffer to handle large provider payloads without truncation.
- Support for 20+ providers via proxy mode: openai, anthropic, gemini, cohere, mistral, groq, deepseek, together, fireworks, perplexity, openrouter, xai, nvidia-nim, upstage, moonshot, minimax, zhipu, and more.
- Requires Go 1.24 or later.

### Fixed
- `gateway`: `Execute()` now correctly extracts response content and model from `result.body` (the gateway's standard response shape) instead of a `provider_response` top-level field that the gateway does not emit.

[Unreleased]: https://github.com/Axemere-LLC/axemere-go/compare/v2.0.0...HEAD
[2.0.0]: https://github.com/Axemere-LLC/axemere-go/compare/v0.3.1...v2.0.0
[0.3.1]: https://github.com/Axemere-LLC/axemere-go/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/Axemere-LLC/axemere-go/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/Axemere-LLC/axemere-go/compare/v0.1.7...v0.2.0
[0.1.7]: https://github.com/Axemere-LLC/axemere-go/compare/v0.1.6...v0.1.7
[0.1.6]: https://github.com/Axemere-LLC/axemere-go/releases/tag/v0.1.6
