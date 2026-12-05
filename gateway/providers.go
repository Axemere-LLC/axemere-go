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
// call time. "bedrock" and "vertex" derive their upstream region from the
// credential server-side and never use path; their host exists only to
// satisfy the gateway's multi-host auto-policy rule. "azure_openai" has no
// static host — callers must supply ExecuteRequest.TargetHost.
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
	"bytedance":  {host: "ark.cn-beijing.volces.com", path: "/api/v3/chat/completions", format: "openai"},
	"stepfun":    {host: "api.stepfun.com", path: "/v1/chat/completions", format: "openai"},
	"bedrock":    {host: "bedrock-runtime.us-east-1.amazonaws.com", path: "", format: "openai"},
	"vertex":     {host: "us-central1-aiplatform.googleapis.com", path: "", format: "openai"},
	// Azure's own REST shape, not the generic OpenAI-compatible path: the
	// deployment name goes in the path (not "model" in the body, though we
	// still send that too — Azure ignores it) and api-version is a required
	// query parameter the azure_openai connector never adds itself
	// (internal/connectors/azure_openai/connector.go just concatenates
	// host+TargetPath verbatim, no rewriting).
	"azure_openai": {host: "", path: "/openai/deployments/{model}/chat/completions?api-version=2024-12-01-preview", format: "openai"},
}
