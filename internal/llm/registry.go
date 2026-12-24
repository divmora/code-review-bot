package llm

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// ModelConfig selects and configures one model on one provider.
type ModelConfig struct {
	// Provider is a registered provider name: openai, anthropic, gemini,
	// bedrock, azure, ollama, openrouter, groq, deepseek, mistral, xai,
	// together, litellm, or openai-compatible.
	Provider string `yaml:"provider" json:"provider"`
	Model    string `yaml:"model" json:"model"`

	// APIKey is used as-is. APIKeyEnv names an env var to read it from.
	// When both are empty the provider's conventional env var is used
	// (OPENAI_API_KEY, ANTHROPIC_API_KEY, GEMINI_API_KEY, ...).
	APIKey    string `yaml:"api_key,omitempty" json:"api_key,omitempty"`
	APIKeyEnv string `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`

	// BaseURL overrides the provider endpoint (proxies, self-hosted
	// gateways, Azure resource URLs, Ollama hosts).
	BaseURL string            `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`

	// Bedrock: AWS region and optional shared-config profile. Credentials
	// come from the standard AWS chain (env, SSO, IRSA, instance role).
	Region     string `yaml:"region,omitempty" json:"region,omitempty"`
	AWSProfile string `yaml:"aws_profile,omitempty" json:"aws_profile,omitempty"`

	MaxTokens int `yaml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
	// MaxTokensCap bounds the retries of a truncated answer: a call that
	// stops at its output limit is sent again with twice the limit, up to
	// this cap. 0 means twice MaxTokens; a value at or below MaxTokens
	// turns the retry off.
	MaxTokensCap int           `yaml:"max_tokens_cap,omitempty" json:"max_tokens_cap,omitempty"`
	Temperature  *float64      `yaml:"temperature,omitempty" json:"temperature,omitempty"`
	Timeout      time.Duration `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	MaxRetries   int           `yaml:"max_retries,omitempty" json:"max_retries,omitempty"`

	// StructuredOutput controls how JSON output is requested from
	// OpenAI-compatible servers: "json_schema", "json_object" or "prompt".
	// Empty picks a default per provider. Other providers ignore it.
	StructuredOutput string `yaml:"structured_output,omitempty" json:"structured_output,omitempty"`

	// PromptCache controls the prompt-cache markers sent with each request:
	// "off" sends none, "system" marks the end of the system prompt (and
	// the tool schema before it) as cacheable, and "auto" (the default)
	// picks what the provider supports: on Bedrock, "system" for Amazon
	// Nova and Anthropic Claude models and nothing for the rest. Only the marked prefix is meant to be written to the cache;
	// the per-call diff after it should be billed as plain input. Providers
	// without markers ignore it. See issue #86.
	PromptCache string `yaml:"prompt_cache,omitempty" json:"prompt_cache,omitempty"`

	// ReasoningEffort asks a reasoning model to think less or more: none,
	// low, medium, high, xhigh or max. Empty leaves the provider default
	// (Kimi K3/K3.1 on Bedrock default to max). Bedrock sends it as
	// output_config.effort to Claude (which has no "none": it gets low)
	// and as additionalModelRequestFields.reasoning_effort to the rest,
	// OpenAI-compatible providers as reasoning_effort; Anthropic and Gemini
	// ignore it. Bedrock does not reject unknown values, so they are
	// checked here.
	ReasoningEffort string `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`

	// ServiceTier is the Bedrock service tier: default, priority, flex
	// (cheaper and slower) or reserved. Empty sends none. A model that
	// doesn't take the tier is called on the default one, with a warning.
	// Other providers ignore it.
	ServiceTier string `yaml:"service_tier,omitempty" json:"service_tier,omitempty"`

	// RequestFields are extra provider-specific request fields, merged into
	// Bedrock's additionalModelRequestFields or the top level of an
	// OpenAI-compatible request body. Operator config only.
	RequestFields map[string]any `yaml:"request_fields,omitempty" json:"request_fields,omitempty"`
}

var reasoningEfforts = []string{"none", "low", "medium", "high", "xhigh", "max"}

// CheckReasoningEffort reports an unknown reasoning_effort value.
func CheckReasoningEffort(s string) error {
	if s == "" || slices.Contains(reasoningEfforts, s) {
		return nil
	}
	return fmt.Errorf("reasoning_effort %q: want one of %s", s, strings.Join(reasoningEfforts, ", "))
}

var serviceTiers = []string{"default", "priority", "flex", "reserved"}

// CheckServiceTier reports an unknown service_tier value.
func CheckServiceTier(s string) error {
	if s == "" || slices.Contains(serviceTiers, s) {
		return nil
	}
	return fmt.Errorf("service_tier %q: want one of %s", s, strings.Join(serviceTiers, ", "))
}

// extraFields returns RequestFields plus reasoning_effort (which
// request_fields may override), or nil when there are none.
func (c ModelConfig) extraFields() map[string]any {
	if c.ReasoningEffort == "" && len(c.RequestFields) == 0 {
		return nil
	}
	out := map[string]any{}
	if c.ReasoningEffort != "" {
		out["reasoning_effort"] = c.ReasoningEffort
	}
	for k, v := range c.RequestFields {
		out[k] = v
	}
	return out
}

// Prompt cache modes (ModelConfig.PromptCache).
const (
	PromptCacheAuto   = "auto"
	PromptCacheOff    = "off"
	PromptCacheSystem = "system"
)

// CheckPromptCache reports an unknown prompt_cache value.
func CheckPromptCache(s string) error {
	_, err := promptCacheMode(s)
	return err
}

// promptCacheMode returns the normalized mode, or an error for an unknown one.
func promptCacheMode(s string) (string, error) {
	switch m := strings.ToLower(strings.TrimSpace(s)); m {
	case "":
		return PromptCacheAuto, nil
	case PromptCacheAuto, PromptCacheOff, PromptCacheSystem:
		return m, nil
	default:
		return "", fmt.Errorf("prompt_cache %q: want off, system or auto", s)
	}
}

// ParseSpec parses "provider:model". Only the first colon separates, so
// model IDs that contain colons (Bedrock versions, Ollama tags) are kept
// intact: "bedrock:anthropic.claude-x-v1:0", "ollama:qwen2.5-coder:14b".
func ParseSpec(spec string) (ModelConfig, error) {
	p, m, ok := strings.Cut(strings.TrimSpace(spec), ":")
	if !ok || p == "" || m == "" {
		return ModelConfig{}, fmt.Errorf("model spec %q: want provider:model (providers: %s)", spec, strings.Join(Providers(), ", "))
	}
	return ModelConfig{Provider: strings.ToLower(p), Model: m}, nil
}

// String is the spec form "provider:model".
func (c ModelConfig) String() string { return c.Provider + ":" + c.Model }

// Factory builds a client for a model config.
type Factory func(cfg ModelConfig, logger *slog.Logger) (Client, error)

var (
	mu        sync.RWMutex
	factories = map[string]Factory{}
)

// Register adds a provider. Use it to plug in backends that are not
// built in; built-ins register themselves in init functions.
func Register(name string, f Factory) {
	mu.Lock()
	defer mu.Unlock()
	factories[strings.ToLower(name)] = f
}

// Providers lists registered provider names.
func Providers() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(factories))
	for k := range factories {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// New builds a client with retries for one model config. A truncated
// answer is retried with a higher output limit (see WithLongerOutput).
func New(cfg ModelConfig, logger *slog.Logger) (Client, error) {
	if logger == nil {
		logger = slog.Default()
	}
	mu.RLock()
	f, ok := factories[strings.ToLower(cfg.Provider)]
	mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown provider %q (available: %s)", cfg.Provider, strings.Join(Providers(), ", "))
	}
	if cfg.Model == "" {
		return nil, fmt.Errorf("provider %s: model is required", cfg.Provider)
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 5 * time.Minute
	}
	if cfg.MaxTokens == 0 {
		cfg.MaxTokens = 8192
	}
	pc, err := promptCacheMode(cfg.PromptCache)
	if err != nil {
		return nil, fmt.Errorf("provider %s: %w", cfg.Provider, err)
	}
	cfg.PromptCache = pc
	if err := CheckReasoningEffort(cfg.ReasoningEffort); err != nil {
		return nil, fmt.Errorf("provider %s: %w", cfg.Provider, err)
	}
	if err := CheckServiceTier(cfg.ServiceTier); err != nil {
		return nil, fmt.Errorf("provider %s: %w", cfg.Provider, err)
	}
	c, err := f(cfg, logger)
	if err != nil {
		return nil, fmt.Errorf("provider %s: %w", cfg.Provider, err)
	}
	retries := cfg.MaxRetries
	if retries == 0 {
		retries = 3
	}
	if retries < 0 {
		retries = 0
	}
	maxCap := cfg.MaxTokensCap
	if maxCap == 0 {
		maxCap = 2 * cfg.MaxTokens
	}
	return WithLongerOutput(WithRetry(c, retries, logger), cfg.MaxTokens, maxCap, logger), nil
}

// NewChain builds a primary client with ordered fallbacks. If the primary
// fails after its retries, the next model is tried, and so on.
func NewChain(cfgs []ModelConfig, logger *slog.Logger) (Client, error) {
	if len(cfgs) == 0 {
		return nil, errors.New("no model configured: set CODEREVIEW_MODEL (e.g. openai:<model>) or `model:` in the config file")
	}
	var clients []Client
	for _, c := range cfgs {
		cl, err := New(c, logger)
		if err != nil {
			return nil, err
		}
		clients = append(clients, cl)
	}
	if len(clients) == 1 {
		return clients[0], nil
	}
	return &fallback{clients: clients, logger: logger}, nil
}

// resolveKey returns the API key from config or the env vars, in order.
func resolveKey(cfg ModelConfig, envs ...string) string {
	if cfg.APIKey != "" {
		return cfg.APIKey
	}
	if cfg.APIKeyEnv != "" {
		return os.Getenv(cfg.APIKeyEnv)
	}
	for _, e := range envs {
		if v := os.Getenv(e); v != "" {
			return v
		}
	}
	return ""
}

func isNetErr(err error) bool {
	var ne net.Error
	return errors.As(err, &ne)
}

// Known reports whether a provider is registered.
func Known(provider string) bool {
	mu.RLock()
	defer mu.RUnlock()
	_, ok := factories[strings.ToLower(provider)]
	return ok
}
