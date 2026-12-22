# observability

The examples of Field Guide 12: OpenTelemetry, Loki, Prometheus, Tempo, Pyroscope and Grafana on a
kind lab.

Everything the book installs is a kustomize layer here, applied with
`kubectl apply --server-side -k`. Every image the book adds is pinned by digest. The book pins this
folder by the tag `observability-1.0`.

| Folder | Chapter | What it holds |
|---|---|---|
| `helpers.sh` | 1 to 14 | the shell helpers, loaded once a terminal with `. $O/helpers.sh` |
| `shop/` | 1, 3, 12 | the demo shop: `bare` (no telemetry), `base`, `profiles` |
| `teashop/` | 1 | the shop's source: one Go program that plays every part, with its tests and its Dockerfile |
| `namespace/`, `gateway/` | 2 to 11 | the gateway Collector, one layer for each step: `first`, `logs`, `redact`, `metrics`, `traces`, `sampled`, `sampled-counted` |
| `agent/` | 3 | the Collector on every node |
| `operator/`, `operator-demo/` | 4 | the OpenTelemetry Operator from its release manifest, and a small Node.js kiosk to instrument |
| `loki/`, `cluster/` | 5 | the log store, and the Collector that watches the cluster (Events, object states) |
| `grafana/` | 5, 7, 10, 12 | Grafana with the data sources and dashboards of each chapter |
| `netpol/` | 6 | two NetworkPolicies in front of Loki and the gateway |
| `prometheus/`, `kube-state-metrics/` | 7, 9 | the metrics store: `base`, then `alerts` with its rules and their tests |
| `alertmanager/`, `pager/` | 9 | the alert router, and a receiver that prints pages |
| `tempo/`, `edge-tracing/` | 10 | the trace store, and spans from the lab's own Gateway |
| `pyroscope/` | 12 | the profile store |
| `breaks/` | 2 to 14 | one layer for each thing the book breaks on purpose |

| Folder | Image | What it is |
|---|---|---|
| `teashop/` | `ghcr.io/liskl/k8s-notes-examples/teashop` | the shop, its customers, the pager and a set of faults to switch on |

Tested on Kubernetes v1.37 (kind) with the Collector v0.167.0, Loki 3.7.11, Prometheus v3.17.0,
Tempo 3.1.2, Pyroscope 2.5.1 and Grafana 13.4.0. Everything here is for a lab: every store is one
Pod, nothing asks for a password but Grafana, and that password is made up.
