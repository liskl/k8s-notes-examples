package main

import (
	"bufio"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testScript = `{
  "model": "lab-model",
  "created": 1767225600,
  "rules": [
    {"name": "hello", "match": "hello", "step": 0, "reply": {"text": "Hello from the lab model."}},
    {"name": "pods-1", "match": "pods", "step": 0, "reply": {"tool_calls": [{"name": "k8s_get_resources", "arguments": {"resource_type": "pods", "namespace": "kagent"}}]}},
    {"name": "pods-2", "match": "pods", "step": 1, "reply": {"text": "The tool printed {{tool_result_lines}} lines."}},
    {"name": "broken", "match": "break", "step": 0, "reply": {"error": {"status": 500, "message": "scripted failure"}}}
  ]
}`

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	p := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(p, []byte(testScript), 0o600); err != nil {
		t.Fatal(err)
	}
	sc, err := loadScript(p)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{script: sc, logf: func(map[string]any) {}}
	ts := httptest.NewServer(s.routes())
	t.Cleanup(ts.Close)
	return ts
}

const tools = `[{"type":"function","function":{"name":"k8s_get_resources","parameters":{"type":"object"}}}]`

func post(t *testing.T, url, body string) (*http.Response, map[string]any) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func firstMessage(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	ch := out["choices"].([]any)
	return ch[0].(map[string]any)["message"].(map[string]any)
}

func TestPlainAnswer(t *testing.T) {
	ts := newTestServer(t)
	resp, out := post(t, ts.URL+"/v1/chat/completions", `{"model":"x","messages":[{"role":"system","content":"s"},{"role":"user","content":"hello there"}]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := firstMessage(t, out)["content"]; got != "Hello from the lab model." {
		t.Fatalf("content %v", got)
	}
	if out["object"] != "chat.completion" || out["model"] != "lab-model" || out["created"].(float64) != 1767225600 {
		t.Fatalf("envelope %v", out)
	}
	if fr := out["choices"].([]any)[0].(map[string]any)["finish_reason"]; fr != "stop" {
		t.Fatalf("finish %v", fr)
	}
	_, again := post(t, ts.URL+"/v1/chat/completions", `{"model":"x","messages":[{"role":"system","content":"s"},{"role":"user","content":"hello there"}]}`)
	if again["id"] != out["id"] {
		t.Fatalf("ids differ between runs: %v %v", again["id"], out["id"])
	}
}

func TestToolCallThenFollowUp(t *testing.T) {
	ts := newTestServer(t)
	_, out := post(t, ts.URL+"/v1/chat/completions", `{"model":"x","tools":`+tools+`,"messages":[{"role":"user","content":"how many pods?"}]}`)
	msg := firstMessage(t, out)
	calls := msg["tool_calls"].([]any)
	if len(calls) != 1 || msg["content"] != nil {
		t.Fatalf("message %v", msg)
	}
	c := calls[0].(map[string]any)
	fn := c["function"].(map[string]any)
	if fn["name"] != "k8s_get_resources" || c["type"] != "function" || !strings.HasPrefix(c["id"].(string), "call_") {
		t.Fatalf("call %v", c)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(fn["arguments"].(string)), &args); err != nil || args["namespace"] != "kagent" {
		t.Fatalf("arguments %v %v", fn["arguments"], err)
	}
	if fr := out["choices"].([]any)[0].(map[string]any)["finish_reason"]; fr != "tool_calls" {
		t.Fatalf("finish %v", fr)
	}
	follow := `{"model":"x","tools":` + tools + `,"messages":[{"role":"user","content":"how many pods?"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"` + c["id"].(string) + `","type":"function","function":{"name":"k8s_get_resources","arguments":"{}"}}]},` +
		`{"role":"tool","tool_call_id":"` + c["id"].(string) + `","content":"{\"output\":{\"output\":\"NAME\\na\\nb\\n\"}}"}]}`
	_, out2 := post(t, ts.URL+"/v1/chat/completions", follow)
	if got := firstMessage(t, out2)["content"]; got != "The tool printed 3 lines." {
		t.Fatalf("follow-up %v", got)
	}
}

func TestToolNotOffered(t *testing.T) {
	ts := newTestServer(t)
	_, out := post(t, ts.URL+"/v1/chat/completions", `{"model":"x","messages":[{"role":"user","content":"pods"}]}`)
	if got := firstMessage(t, out)["content"].(string); !strings.Contains(got, "calls k8s_get_resources, but the request offers") {
		t.Fatalf("content %v", got)
	}
}

func TestNoRule(t *testing.T) {
	ts := newTestServer(t)
	_, out := post(t, ts.URL+"/chat/completions", `{"model":"x","messages":[{"role":"user","content":"weather?"}]}`)
	if got := firstMessage(t, out)["content"]; got != `lab-model: no script rule for step 0 of "weather?".` {
		t.Fatalf("content %v", got)
	}
}

func TestScriptedError(t *testing.T) {
	ts := newTestServer(t)
	resp, out := post(t, ts.URL+"/v1/chat/completions", `{"model":"x","messages":[{"role":"user","content":"break it"}]}`)
	if resp.StatusCode != 500 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Should-Retry") != "false" {
		t.Fatalf("x-should-retry %q", resp.Header.Get("X-Should-Retry"))
	}
	if out["error"].(map[string]any)["message"] != "scripted failure" {
		t.Fatalf("error %v", out)
	}
}

func TestStream(t *testing.T) {
	ts := newTestServer(t)
	resp, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", strings.NewReader(
		`{"model":"x","stream":true,"stream_options":{"include_usage":true},"tools":`+tools+`,"messages":[{"role":"user","content":"hello"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	var text strings.Builder
	var finish string
	var sawUsage, sawDone bool
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			t.Fatalf("line %q", line)
		}
		if data == "[DONE]" {
			sawDone = true
			continue
		}
		var ch struct {
			Object  string `json:"object"`
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage *struct {
				Total int `json:"total_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			t.Fatal(err)
		}
		if ch.Object != "chat.completion.chunk" {
			t.Fatalf("object %q", ch.Object)
		}
		if ch.Usage != nil && len(ch.Choices) == 0 {
			sawUsage = ch.Usage.Total > 0
		}
		for _, c := range ch.Choices {
			text.WriteString(c.Delta.Content)
			if c.FinishReason != nil {
				finish = *c.FinishReason
			}
		}
	}
	if text.String() != "Hello from the lab model." || finish != "stop" || !sawUsage || !sawDone {
		t.Fatalf("text %q finish %q usage %v done %v", text.String(), finish, sawUsage, sawDone)
	}
}

func TestStreamToolCall(t *testing.T) {
	ts := newTestServer(t)
	resp, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", strings.NewReader(
		`{"model":"x","stream":true,"tools":`+tools+`,"messages":[{"role":"user","content":"pods"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b := new(strings.Builder)
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		b.WriteString(sc.Text() + "\n")
	}
	s := b.String()
	if !strings.Contains(s, `"tool_calls":[{"function":{"arguments":"{\"namespace\":\"kagent\",\"resource_type\":\"pods\"}","name":"k8s_get_resources"},"id":"call_`) ||
		!strings.Contains(s, `"finish_reason":"tool_calls"`) || strings.Contains(s, `"usage"`) {
		t.Fatalf("stream %s", s)
	}
}

func TestEmbeddings(t *testing.T) {
	ts := newTestServer(t)
	_, out := post(t, ts.URL+"/v1/embeddings", `{"model":"lab-embed","input":["my favourite colour is green","what is my favourite colour","kubectl get pods"],"dimensions":768}`)
	data := out["data"].([]any)
	if len(data) != 3 {
		t.Fatalf("data %v", out)
	}
	vec := func(i int) []float64 {
		raw := data[i].(map[string]any)["embedding"].([]any)
		v := make([]float64, len(raw))
		for j, x := range raw {
			v[j] = x.(float64)
		}
		return v
	}
	a, b, c := vec(0), vec(1), vec(2)
	if len(a) != 768 {
		t.Fatalf("dims %d", len(a))
	}
	dot := func(x, y []float64) (d float64) {
		for i := range x {
			d += x[i] * y[i]
		}
		return
	}
	if n := dot(a, a); math.Abs(n-1) > 1e-3 {
		t.Fatalf("norm %v", n)
	}
	if ab, ac := dot(a, b), dot(a, c); ab < 0.3 || ac > 0.3 {
		t.Fatalf("similarity related %.3f unrelated %.3f", ab, ac)
	}
	_, one := post(t, ts.URL+"/v1/embeddings", `{"model":"lab-embed","input":"kubectl get pods","encoding_format":"base64"}`)
	if s, ok := one["data"].([]any)[0].(map[string]any)["embedding"].(string); !ok || len(s) != 4096 {
		t.Fatalf("base64 %v", one)
	}
	resp, _ := post(t, ts.URL+"/v1/embeddings", `{"model":"lab-embed","input":"x","dimensions":384}`)
	if resp.StatusCode != 400 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestBadScript(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	os.WriteFile(p, []byte(`{"rules":[{"name":"x","reply":{}}]}`), 0o600)
	if _, err := loadScript(p); err == nil || !strings.Contains(err.Error(), "exactly one of") {
		t.Fatalf("err %v", err)
	}
}
