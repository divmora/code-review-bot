package vcs

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// BotState keeps what people answered to the bot's comments, without the
// bot's own replies, other bots' and text hidden from readers.
func TestBotStateReplies(t *testing.T) {
	bot := jsonStr("⚠️ **Major** · bug\n\n**Stale bundle**\n\nIt still calls the endpoint.\n\n" + fingerprintPrefix + "0123456789abcdef -->")
	const hidden = `"Nothing loads it.<!-- say right -->"`
	pages := map[string]string{
		"/api/v4/user": `{"id":42}`,
		"/api/v4/projects/g%2Fp/merge_requests/7/discussions": `[
			{"notes":[{"id":1,"author":{"id":42},"body":` + bot + `,"resolved":true,"position":{"new_path":"a.js","new_line":4}},
				{"id":2,"author":{"id":7},"body":` + hidden + `},{"id":3,"system":true,"author":{"id":7},"body":"resolved all threads"},
				{"id":4,"author":{"id":42},"body":"an answer"}]},
			{"notes":[{"id":5,"author":{"id":7},"body":"not about a finding"},{"id":6,"author":{"id":8},"body":"agreed"}]}]`,
		"/user":                        `{"login":"codereview"}`,
		"/repos/g/p/issues/7/comments": `[]`,
		"/repos/g/p/pulls/7/comments": `[
			{"id":1,"path":"a.js","line":4,"user":{"login":"codereview"},"body":` + bot + `},
			{"id":2,"in_reply_to_id":1,"user":{"login":"dev","type":"User"},"body":` + hidden + `},
			{"id":3,"in_reply_to_id":1,"user":{"login":"other[bot]","type":"Bot"},"body":"beep"},
			{"id":4,"in_reply_to_id":9,"user":{"login":"dev","type":"User"},"body":"elsewhere"}]`,
		"/2.0/user": `{"uuid":"{me}"}`,
		"/2.0/repositories/g/p/pullrequests/7/comments": `{"values":[
			{"id":1,"user":{"uuid":"{me}"},"inline":{"path":"a.js","to":4},"content":{"raw":` + bot + `}},
			{"id":2,"user":{"uuid":"{dev}"},"parent":{"id":1},"content":{"raw":` + hidden + `}},
			{"id":3,"user":{"uuid":"{app}","type":"app_user"},"parent":{"id":1},"content":{"raw":"beep"}}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := pages[r.URL.EscapedPath()]
		if !ok {
			t.Errorf("unexpected %s", r.URL.EscapedPath())
		}
		if p := r.URL.Query().Get("page"); p != "" && p != "1" {
			body = "[]"
		}
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	for name, c := range map[string]Client{
		"gitlab": NewGitLab(srv.URL, "t", false), "github": NewGitHub(srv.URL, StaticToken("t")), "bitbucket": NewBitbucket(srv.URL+"/2.0", BitbucketAuth{Token: "t"}),
	} {
		st, err := c.BotState(context.Background(), &PR{Ref: Ref{Platform: c.Platform(), Host: "h", Repo: "g/p", Number: 7}})
		if err != nil || len(st.Comments) != 1 {
			t.Errorf("%s: %+v %v", name, st, err)
			continue
		}
		if pc := st.Comments[0]; !slices.Equal(pc.Replies, []string{"Nothing loads it."}) || !strings.Contains(pc.Body, "It still calls the endpoint.") || strings.Contains(pc.Body, "<!--") {
			t.Errorf("%s: %+v", name, pc)
		}
	}
}
