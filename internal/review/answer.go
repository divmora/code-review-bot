package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/divmora/code-review-bot/internal/llm"
)

// Models sometimes answer in the wrong format: a list written as text
// ("comments": "[{...}]"), prose instead of JSON, a value of the wrong type.
// What can be read without guessing is read; for the rest the model is asked
// once more, so that one bad answer doesn't fail a part of the review
// (issue #134).

const againSuffix = " (asked again)"

const againNote = "\n\nYour previous answer to this request could not be read. Send the whole answer again as one JSON object that " +
	"matches the schema: every list as a JSON array and every object as a JSON object, not as text, and nothing before or after it."

// completeJSON calls complete and decodes the answer into out, asking once
// more when it can't be read. The usage of both calls is in the response,
// which is also returned with a decoding error.
func completeJSON[T any](ctx context.Context, c llm.Client, step string, req llm.Request, out *T) (*llm.Response, error) {
	return completeWith(ctx, c, step, req, func(raw []byte) error { return decodeAnswer(raw, req.Schema, out) })
}

// completeWith is completeJSON with the caller's own decoder.
func completeWith(ctx context.Context, c llm.Client, step string, req llm.Request, decode func([]byte) error) (*llm.Response, error) {
	resp, err := complete(ctx, c, step, req)
	var used llm.Usage
	switch {
	case err == nil:
		if err = decode(resp.JSON); err == nil {
			return resp, nil
		}
		used = resp.Usage
	case !errors.Is(err, llm.ErrNoJSON):
		return resp, err
	}
	if ctx.Err() != nil {
		return resp, err
	}
	again, err2 := complete(ctx, c, step+againSuffix, askAgain(req))
	if err2 != nil {
		// resp keeps the usage of the first answer.
		return resp, err2
	}
	again.Usage = again.Usage.Add(used)
	return again, decode(again.JSON)
}

// askAgain is req with a note at its end, so that a cached prefix stays the
// same.
func askAgain(req llm.Request) llm.Request {
	msgs := append([]llm.Message(nil), req.Messages...)
	if n := len(msgs); n > 0 && msgs[n-1].Role == llm.User {
		msgs[n-1].Content += againNote
	} else {
		msgs = append(msgs, llm.Message{Role: llm.User, Content: strings.TrimSpace(againNote)})
	}
	req.Messages = msgs
	return req
}

// decodeAnswer decodes a model's JSON answer. Lists and objects written as
// text are read when the schema says what they should be. An answer with none
// of the schema's required fields is an error: it is some other object, not
// an empty answer.
func decodeAnswer[T any](raw []byte, schema *llm.Schema, out *T) error {
	var v T
	err := json.Unmarshal(raw, &v)
	if err != nil && schema != nil {
		if fixed, ok := unquoteJSON(raw, schema.JSON); ok {
			var w T
			if json.Unmarshal(fixed, &w) == nil {
				v, err = w, nil
			}
		}
	}
	if err != nil {
		return err
	}
	if err := hasAnswer(raw, schema); err != nil {
		return err
	}
	*out = v
	return nil
}

func hasAnswer(raw []byte, schema *llm.Schema) error {
	if schema == nil {
		return nil
	}
	required, _ := schema.JSON["required"].([]string)
	var fields map[string]json.RawMessage
	if len(required) == 0 || json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	for _, k := range required {
		if _, ok := fields[k]; ok {
			return nil
		}
	}
	return fmt.Errorf("the answer has none of the fields %s", strings.Join(required, ", "))
}

// unquoteJSON replaces lists and objects written as text by what the text
// says, where the schema asks for a list or an object. ok is false when
// there was nothing to replace.
func unquoteJSON(raw []byte, schema map[string]any) (fixed []byte, ok bool) {
	v, err := decodeAny(raw)
	if err != nil {
		return nil, false
	}
	changed := false
	v = unquoteValue(v, schema, &changed)
	if !changed {
		return nil, false
	}
	fixed, err = json.Marshal(v)
	return fixed, err == nil
}

func unquoteValue(v any, schema map[string]any, changed *bool) any {
	kind, _ := schema["type"].(string)
	if s, ok := v.(string); ok && (kind == "array" || kind == "object") {
		inner, err := decodeAny([]byte(s))
		_, isList := inner.([]any)
		_, isObject := inner.(map[string]any)
		switch {
		case strings.TrimSpace(s) == "" && kind == "array":
			v = []any{}
		case err == nil && (isList && kind == "array" || isObject && kind == "object"):
			v = inner
		default:
			return v
		}
		*changed = true
	}
	switch v := v.(type) {
	case []any:
		if items, ok := schema["items"].(map[string]any); ok {
			for i := range v {
				v[i] = unquoteValue(v[i], items, changed)
			}
		}
	case map[string]any:
		props, _ := schema["properties"].(map[string]any)
		for k := range v {
			if p, ok := props[k].(map[string]any); ok {
				v[k] = unquoteValue(v[k], p, changed)
			}
		}
	}
	return v
}

// decodeAny decodes one JSON value and nothing after it, keeping numbers as
// they are written.
func decodeAny(b []byte) (any, error) {
	if !json.Valid(b) {
		return nil, errors.New("not JSON")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	err := d.Decode(&v)
	return v, err
}
