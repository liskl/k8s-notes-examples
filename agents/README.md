# agents

The examples of Field Guide 11: Agent Substrate and kagent on a kind lab.

This folder holds `install/`, everything the book installs as kustomize bases (rendered charts,
applied with `kubectl apply -k`, never `helm install`), the manifests of each chapter, and the four
programs the book builds, each in Go, each with its tests, its Dockerfile and a workflow that
publishes it once. The book pins every image by digest, so a reader never has to build one. The
book pins this folder by the tag `agents-1.0`.

| Folder | Chapter | What it holds |
|---|---|---|
| `install/` | 1, 7, 14 | nine kustomize bases, `render.sh` (how each was rendered) and `checksums.txt` |
| `lab/` | 1 | the PostgreSQL instance and the API's authentication ConfigMap |
| `models/` | 1 | the name for your own model server, the scripted model and its script |
| `runtime/` | 2 | a pool of workers and the counter's template |
| `sleep/` | 3 | one template a snapshot fidelity, and one that fails |
| `sandbox/` | 4 | egress policies (http, https, passed through, with a credential) and their actors |
| `identity/` | 5 | a caller with a pod certificate, an access policy, the router's allow list |
| `breaks/` | 6 | a template that fills a worker |
| `kagent/` | 7 | the two ModelConfigs |
| `first/` | 8 | the first Agent, and the ones that fail |
| `tooling/` | 9 | your own MCP server, approval, timeouts, turning bash off |
| `together/` | 10 | a subagent, an output schema, a caller with its own token, a CronJob |
| `fences/` | 11 | the UI behind the lab's door, an agent's own egress, a model that hangs |
| `byo/` | 12 | the agent you build, as four objects |
| `memory/` | 13 | an embedding model, a Harness with memory, agents that remember |
| `helpers.sh` | 3 to 14 | the shell helpers of the later chapters, loaded once with `. $K/helpers.sh` |

| Folder | Image | What it is |
|---|---|---|
| `actor/` | `lab-actor` | a plain actor for Agent Substrate: three counters that show what a suspend keeps, and probes for the sandbox |
| `model/` | `lab-model` | a scripted stand-in for a model server, so a page prints the same thing on every run |
| `tools/` | `lab-tools` | a small MCP server with three tools |
| `agent/` | `lab-agent` | a bring-your-own agent for kagent, as small as the contract allows |

Tested with kagent v1.0.1 on Agent Substrate v1.0.1 (the charts of `kagent-dev/substrate`) on
Kubernetes v1.37 (kind). Everything here is for a lab: no key, name or address in it is real.
