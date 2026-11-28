package main

// Real HTTP over loopback through httptest: the handlers are the code the image runs. The token and
// the seed are written only to the test's own temporary folder.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "made-up-test-token-0123456789"

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type lab struct {
	url       string
	tokenFile string
	logs      *syncBuffer
}

func start(t *testing.T, slow time.Duration) *lab {
	t.Helper()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	seedFile := filepath.Join(dir, "seed.json")
	seed := `{"team-a/db": {"username": "made-up-user", "password": "made-up-password-1"},
	          "api": {"token": "made-up-api-token"}}`
	if err := os.WriteFile(seedFile, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets, err := readSeed(seedFile)
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	b := &backend{tokenFile: tokenFile, slow: slow, log: log.New(logs, "", 0), secrets: secrets}
	srv := httptest.NewServer(b.routes())
	t.Cleanup(srv.Close)
	return &lab{url: srv.URL, tokenFile: tokenFile, logs: logs}
}

// call sends one request with the given Authorization header ("" for none) and returns the status and
// the body.
func (l *lab) call(t *testing.T, method, path, auth, body string) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, l.url+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

const bearer = "Bearer " + testToken

func TestRoutes(t *testing.T) {
	l := start(t, time.Second)
	for _, tc := range []struct {
		name, method, path, auth, body string
		status                         int
		want                           string // the whole body, or "" to skip
	}{
		{"healthz needs no token", "GET", "/healthz", "", "", 200, "ok\n"},
		{"no token", "GET", "/v1/secrets/api", "", "", 401, `{"error":"unauthorized"}` + "\n"},
		{"wrong token", "GET", "/v1/secrets/api", "Bearer made-up-wrong", "", 401, `{"error":"unauthorized"}` + "\n"},
		{"token as a prefix", "GET", "/v1/secrets/api", bearer + "x", "", 401, ""},
		{"wrong scheme", "GET", "/v1/secrets/api", "Basic " + testToken, "", 401, ""},
		{"bare token", "GET", "/v1/secrets/api", testToken, "", 401, ""},
		{"token needed for generate", "POST", "/v1/generate", "", "", 401, ""},
		{"token needed for push", "POST", "/v1/secrets/x", "", `{"a":"b"}`, 401, ""},
		{"token needed for delete", "DELETE", "/v1/secrets/api", "", "", 401, ""},
		{"get", "GET", "/v1/secrets/api", bearer, "", 200, `{"token":"made-up-api-token"}` + "\n"},
		{"get a key with a slash", "GET", "/v1/secrets/team-a/db", bearer, "", 200,
			`{"password":"made-up-password-1","username":"made-up-user"}` + "\n"},
		{"get a key with a slash, as ESO escapes it", "GET", "/v1/secrets/team-a%2Fdb", bearer, "", 200,
			`{"password":"made-up-password-1","username":"made-up-user"}` + "\n"},
		{"get a missing key", "GET", "/v1/secrets/nope", bearer, "", 404, `{"error":"no such secret"}` + "\n"},
		{"get no key", "GET", "/v1/secrets/", bearer, "", 404, `{"error":"no such secret"}` + "\n"},
		{"push an array", "POST", "/v1/secrets/x", bearer, `["a"]`, 400, ""},
		{"push a number value", "POST", "/v1/secrets/x", bearer, `{"a":1}`, 400, ""},
		{"push nothing", "POST", "/v1/secrets/x", bearer, "", 400, ""},
		{"push null", "POST", "/v1/secrets/x", bearer, "null", 400, ""},
		{"push two objects", "POST", "/v1/secrets/x", bearer, `{"a":"b"}{"c":"d"}`, 400, ""},
		{"push the raw value (ESO's default body)", "POST", "/v1/secrets/x", bearer, "made-up-raw", 400, ""},
		{"push to no key", "POST", "/v1/secrets/", bearer, `{"a":"b"}`, 400, `{"error":"no key in the path"}` + "\n"},
		{"push to a fault key", "POST", "/v1/secrets/fault/500", bearer, `{"a":"b"}`, 400, ""},
		{"delete a missing key", "DELETE", "/v1/secrets/nope", bearer, "", 404, `{"error":"no such secret"}` + "\n"},
		{"generate, bad body", "POST", "/v1/generate", bearer, "length=24", 400, ""},
		{"generate, too short", "POST", "/v1/generate", bearer, `{"length":7}`, 400,
			`{"error":"length must be from 8 to 128"}` + "\n"},
		{"generate, too long", "POST", "/v1/generate", bearer, `{"length":129}`, 400, ""},
		{"generate is POST only", "GET", "/v1/generate", bearer, "", 405, ""},
		{"no such route", "GET", "/v1/other", bearer, "", 404, ""},
		{"no such method", "PATCH", "/v1/secrets/api", bearer, "", 405, ""},
		{"fault 500", "GET", "/v1/secrets/fault/500", bearer, "", 500, `{"error":"fault: 500"}` + "\n"},
		{"fault 304", "GET", "/v1/secrets/fault/304", bearer, "", 304, ""},
		{"fault badjson", "GET", "/v1/secrets/fault/badjson", bearer, "", 200, "<html>this is not JSON</html>\n"},
		{"faults need the token too", "GET", "/v1/secrets/fault/500", "", "", 401, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := l.call(t, tc.method, tc.path, tc.auth, tc.body)
			if status != tc.status {
				t.Errorf("status %d, want %d (body %q)", status, tc.status, body)
			}
			if tc.want != "" && body != tc.want {
				t.Errorf("body:\n got %q\nwant %q", body, tc.want)
			}
		})
	}
}

func TestPushThenRead(t *testing.T) {
	l := start(t, time.Second)
	for _, method := range []string{"POST", "PUT"} {
		key := "pushed/" + strings.ToLower(method)
		if s, b := l.call(t, method, "/v1/secrets/"+key, bearer, `{"api-key":"made-up-push-value"}`); s != 204 || b != "" {
			t.Fatalf("%s: %d %q, want 204 and no body", method, s, b)
		}
		if s, b := l.call(t, "GET", "/v1/secrets/"+key, bearer, ""); s != 200 || b != `{"api-key":"made-up-push-value"}`+"\n" {
			t.Fatalf("GET after %s: %d %q", method, s, b)
		}
	}
	// Replace, not merge.
	l.call(t, "POST", "/v1/secrets/api", bearer, `{"other":"made-up-other"}`)
	if _, b := l.call(t, "GET", "/v1/secrets/api", bearer, ""); b != `{"other":"made-up-other"}`+"\n" {
		t.Errorf("after a replace: %q", b)
	}
	if s, _ := l.call(t, "DELETE", "/v1/secrets/api", bearer, ""); s != 204 {
		t.Errorf("DELETE: %d, want 204", s)
	}
	if s, _ := l.call(t, "GET", "/v1/secrets/api", bearer, ""); s != 404 {
		t.Errorf("GET after DELETE: %d, want 404", s)
	}
	if s, _ := l.call(t, "DELETE", "/v1/secrets/api", bearer, ""); s != 404 {
		t.Errorf("second DELETE: %d, want 404", s)
	}
}

func TestGenerate(t *testing.T) {
	l := start(t, time.Second)
	seen := map[string]bool{}
	for _, tc := range []struct {
		body string
		n    int
	}{{"", 24}, {"{}", 24}, {`{"length":8}`, 8}, {`{"length":16}`, 16}, {`{"length":128}`, 128}, {"", 24}} {
		status, body := l.call(t, "POST", "/v1/generate", bearer, tc.body)
		var got map[string]string
		if err := json.Unmarshal([]byte(body), &got); err != nil || status != 200 || len(got) != 1 {
			t.Fatalf("body %q: %d %q", tc.body, status, body)
		}
		v := got["value"]
		if len(v) != tc.n {
			t.Errorf("body %q: length %d, want %d", tc.body, len(v), tc.n)
		}
		if strings.Trim(v, alphabet) != "" {
			t.Errorf("%q has letters outside the URL-safe alphabet", v)
		}
		if seen[v] {
			t.Errorf("%q came twice", v)
		}
		seen[v] = true
	}
}

// The body is past ESO's 10485760-byte limit, and still one JSON object.
func TestFaultHuge(t *testing.T) {
	l := start(t, time.Second)
	status, body := l.call(t, "GET", "/v1/secrets/fault/huge", bearer, "")
	if status != 200 || len(body) <= 10485760 || len(body) > 12<<20 {
		t.Fatalf("status %d, %d bytes", status, len(body))
	}
	var v map[string]string
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Errorf("not JSON: %v", err)
	}
}

func TestFaultSlow(t *testing.T) {
	l := start(t, 300*time.Millisecond)
	t0 := time.Now()
	status, body := l.call(t, "GET", "/v1/secrets/fault/slow", bearer, "")
	if status != 200 || body != `{"value":"late"}`+"\n" || time.Since(t0) < 300*time.Millisecond {
		t.Errorf("waited %s: %d %q", time.Since(t0), status, body)
	}

	// A caller that gives up first, as ESO does at its store's timeout: the line says "gone".
	l = start(t, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", l.url+"/v1/secrets/fault/slow", nil)
	req.Header.Set("Authorization", bearer)
	if _, err := http.DefaultClient.Do(req); err == nil {
		t.Fatal("the call should have timed out")
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(l.logs.String(), "/v1/secrets/fault/slow gone ") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(l.logs.String(), "/v1/secrets/fault/slow gone ") {
		t.Errorf("no gone line in the log:\n%s", l.logs)
	}

	// SIGTERM during the wait: the caller gets a 503 at once, not an empty 200 after the wait.
	stopping, stop := context.WithCancel(context.Background())
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "token"), []byte(testToken), 0o600)
	b := &backend{tokenFile: filepath.Join(dir, "token"), slow: time.Minute, log: log.New(io.Discard, "", 0),
		stopping: stopping, secrets: map[string]secret{}}
	srv := httptest.NewUnstartedServer(b.routes())
	srv.Config.BaseContext = func(net.Listener) context.Context { return stopping }
	srv.Start()
	defer srv.Close()
	time.AfterFunc(200*time.Millisecond, stop)
	t0 = time.Now()
	status, body = (&lab{url: srv.URL}).call(t, "GET", "/v1/secrets/fault/slow", bearer, "")
	if status != 503 || body != `{"error":"stopping"}`+"\n" || time.Since(t0) > 5*time.Second {
		t.Errorf("stopped after %s: %d %q", time.Since(t0), status, body)
	}
}

// The log has the method, the path as sent, the status and the header names, and no value of anything.
func TestLogLines(t *testing.T) {
	l := start(t, time.Second)
	req, _ := http.NewRequest("GET", l.url+"/v1/secrets/team-a%2Fdb", nil)
	req.Header.Set("Authorization", bearer)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Made-Up", "made-up-header-value")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	l.call(t, "POST", "/v1/secrets/pushed", bearer, `{"api-key":"made-up-push-value"}`)
	l.call(t, "POST", "/v1/generate", bearer, `{"length":16}`)
	l.call(t, "GET", "/v1/secrets/api", "Bearer made-up-wrong", "")

	logs := l.logs.String()
	for _, want := range []string{
		" GET /v1/secrets/team-a%2Fdb 200 ",
		"headers=Accept,Accept-Encoding,Authorization,Host,User-Agent,X-Made-Up\n",
		" POST /v1/secrets/pushed 204 ",
		"headers=Accept-Encoding,Authorization,Content-Length,Host,User-Agent\n",
		" POST /v1/generate 200 ",
		" GET /v1/secrets/api 401 ",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log has no %q:\n%s", want, logs)
		}
	}
	for _, never := range []string{testToken, "made-up-wrong", "made-up-header-value", "made-up-push-value",
		"made-up-password-1", "application/json", `"length"`} {
		if strings.Contains(logs, never) {
			t.Errorf("the log holds %q:\n%s", never, logs)
		}
	}
	if n := strings.Count(logs, "\n"); n != 4 {
		t.Errorf("%d lines, want 4:\n%s", n, logs)
	}
}

// A token changed in its file is used at the next request, and a token file that went away stops
// every /v1/ route without saying what the token was.
func TestTokenFileReread(t *testing.T) {
	l := start(t, time.Second)
	if err := os.WriteFile(l.tokenFile, []byte("made-up-rotated-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, _ := l.call(t, "GET", "/v1/secrets/api", bearer, ""); s != 401 {
		t.Errorf("old token: %d, want 401", s)
	}
	if s, _ := l.call(t, "GET", "/v1/secrets/api", "Bearer made-up-rotated-token", ""); s != 200 {
		t.Errorf("new token: %d, want 200", s)
	}
	os.Remove(l.tokenFile)
	if s, _ := l.call(t, "GET", "/v1/secrets/api", "Bearer made-up-rotated-token", ""); s != 503 {
		t.Errorf("no token file: %d, want 503", s)
	}
	if strings.Contains(l.logs.String(), "made-up-rotated-token") {
		t.Errorf("the log holds the token:\n%s", l.logs)
	}
}

func TestReadSeedAndToken(t *testing.T) {
	dir := t.TempDir()
	file := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"good.json", `{"a/b": {"x": "made-up"}}`, true},
		{"empty-object.json", `{}`, true},
		{"not-json.json", `a: b`, false},
		{"number.json", `{"a": {"x": 1}}`, false},
		{"flat.json", `{"a": "made-up"}`, false},
		{"fault.json", `{"fault/500": {"x": "made-up"}}`, false},
	} {
		if _, err := readSeed(file(tc.name, tc.body)); (err == nil) != tc.ok {
			t.Errorf("%s: err %v, want ok=%t", tc.name, err, tc.ok)
		}
	}
	if s, err := readSeed(""); err != nil || len(s) != 0 {
		t.Errorf("no seed: %v %v", s, err)
	}
	if _, err := readSeed(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("a missing seed file should fail")
	}
	if _, err := readToken(file("blank", " \n")); err == nil {
		t.Error("a blank token file should fail: it would let \"Bearer \" in")
	}
	if tok, err := readToken(file("tok", "made-up\n")); err != nil || tok != "made-up" {
		t.Errorf("token %q, %v", tok, err)
	}
}
