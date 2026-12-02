# lab-actor

A plain actor for Agent Substrate, with no kagent in it. It serves HTTP on port 80, as a template's
wake-up probe expects. One static binary, `/lab-actor`, Go's standard library only.

Each `GET /` counts in three places and answers one line:

```
memory 3 | rootfs 3 | data 3 | boot 5f0c1e2a
```

| Counter | Where it lives | A suspend keeps it at fidelity |
|---|---|---|
| `memory` | a variable in the process | `MEMORY` |
| `rootfs` | a file under `/state` (not `/tmp`, where gVisor mounts a tmpfs of its own) | `ROOTFS`, `MEMORY` |
| `data` | a file under `/data`, where a template mounts a durable directory | all three |

`boot` is eight hex digits drawn when the process starts. Actors made from one golden snapshot
share it, because they are copies of one started process.

## The probes

| Request | Answer |
|---|---|
| `GET /readyz` | `ok` |
| `GET /resolve?h=NAME` | what the sandbox's resolver says for the name, or its error |
| `GET /get?u=URL` | the status line and the first 200 bytes of the body, or the error. `&host=NAME` sets the Host header |
| `GET /resolvconf` | the sandbox's `/etc/resolv.conf` |
| `POST /ask` | the body goes as one user message to an OpenAI-compatible server (`MODEL_URL`, up to and including `/v1`; `MODEL` names the model) and the answer's text comes back. With `MODEL_KEY` set, the request carries `Authorization: Bearer MODEL_KEY`, a stand-in for an egress policy to replace |

Every probe answers `200` with text, so what the caller reads is the sandbox's own error and not a
status of this program's. Outbound calls wait 60 seconds at most.

`-listen` names the address (default `:80`) and `-data` the durable directory (default `/data`).

- `main.go`: all of it.
- `main_test.go`: the three counters, a second process over the same directory (the files stay,
  the variable starts again), each probe against a real server.
- `Dockerfile`: the image `lab-actor`, a static binary on distroless, run as uid 65532.
