// lab-secrets-backend is Field Guide 10's own secrets service: the small HTTP API that the External
// Secrets Operator's Webhook provider reads and its Webhook generator calls. Standard library only, and
// small enough to read in one sitting.
//
//	GET    /healthz                  "ok", no token needed (for the kubelet's probes)
//	GET    /v1/secrets/{key...}      the secret as a JSON object of fields: {"username":"...","password":"..."}
//	POST   /v1/secrets/{key...}      create or replace a secret from a JSON object of fields (PushSecret)
//	PUT    /v1/secrets/{key...}      the same as POST
//	DELETE /v1/secrets/{key...}      remove a secret
//	POST   /v1/generate              a fresh random value, {"value":"..."} (the Webhook generator)
//
// Every /v1/ route wants "Authorization: Bearer <token>", the token read from -token-file. The secrets
// live in memory, seeded from -seed at start: a restart forgets every push. Keys may hold slashes
// (team-a/db); ESO sends one as team-a%2Fdb, and both forms reach the same secret.
//
// The keys under fault/ answer badly on purpose, so the book can show what ESO does with each:
// fault/500, fault/304, fault/slow (waits -slow), fault/badjson (200, not JSON), fault/huge (11 MiB).
//
// One log line a request goes to stdout: time, method, path, status, how long it took, and the NAMES of
// the headers that came with it. Never a header's value, never a body, never the token.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// version is set by the build: -ldflags "-X main.version=1.0.0".
var version = "dev"

// secret is one secret: field name to value, as the seed file and a PushSecret's body write it.
type secret map[string]string

type backend struct {
	tokenFile string
	slow      time.Duration
	log       *log.Logger
	stopping  context.Context // done once SIGTERM came; nil in the tests

	mu      sync.RWMutex
	secrets map[string]secret
}

// routes is the whole API. Go's mux does the method and path matching; a request it has no route
// for gets its plain 404 or 405.
func (b *backend) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.Handle("GET /v1/secrets/{key...}", b.auth(b.get))
	mux.Handle("POST /v1/secrets/{key...}", b.auth(b.put))
	mux.Handle("PUT /v1/secrets/{key...}", b.auth(b.put))
	mux.Handle("DELETE /v1/secrets/{key...}", b.auth(b.del))
	mux.Handle("POST /v1/generate", b.auth(b.generate))
	return b.logged(mux)
}

// auth lets a request through only with the right bearer token. The token file is read again for each
// request, so a token changed in its Secret is used as soon as the kubelet updates the file, with no
// restart. The compare takes the same time however much of the token is right.
func (b *backend) auth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, err := readToken(b.tokenFile)
		if err != nil {
			b.log.Printf("auth: %v", err) // the error names the file, never what is in it
			reply(w, http.StatusServiceUnavailable, map[string]string{"error": "no token to check against"})
			return
		}
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			reply(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	})
}

// get answers a secret's fields as one JSON object. ESO's result.jsonPath picks from it: "$.password"
// for one field, "$" (or none) for all of them with dataFrom.extract. The fault/ keys answer badly.
func (b *backend) get(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	switch key {
	case "fault/500":
		reply(w, http.StatusInternalServerError, map[string]string{"error": "fault: 500"})
		return
	case "fault/304":
		w.WriteHeader(http.StatusNotModified)
		return
	case "fault/slow":
		// Wait, but stop as soon as the caller gives up (ESO's timeout: nothing to answer) or the
		// server is stopping (answer 503, not an empty 200).
		select {
		case <-time.After(b.slow):
			reply(w, http.StatusOK, secret{"value": "late"})
		case <-r.Context().Done():
			if b.stopping != nil && b.stopping.Err() != nil {
				reply(w, http.StatusServiceUnavailable, map[string]string{"error": "stopping"})
			}
		}
		return
	case "fault/badjson":
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html>this is not JSON</html>\n")
		return
	case "fault/huge":
		// 11 MiB of one JSON string: past ESO's limit of 10 MiB (10485760 bytes) for an answer.
		w.Header().Set("Content-Type", "application/json")
		chunk := []byte(strings.Repeat("x", 64<<10))
		io.WriteString(w, `{"value":"`)
		for range (11 << 20) / len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
		io.WriteString(w, `"}`)
		return
	}
	b.mu.RLock()
	s, ok := b.secrets[key]
	b.mu.RUnlock()
	if !ok {
		reply(w, http.StatusNotFound, map[string]string{"error": "no such secret"})
		return
	}
	reply(w, http.StatusOK, s)
}

// put creates or replaces a secret from a JSON object of string fields, the body a PushSecret's store
// template writes. Anything else (no body, an array, a number for a value) is refused with 400.
func (b *backend) put(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if msg := badKey(key); msg != "" {
		reply(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	var s secret
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&s); err != nil || s == nil || dec.More() {
		reply(w, http.StatusBadRequest, map[string]string{"error": "the body must be one JSON object of string values"})
		return
	}
	b.mu.Lock()
	b.secrets[key] = s
	b.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// del removes a secret: 204 if it was there, 404 if not. ESO counts both as done.
func (b *backend) del(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	b.mu.Lock()
	_, ok := b.secrets[key]
	delete(b.secrets, key)
	b.mu.Unlock()
	if !ok {
		reply(w, http.StatusNotFound, map[string]string{"error": "no such secret"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// alphabet is URL-safe. It has 64 letters, so a random byte's low six bits pick one with no bias.
const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

// generate answers a fresh random value each call: {"value":"..."}. The body may ask for a length,
// {"length":24}, from 8 to 128; no body means 24. ESO's generator wants an object back, so its store
// says result.jsonPath "$", and the ExternalSecret gets one key, value.
func (b *backend) generate(w http.ResponseWriter, r *http.Request) {
	req := struct {
		Length *int `json:"length"`
	}{}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req)
	if err != nil && !errors.Is(err, io.EOF) {
		reply(w, http.StatusBadRequest, map[string]string{"error": "the body must be a JSON object, such as {\"length\":24}"})
		return
	}
	n := 24
	if req.Length != nil {
		n = *req.Length
	}
	if n < 8 || n > 128 {
		reply(w, http.StatusBadRequest, map[string]string{"error": "length must be from 8 to 128"})
		return
	}
	buf := make([]byte, n)
	rand.Read(buf) // never fails (crypto/rand's promise since Go 1.24)
	for i := range buf {
		buf[i] = alphabet[buf[i]&63]
	}
	reply(w, http.StatusOK, map[string]string{"value": string(buf)})
}

// badKey says why a key cannot be written, or "" if it can.
func badKey(key string) string {
	switch {
	case key == "":
		return "no key in the path"
	case key == "fault" || strings.HasPrefix(key, "fault/"):
		return "the keys under fault/ are kept for the fault switches"
	}
	return ""
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// recorder remembers the status a handler wrote, for the log line.
type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(p)
}

// logged writes the access log: one line a request, after it is answered. "gone" in place of a status
// means the caller hung up before any answer (ESO's timeout ran out on fault/slow, say).
func (b *backend) logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := fmt.Sprint(rec.status)
		if rec.status == 0 {
			status = "gone"
		}
		b.log.Printf("%s %s %s %s %s headers=%s", start.UTC().Format(time.RFC3339), r.Method,
			r.URL.EscapedPath(), status, time.Since(start).Round(time.Millisecond), headerNames(r))
	})
}

// headerNames lists the names of the headers a request came with, sorted. Go keeps Host apart from the
// others, so it is added back. Values are never looked at.
func headerNames(r *http.Request) string {
	names := make([]string, 0, len(r.Header)+1)
	for name := range r.Header {
		names = append(names, name)
	}
	if r.Host != "" {
		names = append(names, "Host")
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func readToken(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(b))
	if token == "" {
		return "", fmt.Errorf("%s is empty", file)
	}
	return token, nil
}

// readSeed reads the starting secrets: {"team-a/db": {"username": "...", "password": "..."}, ...}.
func readSeed(file string) (map[string]secret, error) {
	secrets := map[string]secret{}
	if file == "" {
		return secrets, nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &secrets); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	for key := range secrets {
		if msg := badKey(key); msg != "" {
			return nil, fmt.Errorf("%s: key %q: %s", file, key, msg)
		}
	}
	return secrets, nil
}

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	seed := flag.String("seed", "", "JSON file of the starting secrets: key to an object of fields")
	tokenFile := flag.String("token-file", "", "file holding the bearer token every /v1/ route wants")
	slow := flag.Duration("slow", 30*time.Second, "how long fault/slow waits before it answers")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	logger := log.New(os.Stdout, "", 0)
	if _, err := readToken(*tokenFile); err != nil {
		logger.Fatalf("lab-secrets-backend: -token-file: %v", err)
	}
	secrets, err := readSeed(*seed)
	if err != nil {
		logger.Fatalf("lab-secrets-backend: -seed: %v", err)
	}
	// SIGTERM cancels every request's context, so a fault/slow wait ends at once, then the server stops.
	// A Go program that is PID 1 gets no default handling of SIGTERM: without this, the kubelet would
	// wait out the whole grace period.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	b := &backend{tokenFile: *tokenFile, slow: *slow, log: logger, stopping: ctx, secrets: secrets}
	srv := &http.Server{
		Addr:              *addr,
		Handler:           b.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(_ net.Listener) context.Context { return ctx },
	}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()
	logger.Printf("lab-secrets-backend %s on %s, %d secrets seeded", version, *addr, len(secrets))
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		logger.Fatalf("lab-secrets-backend: %v", err)
	}
	logger.Print("lab-secrets-backend: stopped")
}
