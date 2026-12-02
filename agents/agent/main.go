// lab-agent: Field Guide 11's bring-your-own agent for kagent, as small as the contract allows.
//
//	kagent session ──A2A over gRPC, port 80──> lab-agent ──POST /chat/completions──> a model
//	                                              │
//	                                              └─ /data/turns   kept across a suspend
//	                                                 turns (a var) lost at every suspend
//
// Each turn it counts twice, once in a file under /data and once in a variable, asks the model
// the user's question, and answers with both counts and the model's text. kagent suspends the
// actor after every turn and keeps only /data, so the file climbs and the variable stays at 1.
//
// The kagent helper packages do the contract's plumbing: fetch the bootstrap bundle, write
// /config, serve A2A on the port kagent chose and /readyz on 8081.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"

	"github.com/kagent-dev/kagent/go/adk/pkg/app"
	"github.com/kagent-dev/kagent/go/adk/pkg/config"
)

var version = "dev"

// turnsFile is under /data, the one directory kagent keeps across a suspend.
const turnsFile = "/data/turns"

// turns lives in the process, so it starts again at zero after every suspend.
var turns int

// bump adds one to the number in a file and returns the new number. A missing file counts as zero.
func bump(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	n++
	return n, os.WriteFile(path, []byte(strconv.Itoa(n)+"\n"), 0o644)
}

// ask sends one user message to an OpenAI-compatible server and returns the answer's text.
// base is the URL up to and including /v1.
func ask(ctx context.Context, base, model, prompt string) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"model": model, "stream": false,
		"messages": []map[string]string{{"role": "user", "content": prompt}},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("the model answered %s and no JSON", resp.Status)
	}
	if out.Error != nil {
		return "", fmt.Errorf("the model answered %s: %s", resp.Status, out.Error.Message)
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("the model answered %s with no choices", resp.Status)
	}
	return out.Choices[0].Message.Content, nil
}

type executor struct{}

// Execute runs one turn: a task, the two counts, the model's answer, done.
func (executor) Execute(ctx context.Context, r *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if !yield(a2a.NewSubmittedTask(r, r.Message), nil) {
			return
		}
		turns++
		onDisk, err := bump(turnsFile)
		if err != nil {
			yield(nil, err)
			return
		}
		var prompt string
		for _, p := range r.Message.Parts {
			prompt += p.Text()
		}
		answer := "No model is set."
		if base := os.Getenv("MODEL_URL"); base != "" {
			if answer, err = ask(ctx, base, os.Getenv("MODEL"), prompt); err != nil {
				answer = "model error: " + err.Error()
			}
		}
		text := fmt.Sprintf("turn %d on disk, %d in memory. %s", onDisk, turns, answer)
		msg := a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart(text))
		msg.ContextID, msg.TaskID = r.ContextID, r.TaskID
		yield(a2a.NewStatusUpdateEvent(r, a2a.TaskStateCompleted, msg), nil)
	}
}

// Cancel has nothing to stop: a turn is one model call.
func (executor) Cancel(context.Context, *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(func(a2a.Event, error) bool) {}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "lab-agent:", err)
	os.Exit(1)
}

func main() {
	ctx := context.Background()
	// 1. fetch the bootstrap bundle (or read the copy in /data) and write /config
	if err := config.MaterializeFromBootstrap(ctx, "/config"); err != nil {
		fail(err)
	}
	// 2. read what kagent compiled for this agent
	compiled, err := config.LoadAgentConfig("/config/config.json")
	if err != nil {
		fail(err)
	}
	rt := config.ProcessConfig(compiled)
	port := strconv.Itoa(int(rt.GetPort()))
	if p := os.Getenv("LAB_AGENT_PORT"); p != "" { // the book's fault switch: serve A2A on the wrong port
		port = p
	}
	// 3. serve A2A on that port and /readyz on 8081
	a, err := app.New(app.AppConfig{
		ControlPlaneURL:  rt.ControlPlaneUrl,
		MaxContentLength: rt.MaxContentLength,
		AgentCard:        a2a.AgentCard{Name: "lab-agent", Version: version, Capabilities: a2a.AgentCapabilities{Streaming: true}},
		Port:             port,
	}, executor{})
	if err != nil {
		fail(err)
	}
	if err := a.Run(); err != nil {
		fail(err)
	}
}
