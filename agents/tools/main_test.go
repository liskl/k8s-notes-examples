package main

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestTools(t *testing.T) {
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	if _, err := newServer().Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
	cs, err := c.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 3 {
		t.Fatalf("want 3 tools, got %v %v", tools, err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "add", Arguments: map[string]any{"a": 2, "b": 40}})
	if err != nil || res.IsError {
		t.Fatalf("add failed: %v %v", res, err)
	}
	if got := res.Content[0].(*mcp.TextContent).Text; got != `{"sum":42}` {
		t.Fatalf("sum = %v, want 42", got)
	}
	// outside a pod there is no token: the tool must report an error, not crash
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_pods", Arguments: map[string]any{"namespace": "x"}})
	if err != nil || !res.IsError {
		t.Fatalf("list_pods outside a cluster should be a tool error: %v %v", res, err)
	}
}
