package main

// Real files laid out as the kubelet lays out a Secret volume, in the test's own temporary folder, and a
// real (refused) connection for db. Nothing is faked. The live database path is proven on the lab.

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// Every value the tests use. The redaction test fails if any of them shows up in any output.
var values = []string{"made-up-password-one", "made-up-password-two", "made-up-user-x", "made-up-env-secret",
	"made-up-nested-value", "made-up-added-value"}

func mapEnv(m map[string]string) env {
	return func(name string) (string, bool) { v, ok := m[name]; return v, ok }
}

// volume is a Secret volume as the kubelet writes it: the files in a timestamped folder, ..data
// pointing at it, and a link per key through ..data.
type volume struct {
	t   *testing.T
	dir string
	gen int
}

func newVolume(t *testing.T, files map[string]string) *volume {
	v := &volume{t: t, dir: t.TempDir()}
	v.write(files)
	return v
}

// write makes a new timestamped folder and swaps ..data to it in one rename, as an update does.
func (v *volume) write(files map[string]string) {
	t := v.t
	t.Helper()
	v.gen++
	folder := "..2026_11_27_10_00_0" + string(rune('0'+v.gen))
	tops := map[string]bool{}
	for name, value := range files {
		p := filepath.Join(v.dir, folder, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		tops[strings.SplitN(name, "/", 2)[0]] = true
	}
	tmp := filepath.Join(v.dir, "..data_tmp")
	if err := os.Symlink(folder, tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(v.dir, "..data")); err != nil {
		t.Fatal(err)
	}
	// The links per key: add the new ones, remove the ones no longer in the Secret.
	entries, _ := os.ReadDir(v.dir)
	for _, e := range entries {
		if n := e.Name(); !strings.HasPrefix(n, "..") && !tops[n] {
			os.Remove(filepath.Join(v.dir, n))
		}
	}
	for top := range tops {
		link := filepath.Join(v.dir, top)
		if _, err := os.Lstat(link); err != nil {
			if err := os.Symlink(filepath.Join("..data", top), link); err != nil {
				t.Fatal(err)
			}
		}
	}
	if v.gen > 1 {
		os.RemoveAll(filepath.Join(v.dir, "..2026_11_27_10_00_0"+string(rune('0'+v.gen-1))))
	}
}

func TestFingerprint(t *testing.T) {
	// The SHA-256 of "abc" starts ba7816bf; anyone can check with sha256sum.
	if got := fingerprint([]byte("abc")); got != "ba7816bf" {
		t.Errorf("fingerprint(abc) = %s", got)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "password")
	os.WriteFile(p, []byte("abc"), 0o600)
	var out, errb bytes.Buffer
	code := fingerprintCmd([]string{p, "-", filepath.Join(dir, "nope")}, strings.NewReader("abc"), &out, &errb)
	want := p + " len=3 fp=ba7816bf\n- len=3 fp=ba7816bf\n"
	if code != 1 || out.String() != want || errb.String() != filepath.Join(dir, "nope")+": no such file or directory\n" {
		t.Errorf("code %d\nstdout %q\nstderr %q", code, out.String(), errb.String())
	}
}

func TestReadDir(t *testing.T) {
	v := newVolume(t, map[string]string{"password": "made-up-password-one", "username": "made-up-user-x",
		"sub/nested": "made-up-nested-value", ".hidden": "x"})
	got := readDir(v.dir)
	var names []string
	for _, s := range got {
		names = append(names, strings.TrimPrefix(s.name, v.dir+"/")+"="+s.fp)
	}
	want := []string{".hidden=" + fingerprint([]byte("x")), "password=" + fingerprint([]byte("made-up-password-one")),
		"sub/nested=" + fingerprint([]byte("made-up-nested-value")), "username=" + fingerprint([]byte("made-up-user-x"))}
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Errorf("got  %v\nwant %v", names, want)
	}
	if got := readDir(filepath.Join(v.dir, "missing")); len(got) != 1 || got[0].problem != "no such file or directory" {
		t.Errorf("a missing folder: %+v", got)
	}
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func TestWatchChanges(t *testing.T) {
	v := newVolume(t, map[string]string{"password": "made-up-password-one", "username": "made-up-user-x"})
	c := &fakeClock{t: time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)}
	cfg := watchConfig{env: []string{"DB_PASS", "NOT_SET"}, dirs: []string{v.dir}, reread: true}
	environ := map[string]string{"DB_PASS": "made-up-password-one"}
	w := newWatcher(cfg, mapEnv(environ), c.now)
	one, two := fingerprint([]byte("made-up-password-one")), fingerprint([]byte("made-up-password-two"))
	user := fingerprint([]byte("made-up-user-x"))
	pw, un := filepath.Join(v.dir, "password"), filepath.Join(v.dir, "username")
	pad := func(s string) string { return s + strings.Repeat(" ", len(pw)-len(s)) }

	first := w.step(true)
	want := []string{
		"10:00:00 env  " + pad("DB_PASS") + " len=20  fp=" + one + " seen=10:00:00",
		"10:00:00 env  " + pad("NOT_SET") + " unset",
		"10:00:00 file " + pw + " len=20  fp=" + one + " seen=10:00:00",
		"10:00:00 file " + un + " len=14  fp=" + user + " seen=10:00:00",
	}
	if strings.Join(first, "\n") != strings.Join(want, "\n") {
		t.Fatalf("first table:\n%s\nwant\n%s", strings.Join(first, "\n"), strings.Join(want, "\n"))
	}

	c.t = c.t.Add(2 * time.Second)
	if lines := w.step(false); lines != nil {
		t.Errorf("nothing changed, yet: %q", lines)
	}

	// The Secret changes: the file follows, the env var does not (even if the process's env did).
	environ["DB_PASS"] = "made-up-password-two"
	v.write(map[string]string{"password": "made-up-password-two", "username": "made-up-user-x"})
	c.t = c.t.Add(2 * time.Second)
	got := w.step(false)
	want = []string{
		"10:00:04 changed file " + pw + ": " + one + " -> " + two,
		"10:00:04 env  " + pad("DB_PASS") + " len=20  fp=" + one + " seen=10:00:00",
		"10:00:04 env  " + pad("NOT_SET") + " unset",
		"10:00:04 file " + pw + " len=20  fp=" + two + " seen=10:00:04",
		"10:00:04 file " + un + " len=14  fp=" + user + " seen=10:00:00",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("after the change:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Back to the first value: it keeps the time it was first seen.
	v.write(map[string]string{"password": "made-up-password-one", "extra": "made-up-added-value"})
	c.t = c.t.Add(2 * time.Second)
	got = w.step(false)
	for _, want := range []string{
		"10:00:06 added file " + filepath.Join(v.dir, "extra") + ": " + fingerprint([]byte("made-up-added-value")),
		"10:00:06 changed file " + pw + ": " + two + " -> " + one,
		"10:00:06 removed file " + un + ": was " + user,
		"file " + pad(pw) + " len=20  fp=" + one + " seen=10:00:00",
	} {
		if !strings.Contains(strings.Join(got, "\n"), want) {
			t.Errorf("no line %q in\n%s", want, strings.Join(got, "\n"))
		}
	}

	// The web page is the last table, without the times in front.
	rec := httptest.NewRecorder()
	w.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if body := rec.Body.String(); !strings.HasPrefix(body, "env  ") || !strings.Contains(body, "fp="+one+" seen=10:00:00\n") {
		t.Errorf("page:\n%s", body)
	}
	rec = httptest.NewRecorder()
	w.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Body.String() != "ok\n" {
		t.Errorf("healthz: %q", rec.Body.String())
	}
}

// DEMO_REREAD=false: the app that reads its files once never sees the change.
func TestWatchReadOnce(t *testing.T) {
	v := newVolume(t, map[string]string{"password": "made-up-password-one"})
	c := &fakeClock{t: time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)}
	w := newWatcher(watchConfig{dirs: []string{v.dir}, reread: false}, mapEnv(nil), c.now)
	w.step(true)
	v.write(map[string]string{"password": "made-up-password-two"})
	if lines := w.step(false); lines != nil {
		t.Errorf("read once, yet: %q", lines)
	}
	if !strings.Contains(w.table, fingerprint([]byte("made-up-password-one"))) {
		t.Errorf("table: %s", w.table)
	}
}

func TestParseWatch(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		ok   bool
		want watchConfig
	}{
		{map[string]string{"DEMO_ENV": "A, B,,"}, true, watchConfig{env: []string{"A", "B"}, every: 2 * time.Second, reread: true, addr: ":8080"}},
		{map[string]string{"DEMO_DIR": "/creds,/sub", "DEMO_EVERY": "500ms", "DEMO_REREAD": "false", "DEMO_ADDR": ":9090"}, true,
			watchConfig{dirs: []string{"/creds", "/sub"}, every: 500 * time.Millisecond, addr: ":9090"}},
		{map[string]string{}, false, watchConfig{}},
		{map[string]string{"DEMO_ENV": "A", "DEMO_EVERY": "0s"}, false, watchConfig{}},
		{map[string]string{"DEMO_ENV": "A", "DEMO_EVERY": "soon"}, false, watchConfig{}},
		{map[string]string{"DEMO_ENV": "A", "DEMO_REREAD": "maybe"}, false, watchConfig{}},
	} {
		got, err := parseWatch(mapEnv(tc.env))
		if (err == nil) != tc.ok {
			t.Errorf("%v: err %v", tc.env, err)
			continue
		}
		if tc.ok && (strings.Join(got.env, ",") != strings.Join(tc.want.env, ",") ||
			strings.Join(got.dirs, ",") != strings.Join(tc.want.dirs, ",") ||
			got.every != tc.want.every || got.reread != tc.want.reread || got.addr != tc.want.addr) {
			t.Errorf("%v:\n got %+v\nwant %+v", tc.env, got, tc.want)
		}
	}
}

func TestParseDB(t *testing.T) {
	for _, tc := range []struct {
		env       map[string]string
		ok, files bool
		every     time.Duration
		query     string
	}{
		{map[string]string{}, true, false, 5 * time.Second, "select count(*) from notes"},
		{map[string]string{"DEMO_DB_USER_FILE": "/c/username", "DEMO_DB_PASSWORD_FILE": "/c/password", "DEMO_EVERY": "1s",
			"DEMO_DB_QUERY": "select 1"}, true, true, time.Second, "select 1"},
		{map[string]string{"DEMO_DB_USER_FILE": "/c/username"}, false, false, 0, ""},
		{map[string]string{"DEMO_DB_PASSWORD_FILE": "/c/password"}, false, false, 0, ""},
		{map[string]string{"DEMO_EVERY": "-1s"}, false, false, 0, ""},
	} {
		got, err := parseDB(mapEnv(tc.env))
		if (err == nil) != tc.ok {
			t.Errorf("%v: err %v", tc.env, err)
			continue
		}
		if tc.ok && (got.fromFiles() != tc.files || got.every != tc.every || got.query != tc.query || !got.reread) {
			t.Errorf("%v: %+v", tc.env, got)
		}
	}
}

func TestReadLogin(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "username"), []byte("made-up-user-x"), 0o600)
	os.WriteFile(filepath.Join(dir, "password"), []byte("made-up-password-one\n"), 0o600)
	l, err := readLogin(dbConfig{userFile: filepath.Join(dir, "username"), passwordFile: filepath.Join(dir, "password")})
	if err != nil || l.user != "made-up-user-x" || l.password != "made-up-password-one" {
		t.Errorf("%+v %v", l, err)
	}
	if _, err := readLogin(dbConfig{userFile: filepath.Join(dir, "nope"), passwordFile: filepath.Join(dir, "password")}); err == nil {
		t.Error("a missing file should fail")
	}
}

func TestDBLines(t *testing.T) {
	at := time.Date(2026, 11, 27, 10, 14, 11, 0, time.UTC)
	until := pgtype.Timestamptz{Time: time.Date(2026, 11, 27, 10, 16, 10, 0, time.UTC), Valid: true}
	for _, tc := range []struct {
		kind, user, until, result string
		err                       error
		want                      string
	}{
		{"session", "v-app-DBTE", "", "3", nil, "10:14:11 session v-app-DBTE ok result=3"},
		{"new", "v-app-so2g", validUntil(until), "3", nil, "10:14:11 new     v-app-so2g valid-until=10:16:10 ok result=3"},
		{"new", "v-app-x", validUntil(pgtype.Timestamptz{}), "3", nil, "10:14:11 new     v-app-x valid-until=none ok result=3"},
		{"new", "v-app-x", validUntil(pgtype.Timestamptz{Valid: true, InfinityModifier: pgtype.Infinity}), "1", nil,
			"10:14:11 new     v-app-x valid-until=infinity ok result=1"},
		{"session", "v-app-DBTE", "", "", &pgconn.PgError{Code: "42501", Message: "permission denied for table notes"},
			"10:14:11 session v-app-DBTE error 42501 permission denied for table notes"},
		{"new", "v-app-DBTE", "", "", &pgconn.PgError{Code: "28P01", Message: `password authentication failed for user "v-app-DBTE"`},
			`10:14:11 new     v-app-DBTE error 28P01 password authentication failed for user "v-app-DBTE"`},
		{"new", "?", "", "", errors.New("open /creds/password:\nno such file"), "10:14:11 new     ? error open /creds/password: no such file"},
	} {
		if got := line(at, tc.kind, tc.user, tc.until, tc.result, tc.err); got != tc.want {
			t.Errorf("\n got %s\nwant %s", got, tc.want)
		}
	}
	if got := cut(strings.Repeat("x", 120), 100); len(got) != 100 || !strings.HasSuffix(got, "...") {
		t.Errorf("cut: %q", got)
	}
}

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

// No output of any command ever holds a value: watch's log and page across a change, fingerprint, db's
// lines on a refused connection, usage and version.
func TestNoValueInAnyOutput(t *testing.T) {
	var all []string
	v := newVolume(t, map[string]string{"password": "made-up-password-one", "username": "made-up-user-x",
		"sub/nested": "made-up-nested-value"})

	// watch, through run, for real: its log while the Secret changes, and its page.
	out, errb := &syncBuffer{}, &syncBuffer{}
	environ := mapEnv(map[string]string{"DEMO_ENV": "DB_PASS", "DB_PASS": "made-up-env-secret", "DEMO_DIR": v.dir,
		"DEMO_EVERY": "20ms", "DEMO_ADDR": "127.0.0.1:0"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int)
	go func() { done <- run(ctx, []string{"watch"}, environ, nil, out, errb) }()
	time.Sleep(100 * time.Millisecond)
	v.write(map[string]string{"password": "made-up-password-two", "extra": "made-up-added-value"})
	time.Sleep(200 * time.Millisecond)
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("watch exited %d: %s", code, errb)
	}
	if !strings.Contains(out.String(), "changed file "+filepath.Join(v.dir, "password")) {
		t.Errorf("watch did not see the change:\n%s", out)
	}
	all = append(all, out.String(), errb.String())
	if strings.Contains(out.String(), "made-up-user-x") {
		t.Errorf("watch printed a user name it read from a file:\n%s", out)
	}

	w := newWatcher(watchConfig{env: []string{"DB_PASS"}, dirs: []string{v.dir}, reread: true}, environ, time.Now)
	w.step(true)
	rec := httptest.NewRecorder()
	w.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	all = append(all, rec.Body.String())

	var fo, fe bytes.Buffer
	fingerprintCmd([]string{filepath.Join(v.dir, "password"), "-"}, strings.NewReader("made-up-env-secret"), &fo, &fe)
	all = append(all, fo.String(), fe.String())

	// db against a port where nothing listens: the login is read, sent nowhere, and not printed.
	t.Setenv("PGHOST", "127.0.0.1")
	t.Setenv("PGPORT", "1")
	t.Setenv("PGPASSWORD", "made-up-env-secret")
	dbEnv := mapEnv(map[string]string{"PGHOST": "127.0.0.1", "PGPORT": "1", "DEMO_EVERY": "50ms",
		"DEMO_DB_USER_FILE": filepath.Join(v.dir, "username"), "DEMO_DB_PASSWORD_FILE": filepath.Join(v.dir, "password")})
	v.write(map[string]string{"password": "made-up-password-one", "username": "made-up-user-x"})
	var do, de bytes.Buffer
	ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if code := run(ctx, []string{"db"}, dbEnv, nil, &do, &de); code != 0 {
		t.Errorf("db exited %d: %s", code, de.String())
	}
	if !strings.Contains(do.String(), "session made-up-user-x error connect:") ||
		!strings.Contains(do.String(), "new     made-up-user-x error connect:") {
		t.Errorf("db lines:\n%s", do.String())
	}
	all = append(all, do.String(), de.String())

	for _, args := range [][]string{{"version"}, {"help"}, {}, {"nope"}} {
		var o, e bytes.Buffer
		run(context.Background(), args, mapEnv(nil), nil, &o, &e)
		all = append(all, o.String(), e.String())
	}

	text := strings.Join(all, "\n")
	for _, value := range values {
		if value == "made-up-user-x" {
			continue // a user name is printed on purpose: db's lines need it
		}
		if strings.Contains(text, value) {
			t.Errorf("an output holds the value %q:\n%s", value, text)
		}
	}
}
