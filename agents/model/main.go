// lab-model: a scripted stand-in for an OpenAI-compatible model server.
//
// It answers POST /v1/chat/completions (plain or streamed) and
// POST /v1/embeddings from a script file, so a book page prints the same
// answer, the same tool call and the same ids on every run. No model, no GPU,
// standard library only.
//
//	user turn ──> rule whose "match" is in the last user message and whose
//	              "step" equals the number of tool rounds since that message
//	          ──> reply: text, tool_calls, or an error
//
// Endpoints: POST /v1/chat/completions, POST /v1/embeddings, GET /v1/models,
// GET /healthz. The same paths without /v1 are served too.
package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"strings"
	"unicode"
)

var version = "dev"

// Script is the file lab-model answers from.
type Script struct {
	Model   string `json:"model"`   // name reported in responses and /v1/models
	Created int64  `json:"created"` // fixed "created" timestamp
	Rules   []Rule `json:"rules"`
}

// Rule matches one model request.
type Rule struct {
	Name  string `json:"name"`
	Match string `json:"match"` // case-insensitive substring of the last user message; "" matches any
	Step  int    `json:"step"`  // tool rounds since the last user message
	Reply Reply  `json:"reply"`
}

// Reply is exactly one of Text, ToolCalls or Error.
type Reply struct {
	Text      string     `json:"text,omitempty"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	Error     *ErrReply  `json:"error,omitempty"`
}

type ToolCall struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type ErrReply struct {
	Status  int    `json:"status"`
	Message string `json:"message"`
	Type    string `json:"type"`
	// Retry lets the client's SDK retry the error. The OpenAI SDKs retry a
	// 408, 409, 429 or 5xx twice by default, so a page would print three
	// requests for one failure; lab-model sends "x-should-retry: false"
	// unless the script says otherwise.
	Retry bool `json:"retry"`
}

// The request fields lab-model reads. Everything else is accepted and ignored.
type chatRequest struct {
	Model         string    `json:"model"`
	Messages      []message `json:"messages"`
	Tools         []tool    `json:"tools"`
	Stream        bool      `json:"stream"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

type message struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []any           `json:"tool_calls"`
	ToolCallID string          `json:"tool_call_id"`
}

type tool struct {
	Type     string `json:"type"`
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

// text returns a message's content whether it is a string or a list of parts.
func (m message) text() string {
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(m.Content, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Text)
		}
		return b.String()
	}
	return ""
}

type server struct {
	script Script
	logf   func(map[string]any)
}

// state finds the last user message and counts assistant tool rounds after it.
func state(msgs []message) (user string, step int, lastTool string) {
	last := -1
	for i, m := range msgs {
		if m.Role == "user" {
			last = i
		}
	}
	if last < 0 {
		return "", 0, ""
	}
	user = msgs[last].text()
	for _, m := range msgs[last+1:] {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			step++
		}
		if m.Role == "tool" {
			lastTool = m.text()
		}
	}
	return user, step, lastTool
}

func (s *server) pick(user string, step int) (Rule, bool) {
	u := strings.ToLower(user)
	for _, r := range s.script.Rules {
		if r.Step == step && strings.Contains(u, strings.ToLower(r.Match)) {
			return r, true
		}
	}
	return Rule{}, false
}

func shortHash(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:6])
}

// tokens is a stable stand-in for a token count: about four characters each.
func tokens(s string) int { return (len(s) + 3) / 4 }

// unwrap returns the longest string inside a tool result. kagent sends a tool
// result as JSON, {"output":{"output":"..."}} for an MCP tool, so the text a
// script counts is one level down.
func unwrap(content string) string {
	var v any
	if json.Unmarshal([]byte(content), &v) != nil {
		return content
	}
	best := ""
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case string:
			if len(t) > len(best) {
				best = t
			}
		case map[string]any:
			for _, y := range t {
				walk(y)
			}
		case []any:
			for _, y := range t {
				walk(y)
			}
		}
	}
	walk(v)
	return best
}

func fill(text, toolResult string) string {
	toolResult = unwrap(toolResult)
	lines := 0
	if strings.TrimSpace(toolResult) != "" {
		lines = len(strings.Split(strings.TrimRight(toolResult, "\n"), "\n"))
	}
	tr := toolResult
	if len(tr) > 500 {
		tr = tr[:500]
	}
	text = strings.ReplaceAll(text, "{{tool_result_lines}}", fmt.Sprint(lines))
	return strings.ReplaceAll(text, "{{tool_result}}", tr)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func apiError(w http.ResponseWriter, status int, typ, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": msg, "type": typ, "param": nil, "code": nil}})
}

func headerNames(h http.Header) map[string]string {
	out := map[string]string{}
	for k, v := range h {
		val := strings.Join(v, ",")
		lk := strings.ToLower(k)
		if lk == "authorization" || strings.Contains(lk, "key") || strings.Contains(lk, "token") || lk == "cookie" {
			if f := strings.SplitN(val, " ", 2); len(f) == 2 {
				out[k] = fmt.Sprintf("%s <%d chars>", f[0], len(f[1]))
			} else {
				out[k] = fmt.Sprintf("<%d chars>", len(val))
			}
			continue
		}
		out[k] = val
	}
	return out
}

func (s *server) chat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apiError(w, http.StatusMethodNotAllowed, "invalid_request_error", "use POST")
		return
	}
	body, _ := io.ReadAll(r.Body)
	var req chatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "body is not JSON: "+err.Error())
		return
	}
	user, step, toolResult := state(req.Messages)
	offered := map[string]bool{}
	var names []string
	for _, t := range req.Tools {
		offered[t.Function.Name] = true
		names = append(names, t.Function.Name)
	}
	rule, ok := s.pick(user, step)
	entry := map[string]any{"path": r.URL.Path, "stream": req.Stream, "messages": len(req.Messages),
		"tools": names, "step": step, "headers": headerNames(r.Header), "user": user}
	defer func() { s.logf(entry) }()
	if !ok {
		rule = Rule{Name: "no-match", Reply: Reply{Text: fmt.Sprintf("lab-model: no script rule for step %d of %q.", step, user)}}
	}
	entry["rule"] = rule.Name
	if e := rule.Reply.Error; e != nil {
		st := e.Status
		if st == 0 {
			st = http.StatusInternalServerError
		}
		typ := e.Type
		if typ == "" {
			typ = "server_error"
		}
		entry["status"] = st
		if !e.Retry {
			w.Header().Set("X-Should-Retry", "false")
		}
		apiError(w, st, typ, e.Message)
		return
	}
	for _, tc := range rule.Reply.ToolCalls {
		if !offered[tc.Name] {
			rule.Reply = Reply{Text: fmt.Sprintf("lab-model: the script calls %s, but the request offers %s.", tc.Name, strings.Join(names, ", "))}
			entry["rule"] = rule.Name + " (tool not offered)"
			break
		}
	}

	id := "chatcmpl-lab-" + shortHash(user, fmt.Sprint(step), rule.Name)
	model := s.script.Model
	if model == "" {
		model = req.Model
	}
	text := fill(rule.Reply.Text, toolResult)
	var calls []map[string]any
	for i, tc := range rule.Reply.ToolCalls {
		args, _ := json.Marshal(tc.Arguments)
		calls = append(calls, map[string]any{
			"index": i, "id": "call_" + shortHash(id, fmt.Sprint(i)), "type": "function",
			"function": map[string]any{"name": tc.Name, "arguments": string(args)},
		})
	}
	finish := "stop"
	if len(calls) > 0 {
		finish = "tool_calls"
	}
	prompt := tokens(string(body))
	completion := tokens(text)
	for _, c := range calls {
		completion += tokens(c["function"].(map[string]any)["arguments"].(string)) + 4
	}
	usage := map[string]any{"prompt_tokens": prompt, "completion_tokens": completion, "total_tokens": prompt + completion}
	entry["finish"] = finish
	entry["status"] = http.StatusOK

	if !req.Stream {
		msg := map[string]any{"role": "assistant", "content": text}
		if len(calls) > 0 {
			for _, c := range calls {
				delete(c, "index")
			}
			msg["tool_calls"] = calls
			if text == "" {
				msg["content"] = nil
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id": id, "object": "chat.completion", "created": s.script.Created, "model": model,
			"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}},
			"usage":   usage,
		})
		return
	}

	// Server-sent events: role, content in word pieces, each tool call whole,
	// the finish reason, the usage chunk when asked for, then [DONE].
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fl, _ := w.(http.Flusher)
	send := func(delta map[string]any, finish any, extra map[string]any) {
		ch := map[string]any{"id": id, "object": "chat.completion.chunk", "created": s.script.Created, "model": model,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
		for k, v := range extra {
			ch[k] = v
		}
		b, _ := json.Marshal(ch)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if fl != nil {
			fl.Flush()
		}
	}
	send(map[string]any{"role": "assistant", "content": ""}, nil, nil)
	for _, piece := range splitKeep(text) {
		send(map[string]any{"content": piece}, nil, nil)
	}
	for _, c := range calls {
		send(map[string]any{"tool_calls": []any{c}}, nil, nil)
	}
	send(map[string]any{}, finish, nil)
	if req.StreamOptions != nil && req.StreamOptions.IncludeUsage {
		b, _ := json.Marshal(map[string]any{"id": id, "object": "chat.completion.chunk", "created": s.script.Created,
			"model": model, "choices": []any{}, "usage": usage})
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// splitKeep cuts text after each space, so the pieces join back exactly.
func splitKeep(s string) []string {
	var out []string
	for len(s) > 0 {
		i := strings.IndexByte(s, ' ')
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i+1])
		s = s[i+1:]
	}
	return out
}

// Embed is a stable 768-wide vector: each lower-cased word adds to the slots
// its hash picks, then the vector is L2-normalized. Texts that share words
// point the same way, so a memory search finds them.
func Embed(text string, dims int) []float64 {
	v := make([]float64, dims)
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for _, wd := range words {
		h := sha256.Sum256([]byte(wd))
		for k := 0; k < 4; k++ {
			slot := int(binary.BigEndian.Uint32(h[k*4:])) % dims
			sign := 1.0
			if h[16+k]&1 == 1 {
				sign = -1
			}
			v[slot] += sign
		}
	}
	var n float64
	for _, x := range v {
		n += x * x
	}
	if n == 0 {
		v[0], n = 1, 1
	}
	n = math.Sqrt(n)
	for i := range v {
		v[i] = math.Round(v[i]/n*1e6) / 1e6
	}
	return v
}

func (s *server) embeddings(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Model          string          `json:"model"`
		Input          json.RawMessage `json:"input"`
		Dimensions     int             `json:"dimensions"`
		EncodingFormat string          `json:"encoding_format"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "body is not JSON")
		return
	}
	var inputs []string
	var one string
	if json.Unmarshal(req.Input, &one) == nil {
		inputs = []string{one}
	} else if err := json.Unmarshal(req.Input, &inputs); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "input must be a string or a list of strings")
		return
	}
	dims := req.Dimensions
	if dims == 0 {
		dims = 768
	}
	if dims != 768 {
		apiError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("lab-model embeds 768 dimensions, not %d", dims))
		return
	}
	data := []any{}
	total := 0
	for i, in := range inputs {
		vec := Embed(in, dims)
		total += tokens(in)
		var emb any = vec
		if req.EncodingFormat == "base64" {
			buf := make([]byte, 4*len(vec))
			for j, x := range vec {
				binary.LittleEndian.PutUint32(buf[4*j:], math.Float32bits(float32(x)))
			}
			emb = base64.StdEncoding.EncodeToString(buf)
		}
		data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": emb})
	}
	s.logf(map[string]any{"path": r.URL.Path, "inputs": len(inputs), "dimensions": req.Dimensions,
		"encoding_format": req.EncodingFormat, "headers": headerNames(r.Header), "status": 200})
	model := req.Model
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data, "model": model,
		"usage": map[string]any{"prompt_tokens": total, "total_tokens": total}})
}

func (s *server) models(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": []any{
		map[string]any{"id": s.script.Model, "object": "model", "created": s.script.Created, "owned_by": "lab"},
	}})
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	for _, p := range []string{"", "/v1"} {
		mux.HandleFunc(p+"/chat/completions", s.chat)
		mux.HandleFunc(p+"/embeddings", s.embeddings)
		mux.HandleFunc(p+"/models", s.models)
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.logf(map[string]any{"path": r.URL.Path, "method": r.Method, "status": 404})
		apiError(w, http.StatusNotFound, "invalid_request_error", "lab-model does not serve "+r.URL.Path)
	})
	return mux
}

func loadScript(path string) (Script, error) {
	var sc Script
	b, err := os.ReadFile(path)
	if err != nil {
		return sc, err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sc); err != nil {
		return sc, fmt.Errorf("%s: %w", path, err)
	}
	for i, r := range sc.Rules {
		n := 0
		if r.Reply.Text != "" {
			n++
		}
		if len(r.Reply.ToolCalls) > 0 {
			n++
		}
		if r.Reply.Error != nil {
			n++
		}
		if n != 1 {
			return sc, fmt.Errorf("rule %d (%s): reply needs exactly one of text, tool_calls, error", i, r.Name)
		}
	}
	return sc, nil
}

func main() {
	listen := flag.String("listen", ":8080", "address to listen on")
	path := flag.String("script", "/etc/lab-model/script.json", "script file")
	flag.Parse()
	sc, err := loadScript(*path)
	if err != nil {
		log.Fatal(err)
	}
	s := &server{script: sc, logf: func(m map[string]any) {
		b, _ := json.Marshal(m)
		os.Stdout.Write(append(b, '\n'))
	}}
	log.Printf("lab-model %s: %d rules, model %q, listening on %s", version, len(sc.Rules), sc.Model, *listen)
	log.Fatal(http.ListenAndServe(*listen, s.routes()))
}
