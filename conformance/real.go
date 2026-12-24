package conformance

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Real is a model that decides instead of the script of a scenario. The test
// kit passes the requests on, so it still sees what the agents see, and no
// runtime ever gets the key.
type Real struct {
	// URL is the base address of a server with the OpenAI chat completions
	// protocol, such as https://api.openai.com/v1.
	URL, Name, Key string
	// SessionHeader names a header with one stable value per agent and run.
	// Some services need it to reuse what they have already read.
	SessionHeader string
}

func (m *model) forward(w http.ResponseWriter, r *http.Request, raw []byte, in chatRequest) {
	m.mu.Lock()
	agent, _ := m.observe(in)
	m.mu.Unlock()
	var body map[string]json.RawMessage
	_ = json.Unmarshal(raw, &body)
	body["model"], _ = json.Marshal(m.real.Name)
	raw, _ = json.Marshal(body)
	fail := func(err error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.note("%s got no answer from the model: %v", agent, err)
		http.Error(w, `{"error":{"message":"the model did not answer"}}`, http.StatusBadGateway)
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimSuffix(m.real.URL, "/")+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		fail(err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+m.real.Key)
	req.Header.Set("User-Agent", "agent-system-spec/0.1")
	if h := m.real.SessionHeader; h != "" {
		req.Header.Set(h, m.session+"-"+cmp.Or(agent, "other"))
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		fail(err)
		return
	}
	defer res.Body.Close()
	w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
	w.WriteHeader(res.StatusCode)
	var all bytes.Buffer
	part := make([]byte, 16<<10)
	for {
		n, err := res.Body.Read(part)
		all.Write(part[:n])
		if _, failed := w.Write(part[:n]); failed != nil {
			break
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if err != nil {
			if err != io.EOF {
				all.WriteString("\n" + err.Error())
			}
			break
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if res.StatusCode != http.StatusOK {
		m.note("%s got %s from the model: %.500s", agent, res.Status, all.String())
		return
	}
	text, calls, tokens := answer(all.Bytes())
	m.calls++
	m.tokens += tokens
	if text != "" {
		m.note("%s said: %s", agent, text)
	}
	for _, c := range calls {
		m.note("%s did: %s %s", agent, c.Name, c.Arguments)
	}
}

type toolUse struct{ Name, Arguments string }

// answer reads a whole or a streamed answer of a model.
func answer(raw []byte) (text string, calls []*toolUse, tokens int) {
	type part struct {
		Content   string
		ToolCalls []struct {
			Index    int
			Function toolUse
		} `json:"tool_calls"`
	}
	lines := [][]byte{raw}
	if !json.Valid(raw) {
		lines = bytes.Split(raw, []byte("\n"))
	}
	for _, line := range lines {
		var x struct {
			Choices []struct{ Delta, Message part }
			Usage   struct {
				Total int `json:"total_tokens"`
			}
		}
		if json.Unmarshal(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:")), &x) != nil {
			continue
		}
		tokens = max(tokens, x.Usage.Total)
		for _, c := range x.Choices {
			for _, p := range []part{c.Delta, c.Message} {
				text += p.Content
				for _, t := range p.ToolCalls {
					for len(calls) <= t.Index {
						calls = append(calls, &toolUse{})
					}
					calls[t.Index].Name += t.Function.Name
					calls[t.Index].Arguments += t.Function.Arguments
				}
			}
		}
	}
	return text, calls, tokens
}
