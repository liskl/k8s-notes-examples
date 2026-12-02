# install

Everything Field Guide 11 installs, as kustomize bases. Nobody runs `helm install` here: each
project's chart was rendered once with `helm template`, the output is committed as `rendered.yaml`,
and the lab takes it with `kubectl apply -k`. What you apply is a file you can read first.

```
chart + version + values.yaml ──helm template──> <base>/rendered.yaml ──kubectl apply -k──> the lab
            (render.sh, already run)                 (committed)            (you)
```

| Base | Chart, version | Namespace | Notes |
|---|---|---|---|
| `cnpg/` | `cloudnative-pg` 0.29.2 (operator 1.30.2) | `cnpg-system` | apply with `--server-side`: its CRDs are too big for a client-side apply |
| `substrate-crds/` | `substrate-crds` 1.0.1 | cluster-wide | also makes the namespace `ate-system`; `--server-side` |
| `substrate-podcert/` | `substrate-podcert` 1.0.1 | `podcertificate-controller-system` | you make the namespace first, for the three CA pools its pods wait for |
| `substrate-atelet/` | `substrate-atelet` 1.0.1 | `ate-system` | one pod a worker node |
| `substrate/` | `substrate` 1.0.1 | `ate-system` | the runtime alone, for the first chapters |
| `substrate-atelet-kagent/`, `substrate-kagent/` | the same two charts | `ate-system` | the same, with the values kagent needs; applied over the two above |
| `kagent-crds/` | `kagent-crds` 1.0.1 | cluster-wide | also makes the namespace `kagent`, with the label that lets it reach Substrate's API; `--server-side` |
| `kagent/` | `kagent` 1.0.1 | `kagent` | controller, UI, a read-only tool server, a pool of three workers |

The Substrate charts come from `oci://ghcr.io/kagent-dev/substrate/helm`, the kagent charts from
`oci://ghcr.io/kagent-dev/kagent/helm`. A base's `values.yaml`, where it has one, is the only input
besides the chart: a base without one was rendered with the chart's defaults.

## What the charts do not make

No chart here creates a Secret. Before `substrate/` can start you make, by hand: three CA pools for
pod certificates, the actors' JWT pool and CA pool with a copy of its root, the egress CA pool, the
ConfigMap `ate-api-authentication`, the object store's keys (`rustfs-credentials`) and two database
logins. The book does each one with you.

## The two patches

The `substrate` chart writes the object store's keys into three pod specs as plain values, and its
default is a well-known pair. `rustfs-keys.yaml` in `substrate/` and `substrate-kagent/` replaces
those values with references to the Secret `rustfs-credentials`, so the keys you generate never sit
in a file.

`rustfs-node.yaml`, in the same two bases, keeps the lab's one object store on the node you label
`k8s-notes.lab/state=here` (the database, `lab/db.yaml`, selects the same label), so that chapter 6
can stop another node. Without the label on a node, both stay Pending.

## What Helm did that you now do

- **Waiting.** `kubectl apply` returns at once. Follow it with `kubectl rollout status`.
- **Order.** CRDs before the objects that use them: the `-crds` bases first.
- **Removing.** `kubectl delete -k`, in the reverse order, and WorkerPools before `substrate/`.

## Rendering again

`render.sh` holds the exact `helm template` lines. Run it only to change a version or a value; it
needs Helm 3.13 or later and overwrites every `rendered.yaml`.
