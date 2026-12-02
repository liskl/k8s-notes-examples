# lab-agent

A bring-your-own agent for kagent (a Harness with `byo: {}`), as small as the contract allows.
Each turn it counts twice, once in `/data/turns` and once in a variable, asks a model the user's
question and answers with both counts and the model's text:

```
turn 3 on disk, 1 in memory. <the model's answer>
```

kagent suspends the actor after every turn and keeps only `/data`, so the file climbs and the
variable never passes 1.

## The contract it meets

- The image is named by digest and the Harness gives `workload.command`.
- At start it fetches its bootstrap bundle and writes `/config` (the image's user owns `/config`
  and `/data`).
- It serves A2A over gRPC on the port kagent chose (80) and `GET /readyz` on 8081. kagent's
  helper packages do both: `config.MaterializeFromBootstrap`, `config.LoadAgentConfig`,
  `config.ProcessConfig` and `app.New`.
- It starts cold at every wake, and must be ready within 30 seconds.

## Settings

| Variable | Meaning |
|---|---|
| `MODEL_URL` | an OpenAI-compatible server, up to and including `/v1`. Unset: it answers `No model is set.` |
| `MODEL` | the model's name |
| `LAB_AGENT_PORT` | a fault switch: serve A2A on this port and not the one kagent chose |

The sandbox needs an egress policy that names the model's host, written as the program uses it.

## Building it yourself

kagent has no Go module tag for v1.0.1, so `go.mod` pins the module by the commit of the tag:
`github.com/kagent-dev/kagent/go v0.0.0-20261111150159-558e3d761d8e`. It needs Go 1.27.3 or later.

- `main.go`: all of it.
- `main_test.go`: the counter on a real file, and the model call against a real HTTP server
  (the answer, a model's error, an answer that is not JSON, no choices).
- `Dockerfile`: the image `lab-agent`, a static binary on distroless.
