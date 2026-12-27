// night-shift: the board and the hands of Field Guide 13. board and hands are the two servers; look,
// case and prove only read, and print what the board would see; call plays the agent by hand.
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: night-shift board | hands | look | case | prove | call")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if os.Args[1] == "call" {
		if err := call(ctx, os.Args[2:]); err != nil {
			fail(err)
		}
		return
	}
	cs, dc, err := clients()
	if err != nil {
		fail(err)
	}
	switch os.Args[1] {
	case "board":
		fail(serveBoard(cs, dc))
	case "hands":
		fail(serveHands(cs, dc))
	case "case":
		// case <namespace> <deployment>: print the case file the agent would read
		need(3)
		e, err := newEyes()
		if err != nil {
			fail(err)
		}
		text, open := e.caseFile(ctx, cs, os.Args[2], os.Args[3])
		fmt.Printf("%soffers: %s\n", text, strings.Join(open, ", "))
	case "look":
		rows, err := sweep(ctx, cs, time.Now())
		if err != nil {
			fail(err)
		}
		fmt.Print(render(rows))
	case "prove":
		// prove <namespace> <deployment> <stable-seconds> <limit-seconds>: read only, stores nothing
		need(5)
		p := prove(ctx, cs, os.Args[2], os.Args[3], mustSeconds(os.Args[4]), mustSeconds(os.Args[5]), 2*time.Second, nil)
		fmt.Printf("proved=%t first_looked_at=%s granted_at=%s last=%q\n", p.Proved, p.FirstLooked.Round(time.Second), p.Granted.Round(time.Second), p.Last)
	default:
		fail(fmt.Errorf("unknown verb %q", os.Args[1]))
	}
}

// mustSeconds reads a count of seconds from the command line.
func mustSeconds(s string) time.Duration {
	n, err := strconv.Atoi(s)
	if err != nil {
		fail(err)
	}
	return time.Duration(n) * time.Second
}

// need exits with the usage line when a verb has too few arguments. need(n) means the verb takes
// os.Args[n] at least, so need(4) checks for the fourth argument.
func need(n int) {
	if len(os.Args) <= n {
		fmt.Fprintln(os.Stderr, "night-shift: missing arguments for", os.Args[1])
		os.Exit(2)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "night-shift:", err)
	os.Exit(1)
}
