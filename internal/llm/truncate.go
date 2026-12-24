package llm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// ErrTruncated matches (with errors.Is) a *TruncatedError.
var ErrTruncated = errors.New("model output truncated at max_tokens")

// TruncatedError means the model stopped because it reached the output
// token limit, so a structured answer (forced tool call or JSON) is cut
// off. Retrying the same request with the same limit fails the same way,
// so it is not retryable: callers raise the limit or send less input.
type TruncatedError struct {
	Model        string // client name, e.g. "bedrock:<model-id>"
	StopReason   string // as the provider reported it
	MaxTokens    int    // output limit of the request
	OutputTokens int    // output tokens used, when reported
	// Retries counts the retries with a higher limit that truncated too.
	Retries int
}

func (e *TruncatedError) Error() string {
	return fmt.Sprintf("%s: output truncated at the max_tokens limit (%d, stop_reason=%s); raise max_tokens/max_tokens_cap or lower review.batch_tokens",
		e.Model, e.MaxTokens, e.StopReason)
}

// Is makes errors.Is(err, ErrTruncated) true.
func (e *TruncatedError) Is(target error) bool { return target == ErrTruncated }

// Retryable implements the retry check: the same request truncates again.
func (e *TruncatedError) Retryable() bool { return false }

// IsTruncation reports whether a provider stop reason means the output
// limit was reached: "max_tokens" (Anthropic, Bedrock), "length" (OpenAI
// and compatible servers) or "MAX_TOKENS" (Gemini).
func IsTruncation(stopReason string) bool {
	switch strings.ToLower(strings.TrimSpace(stopReason)) {
	case "max_tokens", "length":
		return true
	}
	return false
}

// truncated returns a *TruncatedError when a structured request stopped at
// the output limit, else nil. A text answer cut short is still returned
// to the caller, with Response.StopReason telling it so.
func truncated(name string, req Request, defaultMax int, stop string, outTokens int) error {
	if req.Schema == nil || !IsTruncation(stop) {
		return nil
	}
	return &TruncatedError{Model: name, StopReason: stop, MaxTokens: effectiveMax(req, defaultMax), OutputTokens: outTokens}
}

func effectiveMax(req Request, defaultMax int) int {
	if req.MaxTokens > 0 {
		return req.MaxTokens
	}
	return defaultMax
}

// WithLongerOutput retries a request whose output was truncated with twice
// the output limit, up to maxCap, before giving up. defaultMax is the
// limit used when the request sets none. A cap at or below the limit
// turns it off.
func WithLongerOutput(c Client, defaultMax, maxCap int, logger *slog.Logger) Client {
	return &longer{Client: c, defaultMax: defaultMax, maxCap: maxCap, logger: logger}
}

type longer struct {
	Client
	defaultMax, maxCap int
	logger             *slog.Logger
}

// StructuredMode forwards to the wrapped client.
func (l *longer) StructuredMode() string { return StructuredMode(l.Client) }

// CachesPrompts forwards to the wrapped client.
func (l *longer) CachesPrompts() bool { return CachesPrompts(l.Client) }

// SchemaOutsidePrompt forwards to the wrapped client.
func (l *longer) SchemaOutsidePrompt() bool { return SchemaOutsidePrompt(l.Client) }

func (l *longer) Complete(ctx context.Context, req Request) (*Response, error) {
	resp, err := l.Client.Complete(ctx, req)
	limit := effectiveMax(req, l.defaultMax)
	raised := 0
	for isCut(resp, err) && limit < l.maxCap && ctx.Err() == nil {
		next := min(limit*2, l.maxCap)
		l.logger.Warn("llm output truncated; retrying with a higher max_tokens", "model", l.Name(), "max_tokens", limit, "retry_max_tokens", next)
		retry := req
		retry.MaxTokens = next
		r2, err2 := l.Client.Complete(ctx, retry)
		raised++
		if err2 != nil && !errors.Is(err2, ErrTruncated) {
			// The higher limit was rejected (above the model's own
			// maximum) or the call failed: report the truncation.
			l.logger.Warn("llm retry with a higher max_tokens failed", "model", l.Name(), "max_tokens", next, "error", err2)
			break
		}
		req, limit, resp, err = retry, next, r2, err2
	}
	if resp != nil {
		resp.TruncatedRetries = raised
	}
	var te *TruncatedError
	if errors.As(err, &te) {
		te.Retries = raised
	}
	return resp, err
}

func isCut(resp *Response, err error) bool {
	if err != nil {
		return errors.Is(err, ErrTruncated)
	}
	return resp != nil && IsTruncation(resp.StopReason)
}
