package gateway

// providerRoute maps a provider name to its upstream host, canonical path,
// and request-body format.
type providerRoute struct {
	host   string
	path   string
	format string // "openai", "anthropic", or "gemini" — see buildRequest
}

// providerRoutes is the static routing table for all supported providers.
// For "gemini"/"google", the path contains {model} which is replaced at
// call time. "bedrock", "vertex", and "custom" derive their real upstream
// server-side from the credential and never use path; their host exists
// only to satisfy the gateway's multi-host auto-policy rule ("custom"'s is
// a pure placeholder — there's no real host to pick the way bedrock/vertex
// pick a representative region). "azure_openai" has no static host at all
// — callers must supply ExecuteRequest.TargetHost.
//
// format controls how buildRequest shapes action.params: "anthropic" and
// "gemini" need provider-native bodies (system-prompt extraction, "contents"
// instead of "messages"); every openai_compat provider shares plain OpenAI
// chat-completion shape, same as "openai" itself.
var providerRoutes = map[string]providerRoute{
	"openai":     {host: "api.openai.com", path: "/v1/chat/completions", format: "openai"},
	"anthropic":  {host: "api.anthropic.com", path: "/v1/messages", format: "anthropic"},
	"gemini":     {host: "generativelanguage.googleapis.com", path: "/v1beta/models/{model}:generateContent", format: "gemini"},
	"google":     {host: "generativelanguage.googleapis.com", path: "/v1beta/models/{model}:generateContent", format: "gemini"},
	"cohere":     {host: "api.cohere.com", path: "/v2/chat", format: "openai"},
	"mistral":    {host: "api.mistral.ai", path: "/v1/chat/completions", format: "openai"},
	"groq":       {host: "api.groq.com", path: "/openai/v1/chat/completions", format: "openai"},
	"deepseek":   {host: "api.deepseek.com", path: "/v1/chat/completions", format: "openai"},
	"together":   {host: "api.together.ai", path: "/v1/chat/completions", format: "openai"},
	"minimax":    {host: "api.minimax.io", path: "/v1/chat/completions", format: "openai"},
	"moonshot":   {host: "api.moonshot.ai", path: "/v1/chat/completions", format: "openai"},
	"zhipu":      {host: "api.z.ai", path: "/api/paas/v4/chat/completions", format: "openai"},
	"xai":        {host: "api.x.ai", path: "/v1/chat/completions", format: "openai"},
	"perplexity": {host: "api.perplexity.ai", path: "/chat/completions", format: "openai"},
	"openrouter": {host: "openrouter.ai", path: "/api/v1/chat/completions", format: "openai"},
	"nvidia-nim": {host: "integrate.api.nvidia.com", path: "/v1/chat/completions", format: "openai"},
	"upstage":    {host: "api.upstage.ai", path: "/v1/chat/completions", format: "openai"},
	"fireworks":  {host: "api.fireworks.ai", path: "/inference/v1/chat/completions", format: "openai"},
	"qwen":       {host: "dashscope-intl.aliyuncs.com", path: "/v1/chat/completions", format: "openai"},
	"stepfun":    {host: "api.stepfun.com", path: "/v1/chat/completions", format: "openai"},
	"bedrock":    {host: "bedrock-runtime.us-east-1.amazonaws.com", path: "", format: "openai"},
	// The 5 regional hosts this used to carry were removed from the MVGC
	// registry 2026-12-03 (mvgc#632): every one of them 404s for every
	// Gemini generation. aiplatform.googleapis.com (no region prefix) is
	// the only host that's ever actually live.
	"vertex": {host: "aiplatform.googleapis.com", path: "", format: "openai"},
	// Azure's own REST shape, not the generic OpenAI-compatible path: the
	// deployment name goes in the path (not "model" in the body, though we
	// still send that too — Azure ignores it) and api-version is a required
	// query parameter the azure_openai connector never adds itself
	// (internal/connectors/azure_openai/connector.go just concatenates
	// host+TargetPath verbatim, no rewriting).
	"azure_openai": {host: "", path: "/openai/deployments/{model}/chat/completions?api-version=2024-12-01-preview", format: "openai"},
	// BYOC/catalog routing (mvgc's DynamicConnector). Like bedrock/vertex,
	// the real destination is resolved server-side from the credential
	// (connector_id "custom:<id>"), not from anything in this table —
	// host is a pure placeholder (matching the registry's own Hosts[0])
	// and path is never read. format: "openai" is just the default body
	// shape; a caller whose custom endpoint needs something else can
	// already override any field via ExecuteRequest.Params.
	"custom": {host: "custom.proxy.mvgc.internal", path: "", format: "openai"},
}
