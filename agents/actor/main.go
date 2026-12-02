// lab-actor: Field Guide 11's plain actor for Agent Substrate, with no kagent in it.
//
// It counts each call in three places, so a page can show what a suspend keeps:
//
//	memory   a variable in the process      kept by fidelity MEMORY
//	rootfs   a file under /state            kept by ROOTFS and MEMORY
//	data     a file under the durable dir   kept by all three
//
// and it carries a few probes for the sandbox chapters: what a name resolves to, what a URL
// answers, and one question to a model. Standard library only.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var version = "dev"

type actor struct {
	mu      sync.Mutex
	memory  int    // lost unless the snapshot holds process memory
	boot    string // drawn once when the process starts
	dataDir string // the template mounts a durable dir here
	rootDir string // plain root filesystem
	model   string
	baseURL string
	key     string // MODEL_KEY: sent as a bearer token; a stand-in the egress gateway may replace
	client  *http.Client
}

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

// count answers one line: the three counters and the boot id.
func (a *actor) count(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.memory++
	show := func(dir string) string {
		n, err := bump(filepath.Join(dir, "count"))
		if err != nil {
			return "error"
		}
		return strconv.Itoa(n)
	}
	fmt.Fprintf(w, "memory %d | rootfs %s | data %s | boot %s\n", a.memory, show(a.rootDir), show(a.dataDir), a.boot)
}

// resolve answers what the sandbox's resolver says for ?h=NAME.
func (a *actor) resolve(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("h")
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupHost(ctx, name)
	if err != nil {
		fmt.Fprintf(w, "%s: %v\n", name, err)
		return
	}
	fmt.Fprintf(w, "%s: %s\n", name, strings.Join(addrs, " "))
}

// get fetches ?u=URL (with ?host=NAME as the Host header, if given) and answers the status and
// the first 200 bytes of the body.
func (a *actor) get(w http.ResponseWriter, r *http.Request) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, r.URL.Query().Get("u"), nil)
	if err != nil {
		fmt.Fprintf(w, "error: %v\n", err)
		return
	}
	if h := r.URL.Query().Get("host"); h != "" {
		req.Host = h
	}
	resp, err := a.client.Do(req)
	if err != nil {
		fmt.Fprintf(w, "error: %v\n", err)
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	fmt.Fprintf(w, "%s\n%s\n", resp.Status, strings.TrimSpace(string(body)))
}

// ask sends the request body as one user message to an OpenAI-compatible server (MODEL_URL, up
// to and including /v1) and answers the model's text. With MODEL_KEY set, the request carries it as
// "Authorization: Bearer MODEL_KEY": an egress policy can replace that header with a real key the
// sandbox never holds, and a gateway replaces a header only where one was sent.
func (a *actor) ask(w http.ResponseWriter, r *http.Request) {
	prompt, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if a.baseURL == "" {
		fmt.Fprintln(w, "error: MODEL_URL is not set")
		return
	}
	body, _ := json.Marshal(map[string]any{
		"model": a.model, "stream": false,
		"messages": []map[string]string{{"role": "user", "content": string(prompt)}},
	})
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimRight(a.baseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintf(w, "error: %v\n", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if a.key != "" {
		req.Header.Set("Authorization", "Bearer "+a.key)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		fmt.Fprintf(w, "error: %v\n", err)
		return
	}
	defer resp.Body.Close()
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if json.Unmarshal(raw, &out) != nil || len(out.Choices) == 0 {
		fmt.Fprintf(w, "error: the model answered %s: %s\n", resp.Status, strings.TrimSpace(string(raw[:min(len(raw), 200)])))
		return
	}
	fmt.Fprintln(w, out.Choices[0].Message.Content)
}

func (a *actor) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", a.count)
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("/resolve", a.resolve)
	mux.HandleFunc("/get", a.get)
	mux.HandleFunc("/ask", a.ask)
	mux.HandleFunc("/resolvconf", func(w http.ResponseWriter, _ *http.Request) {
		raw, err := os.ReadFile("/etc/resolv.conf")
		if err != nil {
			fmt.Fprintf(w, "error: %v\n", err)
			return
		}
		w.Write(raw)
	})
	return mux
}

func newActor(dataDir, rootDir string) *actor {
	id := make([]byte, 4)
	rand.Read(id)
	return &actor{boot: hex.EncodeToString(id), dataDir: dataDir, rootDir: rootDir,
		model: os.Getenv("MODEL"), baseURL: os.Getenv("MODEL_URL"), key: os.Getenv("MODEL_KEY"),
		client: &http.Client{Timeout: 60 * time.Second}}
}

func main() {
	listen := flag.String("listen", ":80", "address to listen on")
	data := flag.String("data", "/data", "the durable directory")
	root := flag.String("root", "/state", "a plain directory on the root filesystem (not /tmp: gVisor mounts its own tmpfs there)")
	flag.Parse()
	a := newActor(*data, *root)
	log.Printf("lab-actor %s: boot %s, listening on %s", version, a.boot, *listen)
	log.Fatal(http.ListenAndServe(*listen, a.routes()))
}
