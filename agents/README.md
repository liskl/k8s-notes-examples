# agents

The examples of Field Guide 11: Agent Substrate and kagent on a kind lab.

So far this folder holds `install/`, everything the book installs as kustomize bases (rendered
charts, applied with `kubectl apply -k`, never `helm install`), and the four programs the book
builds, each in Go, each with its tests, its Dockerfile and a workflow that publishes it once. The
book pins every image by digest, so a reader never has to build one. The manifests of each chapter
join them before the tag `agents-1.0`.

| Folder | Image | What it is |
|---|---|---|
| `actor/` | `lab-actor` | a plain actor for Agent Substrate: three counters that show what a suspend keeps, and probes for the sandbox |
| `model/` | `lab-model` | a scripted stand-in for a model server, so a page prints the same thing on every run |
| `tools/` | `lab-tools` | a small MCP server with three tools |
| `agent/` | `lab-agent` | a bring-your-own agent for kagent, as small as the contract allows |

Tested with kagent v1.0.1 on Agent Substrate v1.0.1 (the charts of `kagent-dev/substrate`) on
Kubernetes v1.37 (kind). Everything here is for a lab: no key, name or address in it is real.
