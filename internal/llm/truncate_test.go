package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestIsTruncation(t *testing.T) {
	for _, s := range []string{"max_tokens", "length", "MAX_TOKENS"} {
		if !IsTruncation(s) {
			t.Errorf("%q should be a truncation", s)
		}
	}
	for _, s := range []string{"", "end_turn", "tool_use", "stop", "STOP", "model_context_window_exceeded"} {
		if IsTruncation(s) {
			t.Errorf("%q is not a truncation", s)
		}
	}
}

// sequence serves the given replies in order and records request bodies.
func sequence(t *testing.T, replies ...string) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		n := len(bodies)
		bodies = append(bodies, body)
		mu.Unlock()
		reply := replies[min(n, len(replies)-1)]
		status := 200
		if strings.HasPrefix(reply, "400 ") {
			status, reply = 400, reply[4:]
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies
}

func TestAnthropicTruncatedToolCallRetriedWithHigherLimit(t *testing.T) {
	cut := `{"model":"claude-x","stop_reason":"max_tokens","content":[{"type":"tool_use","name":"result","input":{}}],"usage":{"input_tokens":5,"output_tokens":8192}}`
	ok := `{"model":"claude-x","stop_reason":"tool_use","content":[{"type":"tool_use","name":"result","input":{"ok":true}}],"usage":{"input_tokens":5,"output_tokens":9000}}`
	srv, bodies := sequence(t, cut, ok)
	c, err := New(ModelConfig{Provider: "anthropic", Model: "claude-x", APIKey: "k", BaseURL: srv.URL}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Complete(context.Background(), Request{Messages: []Message{{User, "hi"}}, Schema: testSchema})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.JSON) != `{"ok":true}` || resp.TruncatedRetries != 1 {
		t.Errorf("resp = %+v", resp)
	}
	if len(*bodies) != 2 || (*bodies)[0]["max_tokens"] != 8192.0 || (*bodies)[1]["max_tokens"] != 16384.0 {
		t.Errorf("max_tokens per call: want 8192 then 16384, got %d calls %v", len(*bodies), *bodies)
	}
}

func TestTruncatedAtCapIsAnError(t *testing.T) {
	cut := `{"model":"claude-x","stop_reason":"max_tokens","content":[{"type":"tool_use","name":"result","input":{}}],"usage":{"input_tokens":5,"output_tokens":100}}`
	srv, bodies := sequence(t, cut)
	c, err := New(ModelConfig{Provider: "anthropic", Model: "claude-x", APIKey: "k", BaseURL: srv.URL, MaxTokens: 100, MaxTokensCap: 300}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Complete(context.Background(), Request{Messages: []Message{{User, "hi"}}, Schema: testSchema})
	var te *TruncatedError
	if !errors.As(err, &te) || !errors.Is(err, ErrTruncated) {
		t.Fatalf("want a truncation error, got %v", err)
	}
	// 100 -> 200 -> 300 (capped), then give up; never retried by WithRetry.
	if len(*bodies) != 3 || te.MaxTokens != 300 || te.Retries != 2 || te.StopReason != "max_tokens" {
		t.Errorf("calls=%d err=%+v", len(*bodies), te)
	}
	if !strings.Contains(err.Error(), "max_tokens") || IsRetryable(err) {
		t.Errorf("err = %v (retryable=%v)", err, IsRetryable(err))
	}
}

func TestOpenAILengthIsTruncatedNotInnerObject(t *testing.T) {
	// The cut-off JSON still holds a complete inner object, which
	// ExtractJSON alone would return as the answer.
	cut := `{"choices":[{"message":{"content":"{\"files\":[{\"path\":\"a.go\",\"summary\":\"x\"},{\"pa"},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":50}}`
	srv, bodies := sequence(t, cut)
	c, err := New(ModelConfig{Provider: "openai", Model: "gpt-x", APIKey: "k", BaseURL: srv.URL, MaxTokens: 50, MaxTokensCap: 50}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Complete(context.Background(), Request{Messages: []Message{{User, "hi"}}, Schema: testSchema})
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("want ErrTruncated, got %v", err)
	}
	if len(*bodies) != 1 {
		t.Errorf("cap == max_tokens turns the retry off; calls = %d", len(*bodies))
	}
}

func TestGeminiMaxTokens(t *testing.T) {
	srv, _ := sequence(t, `{"candidates":[{"content":{"parts":[{"text":"{\"ok\":"}]},"finishReason":"MAX_TOKENS"}]}`)
	c, err := New(ModelConfig{Provider: "gemini", Model: "gemini-x", APIKey: "g", BaseURL: srv.URL, MaxTokensCap: -1}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Complete(context.Background(), Request{Messages: []Message{{User, "hi"}}, Schema: testSchema}); !errors.Is(err, ErrTruncated) {
		t.Fatalf("want ErrTruncated, got %v", err)
	}
}

func TestHigherLimitRejectedKeepsTruncation(t *testing.T) {
	cut := `{"choices":[{"message":{"content":"{\"ok\":"},"finish_reason":"length"}]}`
	srv, bodies := sequence(t, cut, `400 {"error":{"message":"max_tokens is too large"}}`)
	c, err := New(ModelConfig{Provider: "openai", Model: "gpt-x", APIKey: "k", BaseURL: srv.URL, MaxRetries: -1}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Complete(context.Background(), Request{Messages: []Message{{User, "hi"}}, Schema: testSchema})
	var te *TruncatedError
	if !errors.As(err, &te) || te.MaxTokens != 8192 {
		t.Fatalf("want the original truncation, got %v", err)
	}
	if len(*bodies) != 2 {
		t.Errorf("calls = %d, want 2", len(*bodies))
	}
}

func TestTextTruncationReturnsAnswer(t *testing.T) {
	srv, bodies := sequence(t,
		`{"choices":[{"message":{"content":"partial"},"finish_reason":"length"}]}`,
		`{"choices":[{"message":{"content":"full answer"},"finish_reason":"stop"}]}`)
	c, err := New(ModelConfig{Provider: "openai", Model: "gpt-x", APIKey: "k", BaseURL: srv.URL}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Complete(context.Background(), Request{Messages: []Message{{User, "hi"}}, MaxTokens: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "full answer" || resp.TruncatedRetries != 1 || (*bodies)[1]["max_completion_tokens"] != 2000.0 {
		t.Errorf("resp = %+v bodies = %v", resp, *bodies)
	}
}

func TestBedrockMaxTokensStopReason(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDTEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_CONFIG_FILE", "/dev/null")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"output":{"message":{"role":"assistant","content":[{"toolUse":{"toolUseId":"t1","name":"result","input":{}}}]}},"stopReason":"max_tokens","usage":{"inputTokens":9,"outputTokens":8192,"totalTokens":8201},"metrics":{"latencyMs":1}}`)
	}))
	t.Cleanup(srv.Close)
	c, err := New(ModelConfig{Provider: "bedrock", Model: "vendor.model-x", Region: "us-east-1", BaseURL: srv.URL, MaxRetries: -1}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Complete(context.Background(), Request{Messages: []Message{{User, "hi"}}, Schema: testSchema})
	var te *TruncatedError
	if !errors.As(err, &te) || te.Model != "bedrock:vendor.model-x" || te.OutputTokens != 8192 {
		t.Fatalf("want a truncation error, got %v", err)
	}
	if calls != 2 { // 8192, then 16384
		t.Errorf("calls = %d, want 2", calls)
	}
}
