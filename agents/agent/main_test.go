package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBumpCountsFromAMissingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "turns")
	for want := 1; want <= 3; want++ {
		got, err := bump(p)
		if err != nil || got != want {
			t.Fatalf("bump = %d, %v; want %d", got, err, want)
		}
	}
	raw, _ := os.ReadFile(p)
	if string(raw) != "3\n" {
		t.Fatalf("file holds %q, want 3 and a newline", raw)
	}
}

func TestBumpReportsAnUnwritableFile(t *testing.T) {
	if _, err := bump(filepath.Join(t.TempDir(), "no-such-dir", "turns")); err == nil {
		t.Fatal("bump into a missing directory should fail")
	}
}

// model is a real HTTP server that answers the way an OpenAI-compatible server does.
func model(t *testing.T, status int, body string) (*httptest.Server, *map[string]any) {
	t.Helper()
	got := map[string]any{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got["path"] = r.URL.Path
		var req map[string]any
		json.NewDecoder(r.Body).Decode(&req)
		got["request"] = req
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	return ts, &got
}

func TestAskSendsOneUserMessageAndReadsTheAnswer(t *testing.T) {
	ts, got := model(t, 200, `{"choices":[{"message":{"role":"assistant","content":"Six nodes."}}]}`)
	answer, err := ask(context.Background(), ts.URL+"/v1/", "lab-model", "How many nodes?")
	if err != nil || answer != "Six nodes." {
		t.Fatalf("ask = %q, %v", answer, err)
	}
	if (*got)["path"] != "/v1/chat/completions" {
		t.Fatalf("path = %v", (*got)["path"])
	}
	req := (*got)["request"].(map[string]any)
	msgs := req["messages"].([]any)
	first := msgs[0].(map[string]any)
	if req["model"] != "lab-model" || req["stream"] != false || len(msgs) != 1 || first["role"] != "user" || first["content"] != "How many nodes?" {
		t.Fatalf("request = %v", req)
	}
}

func TestAskReportsTheModelsError(t *testing.T) {
	ts, _ := model(t, 404, `{"error":{"message":"model 'nope' not found","type":"not_found_error"}}`)
	_, err := ask(context.Background(), ts.URL+"/v1", "nope", "hello")
	if err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "model 'nope' not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestAskReportsAnAnswerThatIsNotJSON(t *testing.T) {
	ts, _ := model(t, 502, `bad gateway`)
	if _, err := ask(context.Background(), ts.URL+"/v1", "m", "hello"); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("err = %v", err)
	}
}

func TestAskReportsNoChoices(t *testing.T) {
	ts, _ := model(t, 200, `{"choices":[]}`)
	if _, err := ask(context.Background(), ts.URL+"/v1", "m", "hello"); err == nil {
		t.Fatal("an answer with no choices should be an error")
	}
}
