package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func serve(t *testing.T, a *actor) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(a.routes())
	t.Cleanup(ts.Close)
	return ts
}

func read(t *testing.T, resp *http.Response, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return string(raw)
}

func get(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	return read(t, resp, err)
}

func post(t *testing.T, url, text string) string {
	t.Helper()
	resp, err := http.Post(url, "text/plain", strings.NewReader(text))
	return read(t, resp, err)
}

func TestCountClimbsInAllThreePlaces(t *testing.T) {
	a := newActor(t.TempDir(), t.TempDir())
	ts := serve(t, a)
	var last string
	for i := 0; i < 3; i++ {
		last = get(t, ts.URL+"/")
	}
	if !regexp.MustCompile(`^memory 3 \| rootfs 3 \| data 3 \| boot [0-9a-f]{8}\n$`).MatchString(last) {
		t.Fatalf("third call answered %q", last)
	}
}

// A new process over the same directories is what a restore without process memory looks like.
func TestANewProcessKeepsTheFilesAndLosesTheVariable(t *testing.T) {
	data, root := t.TempDir(), t.TempDir()
	first := newActor(data, root)
	get(t, serve(t, first).URL+"/")
	second := newActor(data, t.TempDir())
	got := get(t, serve(t, second).URL+"/")
	if !strings.HasPrefix(got, "memory 1 | rootfs 1 | data 2 | boot ") {
		t.Fatalf("after a restart with only the data dir kept: %q", got)
	}
	if first.boot == second.boot {
		t.Fatal("two processes drew the same boot id")
	}
}

func TestCountReportsADirectoryItCannotWrite(t *testing.T) {
	a := newActor(t.TempDir()+"/missing", t.TempDir())
	if got := get(t, serve(t, a).URL+"/"); !strings.Contains(got, "| data error |") {
		t.Fatalf("answer %q", got)
	}
}

func TestOnlyTheRootPathCounts(t *testing.T) {
	a := newActor(t.TempDir(), t.TempDir())
	resp, err := http.Get(serve(t, a).URL + "/favicon.ico")
	if err != nil || resp.StatusCode != 404 || a.memory != 0 {
		t.Fatalf("status %v, memory %d, err %v", resp.StatusCode, a.memory, err)
	}
}

func TestReadyz(t *testing.T) {
	if got := get(t, serve(t, newActor(t.TempDir(), t.TempDir())).URL+"/readyz"); got != "ok\n" {
		t.Fatalf("readyz answered %q", got)
	}
}

func TestResolve(t *testing.T) {
	ts := serve(t, newActor(t.TempDir(), t.TempDir()))
	if got := get(t, ts.URL+"/resolve?h=localhost"); !strings.Contains(got, "127.0.0.1") && !strings.Contains(got, "::1") {
		t.Fatalf("localhost resolved to %q", got)
	}
	if got := get(t, ts.URL+"/resolve?h=no-such-name.invalid"); !strings.HasPrefix(got, "no-such-name.invalid: lookup ") {
		t.Fatalf("a name that does not exist answered %q", got)
	}
}

func TestGetSendsTheHostHeaderAndTrimsTheBody(t *testing.T) {
	far := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "host="+r.Host+" "+strings.Repeat("x", 500))
	}))
	defer far.Close()
	ts := serve(t, newActor(t.TempDir(), t.TempDir()))
	got := get(t, ts.URL+"/get?host=example.test&u="+far.URL)
	lines := strings.SplitN(got, "\n", 2)
	if lines[0] != "200 OK" || !strings.HasPrefix(lines[1], "host=example.test x") || len(strings.TrimSpace(lines[1])) != 200 {
		t.Fatalf("answer %q", got)
	}
	if got := get(t, ts.URL+"/get?u=http://127.0.0.1:1/"); !strings.HasPrefix(got, "error: ") {
		t.Fatalf("a refused connection answered %q", got)
	}
}

func TestAsk(t *testing.T) {
	var path, sent, auth string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		path, sent, auth = r.URL.Path, string(raw), r.Header.Get("Authorization")
		if strings.Contains(sent, "break") {
			w.WriteHeader(500)
			io.WriteString(w, `{"error":{"message":"scripted failure"}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"Six nodes."}}]}`)
	}))
	defer model.Close()
	a := newActor(t.TempDir(), t.TempDir())
	ts := serve(t, a)
	if got := post(t, ts.URL+"/ask", "hi"); got != "error: MODEL_URL is not set\n" {
		t.Fatalf("with no model: %q", got)
	}
	a.baseURL, a.model = model.URL+"/v1", "lab-model"
	if got := post(t, ts.URL+"/ask", "How many nodes?"); got != "Six nodes.\n" {
		t.Fatalf("answer %q", got)
	}
	if path != "/v1/chat/completions" || !strings.Contains(sent, `"content":"How many nodes?"`) || !strings.Contains(sent, `"model":"lab-model"`) {
		t.Fatalf("the model got %s %s", path, sent)
	}
	if auth != "" {
		t.Fatalf("with no MODEL_KEY the request carried Authorization %q", auth)
	}
	a.key = "stand-in"
	if post(t, ts.URL+"/ask", "How many nodes?"); auth != "Bearer stand-in" {
		t.Fatalf("with MODEL_KEY the request carried Authorization %q", auth)
	}
	if got := post(t, ts.URL+"/ask", "break"); !strings.HasPrefix(got, "error: the model answered 500") || !strings.Contains(got, "scripted failure") {
		t.Fatalf("a model error answered %q", got)
	}
}
