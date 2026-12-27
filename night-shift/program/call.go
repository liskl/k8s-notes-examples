package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// call plays the agent: it calls one tool of the server in this Pod and prints the answer.
//
//	call open_case item=pod-62db60dffe70
//	call undo_rollout token=... deployment=stock cause="the new tag does not exist"
//
// Without a tool it lists what there is.
func call(ctx context.Context, args []string) error {
	s, err := mcp.NewClient(&mcp.Implementation{Name: "a-person", Version: version}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: "http://127.0.0.1:3000/mcp"}, nil)
	if err != nil {
		return err
	}
	defer s.Close()
	if len(args) == 0 {
		list, err := s.ListTools(ctx, nil)
		if err != nil {
			return err
		}
		for _, t := range list.Tools {
			fmt.Printf("%-17s %s\n", t.Name, t.Description)
		}
		return nil
	}
	in := map[string]any{}
	for _, a := range args[1:] {
		k, v, ok := strings.Cut(a, "=")
		if !ok {
			return fmt.Errorf("%q is not name=value", a)
		}
		in[k] = v
		if k == "mi" || k == "replicas" {
			if in[k], err = strconv.Atoi(v); err != nil {
				return err
			}
		}
	}
	out, err := s.CallTool(ctx, &mcp.CallToolParams{Name: args[0], Arguments: in})
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, c := range out.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text)
		}
	}
	if out.IsError {
		return errors.New("refused: " + b.String())
	}
	fmt.Println(b.String())
	return nil
}
