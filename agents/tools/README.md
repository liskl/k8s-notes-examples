# lab-tools

A small MCP server for kagent's `RemoteMCPServer`, written with the MCP Go SDK
(`github.com/modelcontextprotocol/go-sdk` v1.9.0). It serves streamable HTTP at `/mcp` on port
3000, stateless, so any replica can answer any call.

| Tool | What it does |
|---|---|
| `list_pods` | lists the pods of one namespace with their phase, through the Kubernetes API as the Pod's own ServiceAccount. What it may read is that ServiceAccount's RBAC and nothing more |
| `add` | adds two numbers |
| `slow` | waits the number of seconds it is given, then answers. For the page on tool timeouts |

A tool that fails returns a result marked `isError`, with the reason as text, so the model can
read it. `GET /healthz` answers `200 ok` for the kubelet.

- `main.go`: all of it.
- `main_test.go`: a real MCP client and server over in-memory transports: the tool list, `add`,
  and `list_pods` outside a cluster, which must be a tool error and not a crash.
- `Dockerfile`: the image `lab-tools`, a static binary on distroless.
