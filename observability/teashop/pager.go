package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// notification is the part of Alertmanager's webhook body that the pager reads.
type notification struct {
	Alerts []struct {
		Status      string            `json:"status"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		StartsAt    time.Time         `json:"startsAt"`
		EndsAt      time.Time         `json:"endsAt"`
	} `json:"alerts"`
}

// pager prints one line per alert. The alert named Watchdog always fires, so it is no page: it is
// the proof that Prometheus, Alertmanager and the way here still work. The pager speaks up when
// it stops coming.
type pager struct {
	out     io.Writer
	deadman time.Duration

	mu     sync.Mutex
	seen   time.Time // the last Watchdog, or the start of the program
	silent bool
}

func runPager(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("pager", flag.ExitOnError)
	deadman := flags.Duration("deadman", 3*time.Minute, "longest silence of the Watchdog alert")
	_ = flags.Parse(args)
	if err := startFaults("pager"); err != nil {
		return err
	}
	p := &pager{out: os.Stdout, deadman: *deadman, seen: time.Now()}
	go func() {
		for range time.Tick(time.Second) {
			p.checkWatchdog(time.Now())
		}
	}()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /alerts", p.receive)
	mux.HandleFunc("POST /deadman", p.receive) // the same, for a route of its own
	return serve(ctx, "pager", mux)
}

// say prints one line of at most 99 characters, the UTC time first.
func (p *pager) say(format string, args ...any) {
	line := []rune(time.Now().UTC().Format("15:04:05 ") + fmt.Sprintf(format, args...))
	if len(line) > 99 {
		line = append(line[:96], '.', '.', '.')
	}
	fmt.Fprintln(p.out, string(line))
}

func (p *pager) receive(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	switch status := int(level("answer")); {
	case on("hang"):
		start := time.Now()
		<-r.Context().Done()
		p.say("HUNG     %s, the caller left after %s", r.URL.Path, round(time.Since(start)))
		return
	case status >= 400 && status <= 599:
		p.say("REFUSED  %s with %d", r.URL.Path, status)
		http.Error(w, "the pager was told to answer this", status)
		return
	}
	var n notification
	if err := json.Unmarshal(body, &n); err != nil {
		p.say("BAD      %s: %v", r.URL.Path, err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	now := time.Now()
	for _, a := range n.Alerts {
		name := a.Labels["alertname"]
		who := strings.TrimSpace(a.Labels["severity"] + " " + a.Labels["job"])
		switch {
		case name == "Watchdog":
			p.heardWatchdog(now)
		case a.Status == "resolved":
			p.say("RESOLVED %s %s lasted %s", name, who, round(a.EndsAt.Sub(a.StartsAt)))
		default:
			p.say("FIRING   %s %s for %s: %s", name, who, round(now.Sub(a.StartsAt)),
				a.Annotations["summary"])
		}
	}
}

func (p *pager) heardWatchdog(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	word := "alive"
	if p.silent {
		word = "back"
	}
	p.say("WATCHDOG %s, %s since the last sign", word, round(now.Sub(p.seen)))
	p.seen, p.silent = now, false
}

func (p *pager) checkWatchdog(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if silence := now.Sub(p.seen); silence > p.deadman && !p.silent {
		p.silent = true
		p.say("DEADMAN  no Watchdog for %s: the alert pipeline is broken", round(silence))
	}
}

func round(d time.Duration) time.Duration { return d.Round(time.Second) }
