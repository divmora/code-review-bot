package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// claudeBedrock answers Converse calls the way answer says: a status, a
// message (error) or stop reason and text.
type claudeAnswer struct {
	reject string // ValidationException message
	stop   string
	text   string
}

func claudeServer(t *testing.T, calls *[]map[string]any, answer func(body map[string]any) claudeAnswer) *httptest.Server {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDTEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_CONFIG_FILE", "/dev/null")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body := map[string]any{}
		_ = json.Unmarshal(b, &body)
		body["path"] = r.URL.Path
		*calls = append(*calls, body)
		a := answer(body)
		w.Header().Set("Content-Type", "application/json")
		if a.reject != "" {
			w.Header().Set("X-Amzn-Errortype", "ValidationException")
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": a.reject})
			return
		}
		if a.stop == "" {
			a.stop = "end_turn"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"output":     map[string]any{"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"text": a.text}}}},
			"stopReason": a.stop, "usage": map[string]any{"inputTokens": 5, "outputTokens": 3, "totalTokens": 8},
			"metrics": map[string]any{"latencyMs": 1},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newClaude(t *testing.T, url string, edit func(*ModelConfig)) Client {
	t.Helper()
	cfg := ModelConfig{Provider: "bedrock", Model: "global.anthropic.claude-sonnet-5-6", Region: "us-east-1", BaseURL: url, MaxRetries: -1}
	if edit != nil {
		edit(&cfg)
	}
	c, err := New(cfg, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func at(v any, path ...string) any {
	for _, k := range path {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

var claudeReq = Request{System: "be precise", Messages: []Message{{User, "hi"}}, Schema: &Schema{Name: "x", JSON: map[string]any{
	"type": "object", "required": []string{"ok"},
	"properties": map[string]any{
		"ok":   map[string]any{"type": "boolean"},
		"n":    map[string]any{"type": "integer", "minimum": 1, "maximum": 5},
		"list": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"minimum": map[string]any{"type": "string"}}}},
	},
}}}

func TestClaudeOnBedrockRequest(t *testing.T) {
	var calls []map[string]any
	srv := claudeServer(t, &calls, func(map[string]any) claudeAnswer {
		return claudeAnswer{text: "{\"ok\": true, \"body\": \"use\\n```json\\n{\\\"a\\\": 1}\\n```\"}"}
	})
	c := newClaude(t, srv.URL, func(m *ModelConfig) {
		m.ReasoningEffort, m.ServiceTier, m.RequestFields = "low", "flex", map[string]any{"top_k": 5}
	})
	if !SchemaOutsidePrompt(c) || StructuredMode(c) != "json_schema" {
		t.Error("Claude gets its schema apart from the prompt")
	}
	resp, err := c.Complete(context.Background(), claudeReq)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resp.JSON), `"ok"`) {
		t.Errorf("a code fence inside a value was read as the answer: %s", resp.JSON)
	}
	b := calls[0]
	if len(calls) != 1 || at(b, "outputConfig", "effort") != "low" || at(b, "serviceTier", "type") != "flex" || b["toolConfig"] != nil {
		t.Errorf("calls=%d body=%v", len(calls), b)
	}
	if at(b, "additionalModelRequestFields", "reasoning_effort") != nil || at(b, "additionalModelRequestFields", "top_k") != float64(5) {
		t.Errorf("fields = %v", b["additionalModelRequestFields"])
	}
	if sys, _ := json.Marshal(b["system"]); strings.Contains(string(sys), "JSON Schema") {
		t.Errorf("schema is in the prompt too: %s", sys)
	}
	var schema map[string]any
	text, _ := at(b, "outputConfig", "textFormat", "structure", "jsonSchema", "schema").(string)
	if err := json.Unmarshal([]byte(text), &schema); err != nil || at(b, "outputConfig", "textFormat", "type") != "json_schema" {
		t.Fatalf("schema %q: %v", text, err)
	}
	n, items := at(schema, "properties", "n"), at(schema, "properties", "list", "items")
	if schema["additionalProperties"] != false || at(items, "additionalProperties") != false || at(items, "properties", "minimum", "type") != "string" {
		t.Errorf("schema = %v", schema)
	}
	if at(n, "minimum") != nil || at(n, "description") != "(maximum: 5, minimum: 1)" {
		t.Errorf("n = %v", n)
	}
	if claudeReq.Schema.JSON["additionalProperties"] != nil {
		t.Error("the shared schema was changed")
	}
}

// Every setting a model rejects is left out, and only that one.
func TestClaudeOnBedrockRejections(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(b map[string]any) string // rejection, "" to answer
		calls  int
		mode   string
		check  func(b map[string]any) bool
	}{
		{"effort only as a model field", func(b map[string]any) string {
			if at(b, "outputConfig", "effort") != nil {
				return "outputConfig.effort is not supported for this model"
			}
			return ""
		}, 2, "json_schema", func(b map[string]any) bool {
			return at(b, "additionalModelRequestFields", "output_config", "effort") == "high" && at(b, "serviceTier", "type") == "flex"
		}},
		{"no effort at all", func(b map[string]any) string {
			if at(b, "outputConfig", "effort") != nil || at(b, "additionalModelRequestFields", "output_config") != nil {
				return "The model returned the following errors: unknown variant `high`, expected one of `low`, `medium`"
			}
			return ""
		}, 3, "json_schema", func(b map[string]any) bool { return b["additionalModelRequestFields"] == nil }},
		{"no flex", func(b map[string]any) string {
			if b["serviceTier"] != nil {
				return "The provided service tier is not supported for this model."
			}
			return ""
		}, 2, "json_schema", func(b map[string]any) bool { return at(b, "outputConfig", "effort") == "high" }},
		{"no JSON schema, no forced tool", func(b map[string]any) string {
			if at(b, "outputConfig", "textFormat") != nil {
				return "This model doesn't support the outputConfig.textFormat field"
			}
			if b["toolConfig"] != nil {
				return `The model returned the following errors: tool_choice: type "tool" and "any" are not supported for this model.`
			}
			return ""
		}, 3, "prompt", func(b map[string]any) bool {
			sys, _ := json.Marshal(b["system"])
			return strings.Contains(string(sys), "JSON Schema") && at(b, "outputConfig", "effort") == "high"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []map[string]any
			srv := claudeServer(t, &calls, func(b map[string]any) claudeAnswer {
				return claudeAnswer{reject: tc.answer(b), text: `{"ok": true}`}
			})
			c := newClaude(t, srv.URL, func(m *ModelConfig) { m.ReasoningEffort, m.ServiceTier = "high", "flex" })
			for range 2 { // the second call goes right the first time
				if _, err := c.Complete(context.Background(), claudeReq); err != nil {
					t.Fatal(err)
				}
			}
			if len(calls) != tc.calls+1 || !tc.check(calls[len(calls)-1]) || StructuredMode(c) != tc.mode {
				t.Errorf("calls=%d mode=%s last=%v", len(calls), StructuredMode(c), calls[len(calls)-1])
			}
		})
	}
}

func TestClaudeEffort(t *testing.T) {
	own := map[string]any{"output_config": map[string]any{"effort": "max"}}
	for _, tc := range []struct {
		cfg  ModelConfig
		want string
	}{
		{ModelConfig{}, ""},
		{ModelConfig{ReasoningEffort: "none"}, "low"},
		{ModelConfig{ReasoningEffort: "xhigh"}, "xhigh"},
		{ModelConfig{ReasoningEffort: "low", RequestFields: own}, ""},
	} {
		if got := tc.cfg.claudeEffort(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.cfg, got, tc.want)
		}
	}
	if err := CheckServiceTier("cheap"); err == nil {
		t.Error("unknown service_tier must be rejected")
	}
}

// An answer that couldn't be brought in line with the schema is a bad
// answer, not a model without JSON schema output.
func TestClaudeSchemaUnmet(t *testing.T) {
	var calls []map[string]any
	srv := claudeServer(t, &calls, func(map[string]any) claudeAnswer {
		return claudeAnswer{reject: "The model returned the following errors: output_config.format: the response could not be completed to match the schema"}
	})
	c := newClaude(t, srv.URL, nil)
	if _, err := c.Complete(context.Background(), claudeReq); !errors.Is(err, ErrNoJSON) || len(calls) != 1 || StructuredMode(c) != "json_schema" {
		t.Errorf("err=%v calls=%d mode=%s", err, len(calls), StructuredMode(c))
	}
}

func TestClaudeRefusal(t *testing.T) {
	for _, stop := range []string{"refusal", "content_filtered"} {
		var calls []map[string]any
		srv := claudeServer(t, &calls, func(b map[string]any) claudeAnswer {
			if strings.Contains(b["path"].(string), "claude") {
				return claudeAnswer{stop: stop, text: `{"ok": false}`} // cut off, but it parses
			}
			return claudeAnswer{text: `{"ok": true}`}
		})
		claude := ModelConfig{Provider: "bedrock", Model: "anthropic.claude-haiku-5-5", Region: "us-east-1", BaseURL: srv.URL}
		other := claude
		other.Model = "vendor.model-x"

		alone, err := New(claude, quiet)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := alone.Complete(context.Background(), claudeReq); !errors.Is(err, ErrRefused) || len(calls) != 1 {
			t.Errorf("%s: err=%v calls=%d", stop, err, len(calls))
		}
		chain, err := NewChain([]ModelConfig{claude, other}, quiet)
		if err != nil {
			t.Fatal(err)
		}
		backup, err := New(other, quiet)
		if err != nil {
			t.Fatal(err)
		}
		for name, c := range map[string]Client{"chain": chain, "verifier": WithRefusalFallback(alone, backup)} {
			resp, err := c.Complete(context.Background(), claudeReq)
			if err != nil || string(resp.JSON) != `{"ok": true}` || resp.Model != "vendor.model-x" {
				t.Errorf("%s %s: %+v %v", stop, name, resp, err)
			}
		}
	}
}
