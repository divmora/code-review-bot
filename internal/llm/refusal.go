package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrRefused matches (with errors.Is) a *RefusedError.
var ErrRefused = errors.New("model refused the request")

// RefusedError means the model, or its provider's content filter, declined
// to answer. What it wrote until then is not an answer, also when it parses.
// The same request is refused again, so it is not retryable: another model
// has to answer it.
type RefusedError struct {
	Model      string // client name, e.g. "bedrock:<model-id>"
	StopReason string // as the provider reported it
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("%s: the model refused the request (stop_reason=%s); a fallback model can answer it", e.Model, e.StopReason)
}

// Is makes errors.Is(err, ErrRefused) true.
func (e *RefusedError) Is(target error) bool { return target == ErrRefused }

// Retryable implements the retry check: the same request is refused again.
func (e *RefusedError) Retryable() bool { return false }

// refused returns a *RefusedError for a stop reason that means a refusal:
// "refusal" (Anthropic) or "content_filtered", which is what Bedrock's
// Converse API makes of it.
func refused(name, stop string) error {
	switch strings.ToLower(strings.TrimSpace(stop)) {
	case "refusal", "content_filtered":
		return &RefusedError{Model: name, StopReason: stop}
	}
	return nil
}

// WithRefusalFallback sends a request that c refuses to other. Any other
// failure of c stays a failure.
func WithRefusalFallback(c, other Client) Client {
	return &refusalFallback{Client: c, other: other}
}

type refusalFallback struct {
	Client
	other Client
}

// StructuredMode forwards to the wrapped client.
func (r *refusalFallback) StructuredMode() string { return StructuredMode(r.Client) }

// CachesPrompts forwards to the wrapped client.
func (r *refusalFallback) CachesPrompts() bool { return CachesPrompts(r.Client) }

// SchemaOutsidePrompt forwards to the wrapped client.
func (r *refusalFallback) SchemaOutsidePrompt() bool { return SchemaOutsidePrompt(r.Client) }

func (r *refusalFallback) Complete(ctx context.Context, req Request) (*Response, error) {
	resp, err := r.Client.Complete(ctx, req)
	if err == nil || !errors.Is(err, ErrRefused) || ctx.Err() != nil {
		return resp, err
	}
	resp, err2 := r.other.Complete(ctx, req)
	if err2 != nil {
		return nil, errors.Join(err, fmt.Errorf("%s: %w", r.other.Name(), err2))
	}
	return resp, nil
}
