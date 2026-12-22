package main

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
)

// A fault is a bug with a switch. It belongs to one role and carries one number that says how
// bad it is. Zero is off, and everything starts off.
type fault struct {
	role   string
	usual  int64  // the number when none is given
	number string // what the number means
	level  atomic.Int64
}

var faults = map[string]*fault{
	"slow":         {role: "pricing", usual: 50, number: "a gold customer has this many thousand past orders"},
	"errors":       {role: "stock", usual: 5, number: "one reservation in this many fails"},
	"wait":         {role: "stock", usual: 800, number: "milliseconds the warehouse needs to answer"},
	"lock":         {role: "stock", usual: 150, number: "milliseconds the shelf stays locked"},
	"leak":         {role: "worker", usual: 256, number: "KiB of receipt kept per order"},
	"panic":        {role: "worker", usual: 1, number: "the packer writes to a nil map at the next order"},
	"drop-header":  {role: "front", usual: 1, number: "pricing is called without traceparent"},
	"log-password": {role: "front", usual: 1, number: "the whole order form is logged"},
	"user-label":   {role: "front", usual: 1, number: "the latency metric is split by customer"},
	"answer":       {role: "pager", usual: 500, number: "the HTTP status the pager answers with"},
	"hang":         {role: "pager", usual: 1, number: "the pager never answers"},
}

func on(name string) bool     { return level(name) > 0 }
func level(name string) int64 { return faults[name].level.Load() }

// startFaults reads the FAULTS variable, a list such as "slow,errors=2". Faults of other roles
// are skipped, so one value can serve the whole shop.
func startFaults(role string) error {
	for item := range strings.FieldsFuncSeq(os.Getenv("FAULTS"), isComma) {
		name, _, _ := strings.Cut(item, "=")
		if f, known := faults[name]; known && f.role != role {
			continue
		}
		if err := setFault(role, item); err != nil {
			return err
		}
	}
	return nil
}

func isComma(r rune) bool { return r == ',' || r == ' ' }

// setFault takes one order: "slow", "slow=20" or "slow=off".
func setFault(role, item string) error {
	name, value, _ := strings.Cut(item, "=")
	f, known := faults[name]
	if !known || f.role != role {
		return fmt.Errorf("%s has no fault called %q", role, name)
	}
	n, err := strconv.ParseInt(value, 10, 64)
	switch {
	case value == "" || value == "on":
		n = f.usual
	case value == "off":
		n = 0
	case err != nil || n < 0:
		return fmt.Errorf("%s needs a whole number, on or off, not %q", name, value)
	}
	f.level.Store(n)
	slog.Warn("fault switched", "fault", name, "level", n)
	return nil
}

func listFaults(w io.Writer, role string) {
	for _, name := range slices.Sorted(maps.Keys(faults)) {
		if f := faults[name]; f.role == role {
			state := "off"
			if n := f.level.Load(); n > 0 {
				state = strconv.FormatInt(n, 10)
			}
			fmt.Fprintf(w, "%-13s %-5s %s\n", name, state, f.number)
		}
	}
}

// changeFaults is POST /faults on the admin port. The body is a list, as in FAULTS.
func changeFaults(w http.ResponseWriter, r *http.Request, role string) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1000))
	for item := range strings.FieldsFuncSeq(string(body), isComma) {
		if err := setFault(role, item); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	listFaults(w, role)
}

// runFault is the client of that endpoint: kubectl exec deploy/pricing -- /teashop fault slow
func runFault(args []string) error {
	admin := "http://" + env("ADMIN_ADDR", "localhost:8081") + "/faults"
	resp, err := http.Get(admin)
	if err == nil && len(args) > 0 {
		resp.Body.Close()
		resp, err = http.Post(admin, "text/plain", strings.NewReader(strings.Join(args, ",")))
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return errors.New(strings.TrimSpace(string(answer)))
	}
	fmt.Print(string(answer))
	return err
}
