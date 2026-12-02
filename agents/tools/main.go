// lab-tools: a small MCP server for the book.
//   list_pods  reads pod names and phases through the API (narrow ServiceAccount)
//   add        a pure function
//   slow       sleeps, to show what a long tool does
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var version = "dev"

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

type podsIn struct {
	Namespace string `json:"namespace" jsonschema:"the namespace to list"`
}
type addIn struct {
	A float64 `json:"a" jsonschema:"first number"`
	B float64 `json:"b" jsonschema:"second number"`
}
type addOut struct {
	Sum float64 `json:"sum"`
}
type slowIn struct {
	Seconds int `json:"seconds" jsonschema:"how long to wait"`
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func listPods(ctx context.Context, ns string) (string, error) {
	token, err := os.ReadFile(saDir + "/token")
	if err != nil {
		return "", err
	}
	ca, _ := os.ReadFile(saDir + "/ca.crt")
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	client := &http.Client{Timeout: 10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	req, _ := http.NewRequestWithContext(ctx, "GET",
		"https://kubernetes.default.svc/api/v1/namespaces/"+ns+"/pods", nil)
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("the API answered %s for namespace %q", resp.Status, ns)
	}
	var list struct {
		Items []struct {
			Metadata struct{ Name string }
			Status   struct{ Phase string }
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range list.Items {
		fmt.Fprintf(&b, "%s %s\n", p.Metadata.Name, p.Status.Phase)
	}
	if b.Len() == 0 {
		return "no pods", nil
	}
	return b.String(), nil
}

func newServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "lab-tools", Version: version}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "list_pods", Description: "List the pods in a namespace with their phase"},
		func(ctx context.Context, _ *mcp.CallToolRequest, in podsIn) (*mcp.CallToolResult, any, error) {
			out, err := listPods(ctx, in.Namespace)
			if err != nil {
				return nil, nil, err // the SDK turns this into a result with isError: true
			}
			return text(out), nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "add", Description: "Add two numbers"},
		func(_ context.Context, _ *mcp.CallToolRequest, in addIn) (*mcp.CallToolResult, addOut, error) {
			return nil, addOut{Sum: in.A + in.B}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "slow", Description: "Wait for some seconds, then answer done"},
		func(ctx context.Context, _ *mcp.CallToolRequest, in slowIn) (*mcp.CallToolResult, any, error) {
			select {
			case <-time.After(time.Duration(in.Seconds) * time.Second):
				return text(fmt.Sprintf("done after %d seconds", in.Seconds)), nil, nil
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		})
	return s
}

func main() {
	s := newServer()
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true})
	mux := http.NewServeMux()
	mux.Handle("/mcp", h)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	log.Println("lab-tools listening on :3000")
	log.Fatal(http.ListenAndServe(":3000", mux))
}
