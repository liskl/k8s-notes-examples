// external-secrets-demo is Field Guide 10's demo image: one binary that shows what a Pod really sees of
// a Secret, and never prints a value.
//
//	external-secrets-demo watch                 report env vars and mounted Secret files, again on every change
//	external-secrets-demo db                    hold one database session, and log in anew every few seconds
//	external-secrets-demo fingerprint FILE...   the length and fingerprint of files (- reads stdin)
//	external-secrets-demo version
//
// A value is shown only as its length and its fingerprint: the first 8 hex digits of its SHA-256. Two
// equal fingerprints mean the same value; a new fingerprint means the value changed. The reader can
// check one by hand: printf %s "$value" | sha256sum | cut -c1-8. A fingerprint of a short, guessable
// value can be guessed back, so this is for a lab with made-up values, not for production logs.
//
// watch and db take their settings from env vars, so a Deployment's env: block is the whole config
// (README.md lists them). Times are UTC, HH:MM:SS.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// version is set by the build: -ldflags "-X main.version=1.0.0".
var version = "dev"

const usage = `usage: external-secrets-demo <command>

  watch        report env vars (DEMO_ENV) and mounted Secret files (DEMO_DIR), again on every change
  db           hold one PostgreSQL session and open a new one every DEMO_EVERY; say who logged in
  fingerprint  print the length and fingerprint of each file (- reads stdin)
  version      print the version (so does -version)

Settings come from env vars; README.md lists them. No command ever prints a value.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.LookupEnv, os.Stdin, os.Stdout, os.Stderr))
}

// env looks up one env var: os.LookupEnv in the image, a map in the tests.
type env func(name string) (string, bool)

func (e env) get(name string) string {
	v, _ := e(name)
	return v
}

func run(ctx context.Context, args []string, getenv env, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "watch":
		return watchCmd(ctx, getenv, stdout, stderr)
	case "db":
		return dbCmd(ctx, getenv, stdout, stderr)
	case "fingerprint":
		return fingerprintCmd(args[1:], stdin, stdout, stderr)
	case "version", "-version", "--version":
		fmt.Fprintln(stdout, version)
		return 0
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "external-secrets-demo: no such command: %s\n\n%s", args[0], usage)
	return 2
}

// fingerprint is the first 8 hex digits of the value's SHA-256.
func fingerprint(v []byte) string {
	sum := sha256.Sum256(v)
	return hex.EncodeToString(sum[:4])
}

func clock(t time.Time) string { return t.UTC().Format(time.TimeOnly) }

// ---- fingerprint ---------------------------------------------------------------------------------

func fingerprintCmd(files []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(files) == 0 {
		fmt.Fprintln(stderr, "usage: external-secrets-demo fingerprint FILE...   (- reads stdin)")
		return 2
	}
	code := 0
	for _, f := range files {
		var b []byte
		var err error
		if f == "-" {
			b, err = io.ReadAll(stdin)
		} else {
			b, err = os.ReadFile(f)
		}
		if err != nil {
			fmt.Fprintf(stderr, "%s: %s\n", f, reason(err))
			code = 1
			continue
		}
		fmt.Fprintf(stdout, "%s len=%d fp=%s\n", f, len(b), fingerprint(b))
	}
	return code
}

// reason is an error without the path it names, which the line has already printed.
func reason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// ---- watch ---------------------------------------------------------------------------------------

type watchConfig struct {
	env    []string      // DEMO_ENV: names of env vars to report
	dirs   []string      // DEMO_DIR: directories of mounted Secret files
	every  time.Duration // DEMO_EVERY
	reread bool          // DEMO_REREAD: false reads the files once, at start
	addr   string        // DEMO_ADDR: where the table is served
}

func list(s string) []string {
	var out []string
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// every reads a duration env var, with a default, and refuses zero or less.
func every(getenv env, name string, dflt time.Duration) (time.Duration, error) {
	s := getenv.get(name)
	if s == "" {
		return dflt, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s=%q: want a duration above zero, such as 2s", name, s)
	}
	return d, nil
}

func reread(getenv env) (bool, error) {
	s := getenv.get("DEMO_REREAD")
	if s == "" {
		return true, nil
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		return false, fmt.Errorf("DEMO_REREAD=%q: want true or false", s)
	}
	return b, nil
}

func parseWatch(getenv env) (watchConfig, error) {
	c := watchConfig{env: list(getenv.get("DEMO_ENV")), dirs: list(getenv.get("DEMO_DIR")), addr: getenv.get("DEMO_ADDR")}
	if c.addr == "" {
		c.addr = ":8080"
	}
	var err error
	if c.every, err = every(getenv, "DEMO_EVERY", 2*time.Second); err != nil {
		return c, err
	}
	if c.reread, err = reread(getenv); err != nil {
		return c, err
	}
	if len(c.env) == 0 && len(c.dirs) == 0 {
		return c, errors.New("nothing to watch: set DEMO_ENV, DEMO_DIR or both")
	}
	return c, nil
}

// seen is what watch keeps of one key. The value itself is never kept: only its length and fingerprint.
type seen struct {
	source, name string // "env" or "file"; the env var's name or the file's path
	length       int
	fp           string // "" when there is no value: see problem
	problem      string // "unset", or why the file could not be read
}

func (s seen) key() string { return s.source + " " + s.name }

func look(source, name string, v []byte) seen {
	return seen{source: source, name: name, length: len(v), fp: fingerprint(v)}
}

// readDir reads a directory as a Pod sees a Secret volume. The kubelet writes the files into a hidden
// folder named for the time (..2026_11_27_10_00_00.123), points the link ..data at it, and makes each
// key a link through ..data:
//
//	/creds/password   -> ..data/password
//	/creds/..data     -> ..2026_11_27_10_00_00.123
//	/creds/..2026_11_27_10_00_00.123/password
//
// An update writes a new folder and swaps ..data in one rename, so reading through the key's own name
// always gets a whole old or a whole new file. So the names starting ".." are skipped, links are
// followed, and a folder (a key with a path like sub/x, from items:) is read one level down.
func readDir(dir string) []seen {
	names, err := os.ReadDir(dir)
	if err != nil {
		return []seen{{source: "file", name: dir, problem: reason(err)}}
	}
	var out []seen
	for _, d := range names {
		if strings.HasPrefix(d.Name(), "..") {
			continue
		}
		p := filepath.Join(dir, d.Name())
		st, err := os.Stat(p) // follows the links
		switch {
		case err != nil:
			out = append(out, seen{source: "file", name: p, problem: reason(err)})
		case st.IsDir():
			inner, err := os.ReadDir(p)
			if err != nil {
				out = append(out, seen{source: "file", name: p, problem: reason(err)})
			}
			for _, e := range inner {
				if q := filepath.Join(p, e.Name()); !strings.HasPrefix(e.Name(), "..") {
					if st, err := os.Stat(q); err == nil && !st.IsDir() {
						out = append(out, readFile(q))
					}
				}
			}
		default:
			out = append(out, readFile(p))
		}
	}
	return out
}

func readFile(p string) seen {
	b, err := os.ReadFile(p)
	if err != nil {
		return seen{source: "file", name: p, problem: reason(err)}
	}
	return look("file", p, b)
}

type watcher struct {
	cfg   watchConfig
	now   func() time.Time
	env   []seen                          // read once, at start: a process's env never changes
	files []seen                          // the last read of the files
	first map[string]map[string]time.Time // key -> fingerprint -> when this process first saw it

	mu    sync.Mutex
	table string // the last table, for the web page
}

func newWatcher(cfg watchConfig, getenv env, now func() time.Time) *watcher {
	w := &watcher{cfg: cfg, now: now, first: map[string]map[string]time.Time{}}
	for _, name := range cfg.env {
		v, ok := getenv(name)
		if !ok {
			w.env = append(w.env, seen{source: "env", name: name, problem: "unset"})
			continue
		}
		w.env = append(w.env, look("env", name, []byte(v)))
	}
	return w
}

func (w *watcher) readFiles() []seen {
	var out []seen
	for _, dir := range w.cfg.dirs {
		out = append(out, readDir(dir)...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// step reads the files (unless they are read once only) and returns the lines to print: the whole
// table at the first step, and after that, when anything changed, one line a change and the table again.
// Nothing changed, nothing printed.
func (w *watcher) step(firstStep bool) []string {
	now := w.now()
	old := w.files
	if firstStep || w.cfg.reread {
		w.files = w.readFiles()
	}
	all := append(append([]seen{}, w.env...), w.files...)
	for _, s := range all {
		if s.fp == "" {
			continue
		}
		if w.first[s.key()] == nil {
			w.first[s.key()] = map[string]time.Time{}
		}
		if _, ok := w.first[s.key()][s.fp]; !ok {
			w.first[s.key()][s.fp] = now
		}
	}
	var lines []string
	if !firstStep {
		lines = changes(old, w.files)
		if len(lines) == 0 {
			return nil
		}
	}
	table := w.render(all)
	w.mu.Lock()
	w.table = strings.Join(table, "\n") + "\n"
	w.mu.Unlock()
	lines = append(lines, table...)
	for i := range lines {
		lines[i] = clock(now) + " " + lines[i]
	}
	return lines
}

func state(s seen) string {
	if s.fp == "" {
		return s.problem
	}
	return s.fp
}

// changes compares two reads of the files: a key whose fingerprint moved, a key that came, a key that went.
func changes(old, cur []seen) []string {
	before := map[string]seen{}
	for _, s := range old {
		before[s.key()] = s
	}
	var lines []string
	for _, s := range cur {
		o, ok := before[s.key()]
		delete(before, s.key())
		switch {
		case !ok:
			lines = append(lines, fmt.Sprintf("added %s: %s", s.key(), state(s)))
		case state(o) != state(s):
			lines = append(lines, fmt.Sprintf("changed %s: %s -> %s", s.key(), state(o), state(s)))
		}
	}
	var gone []string
	for k, s := range before {
		gone = append(gone, fmt.Sprintf("removed %s: was %s", k, state(s)))
	}
	sort.Strings(gone)
	return append(lines, gone...)
}

// render writes one line a key, the names lined up: source, name, length, fingerprint, and when this
// process first saw that fingerprint for that key.
func (w *watcher) render(all []seen) []string {
	width := 0
	for _, s := range all {
		width = max(width, len(s.name))
	}
	var out []string
	for _, s := range all {
		if s.fp == "" {
			out = append(out, fmt.Sprintf("%-4s %-*s %s", s.source, width, s.name, s.problem))
			continue
		}
		out = append(out, fmt.Sprintf("%-4s %-*s len=%-3d fp=%s seen=%s",
			s.source, width, s.name, s.length, s.fp, clock(w.first[s.key()][s.fp])))
	}
	return out
}

func (w *watcher) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(rw http.ResponseWriter, _ *http.Request) { io.WriteString(rw, "ok\n") })
	mux.HandleFunc("GET /{$}", func(rw http.ResponseWriter, _ *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(rw, w.table)
	})
	return mux
}

func watchCmd(ctx context.Context, getenv env, stdout, stderr io.Writer) int {
	cfg, err := parseWatch(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "watch: %v\n", err)
		return 2
	}
	w := newWatcher(cfg, getenv, time.Now)
	out := log.New(stdout, "", 0)
	files := "re-read every " + cfg.every.String()
	if !cfg.reread {
		files = "read once, at start"
	}
	out.Printf("%s watch %s: env %s (read once, at start); files in %s (%s); table on %s",
		clock(time.Now()), version, strings.Join(or(cfg.env, "-"), ","), strings.Join(or(cfg.dirs, "-"), ","), files, cfg.addr)

	srv := &http.Server{Addr: cfg.addr, Handler: w.handler(), ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()

	tick := time.NewTicker(cfg.every)
	defer tick.Stop()
	for firstStep := true; ; firstStep = false {
		for _, line := range w.step(firstStep) {
			out.Print(line)
		}
		select {
		case <-ctx.Done():
			return 0
		case err := <-errc:
			fmt.Fprintf(stderr, "watch: %v\n", err)
			return 1
		case <-tick.C:
		}
	}
}

func or(items []string, dflt string) []string {
	if len(items) == 0 {
		return []string{dflt}
	}
	return items
}
