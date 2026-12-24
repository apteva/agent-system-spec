package conformance

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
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

// Usage is what a system needed from a real model.
type Usage struct {
	Calls int `json:"calls"`
	// Input has Cached in it: what the service had read before and bills less.
	Input  int `json:"input"`
	Cached int `json:"cached"`
	Output int `json:"output"`
	// Unmetered calls came without a count.
	Unmetered int `json:"unmetered,omitempty"`
	// Tools counts what the agents called, by the name on the runtime.
	Tools map[string]int `json:"tools"`
}

func (u Usage) String() string {
	s := fmt.Sprintf("%d calls, %d tokens in (%d cached), %d out", u.Calls, u.Input, u.Cached, u.Output)
	if u.Unmetered > 0 {
		s += fmt.Sprintf(", %d calls without a count", u.Unmetered)
	}
	return s
}

// idle is the time since the last answer of the model.
func (m *model) idle() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.open > 0 {
		return 0
	}
	return time.Since(m.last)
}

func (m *model) forward(w http.ResponseWriter, r *http.Request, raw []byte, in chatRequest) {
	m.mu.Lock()
	agent, _ := m.observe(in)
	m.open++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.open--
		m.last = time.Now()
	}()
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
	text, calls, use := answer(all.Bytes())
	m.use.Calls++
	m.use.Input += use.Input
	m.use.Cached += use.Cached
	m.use.Output += use.Output
	if use.Input == 0 {
		m.use.Unmetered++
	}
	if text != "" {
		m.note("%s said: %s", agent, text)
	}
	for _, c := range calls {
		if m.use.Tools == nil {
			m.use.Tools = map[string]int{}
		}
		m.use.Tools[c.Name]++
		m.note("%s did: %s %s", agent, c.Name, c.Arguments)
	}
}

type toolUse struct{ Name, Arguments string }

// answer reads a whole or a streamed answer of a model.
func answer(raw []byte) (text string, calls []*toolUse, use Usage) {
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
				Input   int `json:"prompt_tokens"`
				Output  int `json:"completion_tokens"`
				Cached  int `json:"cached_tokens"`
				Details struct {
					Cached int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			}
		}
		if json.Unmarshal(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:")), &x) != nil {
			continue
		}
		use.Input = max(use.Input, x.Usage.Input)
		use.Output = max(use.Output, x.Usage.Output)
		use.Cached = max(use.Cached, x.Usage.Cached, x.Usage.Details.Cached)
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
	return text, calls, use
}
