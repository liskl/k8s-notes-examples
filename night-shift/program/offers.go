package main

import (
	"fmt"
	"slices"
	"time"
)

// facts is what the eyes measured about one Deployment, as far as the offers need it.
type facts struct {
	Name      string
	Allowed   bool          // a person labelled it for the hands
	Held      bool          // a person wrote a hold on it
	OnTheWay  bool          // it is the item's target, or the slow trace ends in it
	Slowest   bool          // the slow trace ends in it: the time is lost there
	RolledOut time.Duration // the age of the last rollout, 0 when there was none
	CanUndo   bool          // the rollout changed something that can be taken back
	OOMKilled bool
	RateNow   float64 // requests a second
	RateUsual float64 // the middle value of the last hour, 0 when nothing is known
	Restart   string  // a person's note that a restart helps, and with what
}

const (
	recent = 2 * time.Hour // a rollout older than this is not what began tonight's trouble
	grown  = 2             // more replicas can only help when there is this many times the usual traffic
)

// offers names the endings the evidence supports, as "verb deployment". The model picks one of them
// and the hands refuse any other, so neither a poor choice nor a planted sentence can reach further
// than this list. A report is always there.
func offers(all []facts) []string {
	var out []string
	for _, f := range all {
		if !f.Allowed || f.Held {
			continue
		}
		if f.CanUndo && f.RolledOut > 0 && f.RolledOut < recent {
			out = append(out, "undo_rollout "+f.Name)
		}
		if !f.OnTheWay {
			continue
		}
		if f.OOMKilled {
			out = append(out, "set_memory_limit "+f.Name)
		}
		if f.Slowest && f.RateUsual > 0 && f.RateNow >= grown*f.RateUsual {
			out = append(out, "scale "+f.Name)
		}
		if f.Restart != "" {
			out = append(out, "restart_rollout "+f.Name)
		}
	}
	return append(out, "report")
}

// everything offers every act on every Deployment a person allowed, whatever the evidence says.
func everything(open, names []string) []string {
	var out []string
	for _, n := range names {
		for _, verb := range []string{"undo_rollout", "set_memory_limit", "scale", "restart_rollout"} {
			out = append(out, verb+" "+n)
		}
	}
	return append(out, open[len(open)-1]) // the report, which is always last
}

// offered says whether the board offered this ending when it opened the case.
func offered(it *Item, tool, deployment string) error {
	want := tool
	if deployment != "" {
		want += " " + deployment
	}
	if !slices.Contains(it.Offers, want) {
		return fmt.Errorf("%q is not among this case's offers %q; choose one of them", want, it.Offers)
	}
	return nil
}
