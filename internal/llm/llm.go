// Package llm is a small provider-neutral client for chat models.
//
// Every backend (OpenAI and compatible servers, Anthropic, Google Gemini,
// AWS Bedrock) implements Client. Callers pick a backend with a ModelConfig,
// usually parsed from a spec string such as "bedrock:<model-id>" or a named
// profile in the config file, so switching providers is a config change.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Role of a chat message.
type Role string

const (
	User      Role = "user"
	Assistant Role = "assistant"
)

// Message is one chat turn. The system prompt is passed separately.
type Message struct {
	Role    Role
	Content string
}

// Schema asks the model for a JSON object matching a JSON Schema. Each
// backend uses its native mechanism (response_format, forced tool use,
// responseJsonSchema) and the parsed object is returned in Response.JSON.
type Schema struct {
	Name        string
	Description string
	JSON        map[string]any
}

// Request is a single completion request.
type Request struct {
	System      string
	Messages    []Message
	MaxTokens   int      // 0 means the model config default
	Temperature *float64 // nil means the provider default
	Schema      *Schema
	// Prefix is the start of the first user message, shared byte for byte
	// by several requests (the PR and its diff). Providers that take cache
	// markers put one right after it, so the system prompt and the prefix
	// are the cached part and only the rest is new input (issue #86).
	Prefix string
	// SchemaInPrompt asks for Schema with an instruction at the end of the
	// last user message instead of the provider's own mechanism (forced
	// tool, response_format). Requests for different schemas then keep
	// identical prefixes, which prompt caches need; the JSON is parsed from
	// the answer text.
	SchemaInPrompt bool
}

// nativeSchema reports whether the provider's own structured-output
// mechanism should be used.
func (r Request) nativeSchema() bool { return r.Schema != nil && !r.SchemaInPrompt }

// promptMessages returns the messages with Prefix leading the first user
// message and, with SchemaInPrompt, the schema instruction ending the last
// user message. Providers that place cache markers inside the prefix
// build their blocks themselves.
func (r Request) promptMessages() []Message {
	return r.withSchemaText(r.withPrefix(r.Messages))
}

func (r Request) withPrefix(msgs []Message) []Message {
	if r.Prefix == "" {
		return msgs
	}
	out := append([]Message(nil), msgs...)
	for i, m := range out {
		if m.Role == User {
			out[i].Content = r.Prefix + m.Content
			return out
		}
	}
	return append([]Message{{Role: User, Content: r.Prefix}}, out...)
}

func (r Request) withSchemaText(msgs []Message) []Message {
	if r.Schema == nil || !r.SchemaInPrompt {
		return msgs
	}
	out := append([]Message(nil), msgs...)
	for i := len(out) - 1; i >= 0; i-- {
		if out[i].Role == User {
			out[i].Content += schemaInstruction(r.Schema)
			return out
		}
	}
	return append(out, Message{Role: User, Content: strings.TrimSpace(schemaInstruction(r.Schema))})
}

// Usage reports token counts when the provider returns them.
type Usage struct {
	InputTokens  int // all prompt tokens, including cache hits
	OutputTokens int
	// CachedInputTokens is the part of InputTokens served from a prompt
	// cache (billed at a lower rate), when the provider reports it.
	CachedInputTokens int
	// CacheWriteInputTokens is the part of InputTokens written to a prompt
	// cache, when the provider reports it. Some providers bill it above the
	// plain input rate (Bedrock: 1.25x).
	CacheWriteInputTokens int
}

// Add returns the sum of u and o.
func (u Usage) Add(o Usage) Usage {
	return Usage{
		InputTokens:           u.InputTokens + o.InputTokens,
		OutputTokens:          u.OutputTokens + o.OutputTokens,
		CachedInputTokens:     u.CachedInputTokens + o.CachedInputTokens,
		CacheWriteInputTokens: u.CacheWriteInputTokens + o.CacheWriteInputTokens,
	}
}

// Response is a completion result.
type Response struct {
	Text       string
	JSON       json.RawMessage // set when Request.Schema was given
	Model      string
	StopReason string
	Usage      Usage
	// TruncatedRetries counts requests that hit the output limit before
	// this answer and were sent again with a higher one (see
	// WithLongerOutput).
	TruncatedRetries int
}

// Client is implemented by every provider.
type Client interface {
	// Name identifies the client in logs, e.g. "openai:gpt-x".
	Name() string
	Complete(ctx context.Context, req Request) (*Response, error)
}

// StructuredReporter is implemented by clients that can tell how they ask
// for JSON output: "json_schema", "json_object", "forced_tool" or
// "prompt" (schema in the prompt, JSON parsed from the text). Bedrock
// starts with json_schema (Claude) or forced_tool and switches when a model
// rejects it, so the answer can change after the first request.
type StructuredReporter interface {
	StructuredMode() string
}

// StructuredMode returns c's structured-output mode, or "" when unknown.
func StructuredMode(c Client) string {
	if r, ok := c.(StructuredReporter); ok {
		return r.StructuredMode()
	}
	return ""
}

// SchemaReporter is implemented by clients that send the schema apart from
// the prompt and whose model starts a new prompt cache when it changes
// (Claude on Bedrock). Steps with different schemas then can't share a
// prompt prefix, and a schema in the prompt gives up the provider's check.
type SchemaReporter interface {
	SchemaOutsidePrompt() bool
}

// SchemaOutsidePrompt reports whether c is such a client; false when it
// cannot tell.
func SchemaOutsidePrompt(c Client) bool {
	r, ok := c.(SchemaReporter)
	return ok && r.SchemaOutsidePrompt()
}

// PromptCacher is implemented by clients that know whether their model
// caches prompts, on its own or through the cache markers the client
// sends. The review engine lays its prompts out around a shared prefix
// only for such models: without a cache, repeating the diff in every step
// only adds input.
type PromptCacher interface {
	CachesPrompts() bool
}

// CachesPrompts reports whether c's model caches prompts; false when the
// client cannot tell.
func CachesPrompts(c Client) bool {
	if p, ok := c.(PromptCacher); ok {
		return p.CachesPrompts()
	}
	return false
}

// APIError is an HTTP-level failure from a provider.
type APIError struct {
	Provider   string
	StatusCode int
	Body       string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	body := e.Body
	if len(body) > 500 {
		body = body[:500] + "…"
	}
	return fmt.Sprintf("%s: HTTP %d: %s", e.Provider, e.StatusCode, body)
}

// Retryable reports whether the request may succeed if sent again.
func (e *APIError) Retryable() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode == 408 || e.StatusCode == 409 || e.StatusCode >= 500
}

// ErrNoJSON means the model did not return a parseable JSON object.
var ErrNoJSON = errors.New("model response contained no JSON object")

// IsRetryable reports whether err is worth retrying on the same provider.
func IsRetryable(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Retryable()
	}
	var re interface{ Retryable() bool }
	if errors.As(err, &re) {
		return re.Retryable()
	}
	// Network errors and timeouts (but not caller cancellation).
	if errors.Is(err, context.Canceled) {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || isNetErr(err)
}
