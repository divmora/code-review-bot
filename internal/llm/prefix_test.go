package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Issue #86: requests of one review share a prefix (Request.Prefix) and ask
// for JSON in the prompt (SchemaInPrompt), so every step starts with the
// same bytes and a prompt cache can serve them.

var sharedReq = Request{
	System:         "sys",
	Prefix:         "<pr>the diff</pr>\n",
	Messages:       []Message{{User, "<task>verify</task>"}},
	Schema:         testSchema,
	SchemaInPrompt: true,
}

func TestPromptMessages(t *testing.T) {
	msgs := sharedReq.promptMessages()
	if len(msgs) != 1 || !strings.HasPrefix(msgs[0].Content, "<pr>the diff</pr>\n<task>verify</task>") ||
		!strings.Contains(msgs[0].Content, "JSON Schema") {
		t.Fatalf("messages = %+v", msgs)
	}
	plain := Request{Messages: []Message{{User, "hi"}}, Schema: testSchema}
	if m := plain.promptMessages(); m[0].Content != "hi" || !plain.nativeSchema() {
		t.Errorf("a plain request changed: %+v", m)
	}
	if sharedReq.nativeSchema() {
		t.Error("SchemaInPrompt still uses the native mechanism")
	}
	if sharedReq.Messages[0].Content != "<task>verify</task>" {
		t.Error("promptMessages modified the request")
	}
}

func TestBedrockSharedPrefix(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDTEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_CONFIG_FILE", "/dev/null")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"output":{"message":{"role":"assistant","content":[{"text":"{\"ok\":true}"}]}},"stopReason":"end_turn",`+
			`"usage":{"inputTokens":10,"outputTokens":2,"totalTokens":512,"cacheReadInputTokens":500,"cacheWriteInputTokens":0}}`)
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		model, mode string
		wantCache   bool
		wantCaches  bool
	}{
		{"amazon.nova-micro-v1:0", "", true, true},
		{"in.moonshotai.kimi-k3.1", "", false, true},
		{"vendor.model-x", "", false, false},
		{"amazon.nova-micro-v1:0", "off", false, false},
	} {
		t.Run(tc.model+"/"+tc.mode, func(t *testing.T) {
			c, err := New(ModelConfig{Provider: "bedrock", Model: tc.model, Region: "us-east-1", BaseURL: srv.URL, MaxRetries: -1, PromptCache: tc.mode}, quiet)
			if err != nil {
				t.Fatal(err)
			}
			if got := CachesPrompts(c); got != tc.wantCaches {
				t.Errorf("CachesPrompts = %v, want %v", got, tc.wantCaches)
			}
			resp, err := c.Complete(context.Background(), sharedReq)
			if err != nil {
				t.Fatal(err)
			}
			if string(resp.JSON) != `{"ok":true}` {
				t.Errorf("json = %s", resp.JSON)
			}
			if body["toolConfig"] != nil {
				t.Error("SchemaInPrompt sent a tool")
			}
			sys, _ := body["system"].([]any)
			if hasCachePoint(sys) >= 0 {
				t.Error("cache point after the system prompt; want it after the prefix only")
			}
			content := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
			if content[0].(map[string]any)["text"] != sharedReq.Prefix {
				t.Errorf("first block is not the prefix: %v", content[0])
			}
			want := -1
			if tc.wantCache {
				want = 1
			}
			if got := hasCachePoint(content); got != want {
				t.Errorf("cache point at %d, want %d", got, want)
			}
			last := content[len(content)-1].(map[string]any)["text"].(string)
			if !strings.HasPrefix(last, "<task>verify</task>") || !strings.Contains(last, "JSON Schema") {
				t.Errorf("last block = %q", last)
			}
		})
	}
}

func TestAnthropicSharedPrefix(t *testing.T) {
	srv := capture(t, 200, `{"model":"claude-x","stop_reason":"end_turn","content":[{"type":"text","text":"{\"ok\":true}"}],"usage":{"input_tokens":5,"output_tokens":2,"cache_read_input_tokens":400}}`,
		func(_ *http.Request, body map[string]any) {
			if body["tools"] != nil || body["tool_choice"] != nil {
				t.Error("SchemaInPrompt sent a tool")
			}
			content := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
			first, second := content[0].(map[string]any), content[1].(map[string]any)
			if first["text"] != sharedReq.Prefix || first["cache_control"] == nil {
				t.Errorf("prefix block = %v", first)
			}
			if !strings.HasPrefix(second["text"].(string), "<task>verify</task>") || second["cache_control"] != nil {
				t.Errorf("task block = %v", second)
			}
		})
	c, err := New(ModelConfig{Provider: "anthropic", Model: "claude-x", APIKey: "k", BaseURL: srv.URL}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Complete(context.Background(), sharedReq)
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.JSON) != `{"ok":true}` || resp.Usage.CachedInputTokens != 400 || !CachesPrompts(c) {
		t.Errorf("resp = %+v", resp)
	}
}

func TestOpenAISharedPrefix(t *testing.T) {
	srv := capture(t, 200, `{"model":"gpt-x","choices":[{"message":{"content":"{\"ok\":true}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":3}}`,
		func(_ *http.Request, body map[string]any) {
			if body["response_format"] != nil {
				t.Error("SchemaInPrompt sent response_format")
			}
			msgs := body["messages"].([]any)
			if sys := msgs[0].(map[string]any)["content"]; sys != "sys" {
				t.Errorf("system = %q; the schema belongs at the end of the user message", sys)
			}
			user := msgs[1].(map[string]any)["content"].(string)
			if !strings.HasPrefix(user, sharedReq.Prefix+"<task>verify</task>") || !strings.Contains(user, "JSON Schema") {
				t.Errorf("user = %q", user)
			}
		})
	t.Setenv("OPENAI_API_KEY", "sk-test")
	c, err := New(ModelConfig{Provider: "openai", Model: "gpt-x", BaseURL: srv.URL + "/v1"}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Complete(context.Background(), sharedReq)
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.JSON) != `{"ok":true}` || !CachesPrompts(c) {
		t.Errorf("resp = %+v", resp)
	}
}
