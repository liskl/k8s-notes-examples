# night-shift

The examples of Field Guide 13: an agent on Agent Substrate and kagent that looks for trouble by itself,
repairs what the evidence allows, proves it, and writes the rest down for a person. On a kind lab.

Everything the book installs is a kustomize layer here, applied with `kubectl apply -k`. Every image the
book adds is pinned by digest; those of kagent's and Substrate's own charts are the ones their releases
name. The book pins this folder by the tag `night-shift-1.0`. It reuses two more folders of this repo:
`observability/` (Field Guide 12) and what `agents/` (Field Guide 11) taught.

| File or folder | Chapter | What it holds |
|---|---|---|
| `up.sh`, `down.sh` | 1, 14 | from No. 00's lab to the signals and the agent platform, and back |
| `helpers.sh` | 1 to 14 | the shell helpers, loaded once a terminal with `. $N/helpers.sh` |
| `install/`, `observability/`, `lab/`, `models/` | 1 | what `up.sh` applies |
| `breaks/` | 1 to 14 | what goes wrong at night, one script each, and `mend.sh` |
| `program/` | 2 to 14 | the source of the night shift: one Go program, its tests and its Dockerfile |
| `look/` | 2 | a namespace, and an identity that can only look |
| `board/` | 3 | the kinds WorkItem and Fence, the board, and its patrol (asleep until chapter 9) |
| `hands/` | 6 | the five endings, under an identity of their own, with their limits |
| `fence/` | 7 | five ValidatingAdmissionPolicies, and patches to try them with |
| `agent/` | 8 | the agent in kagent, and the board that calls it |
| `clock/`, `alerts/` | 9 | the patrol every five minutes, and Alertmanager's second listener |
| `no-offers/` | 10 | the same night with every act on offer |
| `gathers/` | 13 | Grafana's MCP server, and an agent that gathers its own evidence |
| `watch/` | 14 | the alert that says the night shift sleeps |

| Folder | Image | What it is |
|---|---|---|
| `program/` | `ghcr.io/liskl/k8s-notes-examples/night-shift` | the board, the hands and the look |

Tested on Kubernetes v1.37 (kind) with Agent Substrate 1.1.0, kagent 1.1.1, Grafana 13.4.1, mcp-grafana
2.10.0 and the model gemma4:e4b on Ollama. Everything here is for a lab. Do not point it at a cluster you
care about: it changes Deployments by itself, which is the point of it.
