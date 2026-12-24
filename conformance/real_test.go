package conformance

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"io"
)

func TestRealModel(t *testing.T) {
	stream := `data: {"choices":[{"delta":{"content":"I look"}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"read","arguments":"{\"path\""}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":":\"a.md\"}"}}]}}]}

data: {"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":30}}}

data: [DONE]
`
	whole := `{"choices": [{"message": {"content": "I look", "tool_calls": [{"function": {"name": "read", "arguments": "{\"path\":\"a.md\"}"}}]}}],
 "usage": {"prompt_tokens": 40, "completion_tokens": 2, "cached_tokens": 30}}`
	for name, body := range map[string]string{"stream": stream, "whole": whole} {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer secret" || r.Header.Get("X-Session") != "run-desk" || !strings.Contains(string(b), `"model":"big"`) || !strings.Contains(string(b), `"top_p":0.5`) {
					t.Error(r.URL.Path, string(b))
				}
				_, _ = io.WriteString(w, body)
			}))
			defer upstream.Close()
			m := &model{real: &Real{upstream.URL + "/v1/", "big", "secret", "X-Session"}, session: "run", received: map[string][]string{}, offered: map[string][]string{}}
			w := httptest.NewRecorder()
			m.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(
				`{"model":"scripted","top_p":0.5,"messages":[{"role":"system","content":"[agent desk of the test system]"},{"role":"user","content":"Hello"}],"tools":[{"function":{"name":"read"}}]}`)))
			if w.Body.String() != body || !m.saw("desk", "Hello") || m.use.String() != "1 calls, 40 tokens in (30 cached), 2 out" || m.use.Tools["read"] != 1 || m.idle() == 0 || !strings.Contains(m.log.String(), `desk did: read {"path":"a.md"}`) || !strings.Contains(m.log.String(), "desk said: I look") {
				t.Fatal(w.Body.String(), m.use, m.log.String())
			}
		})
	}
}
