# lab-secrets-backend

Field Guide 10's own secrets service: a tiny HTTP API that the External Secrets Operator's Webhook
provider reads, a PushSecret writes to, and the Webhook generator calls. One static binary,
`/lab-secrets-backend`, Go's standard library only.

It is a teaching backend for a lab. The secrets live in memory, seeded from a file at start, and every
value in the seed is made up. Do not keep anything real in it.

- `main.go`: all of it, one handler per route, each explained in the comment above it.
- `main_test.go`: the tests (below).
- `deploy/`: plain manifests, applied in file order.
- `Dockerfile`: the image `lab-secrets-backend`, a static binary on distroless.

Tested with ESO v2.15.0 on Kubernetes v1.37 (kind).

## The API

Every `/v1/` route wants `Authorization: Bearer <token>`. A wrong or missing token gets
`401 {"error":"unauthorized"}`.

| Request | Answer |
|---|---|
| `GET /healthz` | `200 ok`, no token needed (the kubelet's probes) |
| `GET /v1/secrets/{key}` | `200` and the secret's fields as one object, `{"username":"...","password":"..."}`; `404 {"error":"no such secret"}` |
| `POST /v1/secrets/{key}` | create or replace the secret from a JSON object of string values; `204`. Anything else is `400` |
| `PUT /v1/secrets/{key}` | the same as `POST` |
| `DELETE /v1/secrets/{key}` | `204`, or `404` if there was no such secret (ESO counts both as done) |
| `POST /v1/generate` | `200 {"value":"..."}`, a fresh random value (URL-safe letters) each call. The body may ask for a length, `{"length":24}`, from 8 to 128; no body means 24 |

A key may hold slashes. ESO escapes a slash in the url (`team-a/db` is sent as `team-a%2Fdb`), and
both spellings reach the same secret.

### The fault switches

Keys under `fault/` answer badly on purpose, so the book can show each failure without editing code.
They need the token like any other key, and cannot be written. The last column is what ESO v2.15.0 put
in its log for each (the ExternalSecret itself only says `could not get secret data from provider`).

| Key | Answer | ESO's log says |
|---|---|---|
| `fault/500` | `500 {"error":"fault: 500"}` | `endpoint gave error 500 Internal Server Error` |
| `fault/304` | `304`, no body | `not modified` |
| `fault/slow` | waits `-slow` (30 s), then `200 {"value":"late"}` | `context deadline exceeded (Client.Timeout exceeded while awaiting headers)`, with the store's `timeout: 5s` |
| `fault/badjson` | `200` and an HTML line | `failed to parse response json: invalid character '<' looking for beginning of value` (with a `result.jsonPath`) |
| `fault/huge` | `200` and 11 MiB of JSON | `response body exceeds 10485760 bytes` |

A store with no `timeout` waits on `fault/slow` for as long as the backend takes (about 31 s with `-slow 30s`
on the book's lab), and with one worker (`--concurrent=1`) every other ExternalSecret in the cluster waits
behind it. Set `timeout` on every Webhook store and generator.

## The log

One line a request on stdout, after it is answered: time (UTC), method, path as sent, status, how
long it took, and the names of the headers that came with it. Never a header's value, never a body,
never the token. For a read, a push and a generate from ESO v2.15.0 (the header names are the ones it
sent on the lab), the lines read:

```
2026-11-28T01:02:00Z GET /v1/secrets/team-a%2Fdb 200 0s headers=Accept,Accept-Encoding,Authorization,Host,User-Agent
2026-11-28T01:02:00Z PUT /v1/secrets/pushed-api 204 0s headers=Accept-Encoding,Authorization,Content-Length,Content-Type,Host,User-Agent
2026-11-28T01:02:00Z POST /v1/generate 200 0s headers=Accept-Encoding,Authorization,Content-Length,Content-Type,Host,User-Agent
```

`gone` in place of a status means the caller hung up before any answer (ESO's timeout on
`fault/slow`). On SIGTERM a request still waiting on `fault/slow` gets `503 {"error":"stopping"}` and
the program stops at once.

## Flags

| Flag | Default | |
|---|---|---|
| `-addr` | `:8080` | listen address |
| `-seed` | none | JSON file of the starting secrets: `{"team-a/db": {"username": "...", "password": "..."}}`. Without it the backend starts empty |
| `-token-file` | | the file holding the bearer token. Required. It is read again for every request, so a changed token is used as soon as the kubelet updates the file |
| `-slow` | `30s` | how long `fault/slow` waits |
| `-version` | | print the version and exit |

## Put it on the lab

The token is the one thing not in `deploy/`. Make it by hand, then label it: ESO reads a Secret for a
Webhook store only if it carries `external-secrets.io/type: webhook`.

```bash
kubectl apply -f deploy/00-namespace.yaml
kubectl -n backend create secret generic backend-token --from-literal=token="$(openssl rand -hex 16)"
kubectl -n backend label secret backend-token external-secrets.io/type=webhook
kubectl apply -f deploy/
```

A ClusterSecretStore that reads it. Write the port in the url (without it ESO dials 443, where nothing
listens), and always a `timeout`:

```yaml
apiVersion: external-secrets.io/v1
kind: ClusterSecretStore
metadata:
  name: lab-backend
spec:
  provider:
    webhook:
      url: "http://lab-secrets-backend.backend.svc.cluster.local:8080/v1/secrets/{{ .remoteRef.key }}"
      method: GET
      timeout: 5s
      headers:
        Authorization: "Bearer {{ .creds.token }}"
      result:
        jsonPath: "$.{{ .remoteRef.property }}"
      secrets:
        - name: creds
          secretRef: {name: backend-token, key: token, namespace: backend}
```

With that `jsonPath`, every `data[]` entry names a field (`remoteRef: {key: team-a/db, property:
password}`); one with no property fails with a jsonPath parsing error (`failed to get response path
$.: parsing error: ...`). For
`dataFrom.extract`, which takes every field as a key, use a second store with no `result` at all: ESO
then parses the whole object.

A PushSecret wants its own store, since its url uses `.remoteRef.remoteKey`. Give it an explicit
`body`: ESO's default body sends the bare value, which this backend refuses with `400`, and fails
before sending anything when the remote key has a `-` in it.

```yaml
      url: "http://lab-secrets-backend.backend.svc.cluster.local:8080/v1/secrets/{{ .remoteRef.remoteKey }}"
      method: PUT
      body: '{"secretKey": "{{ .remoteRef.secretKey }}", "value": "{{ index .remoteRef .remoteRef.remoteKey }}"}'
      headers:
        Authorization: "Bearer {{ .creds.token }}"
        Content-Type: application/json
```

The value goes into the body as it is, not escaped for JSON: a value with a `"` in it makes a body
that is not JSON, and the push fails with `400`.

Leave `deletionPolicy: Delete` off a PushSecret on this store. In ESO v2.15.0 the delete call is sent
with `Authorization: Bearer <no value>` (its headers are rendered without the store's `secrets`), so
it gets `401` for ever and the PushSecret sticks on its finalizer.

The generator, for one fresh value a refresh:

```yaml
apiVersion: generators.external-secrets.io/v1alpha1
kind: Webhook
metadata:
  name: lab-password
  namespace: team-a
spec:
  url: "http://lab-secrets-backend.backend.svc.cluster.local:8080/v1/generate"
  method: POST
  timeout: 5s
  headers:
    Authorization: "Bearer {{ .creds.token }}"
    Content-Type: application/json
  body: '{"length": 24}'
  result:
    jsonPath: "$"
  secrets:
    - name: creds
      secretRef: {name: backend-token, key: token}
```

The generator's `secretRef` has no namespace: it reads the Secret from the ExternalSecret's own
namespace, so that namespace needs its own labelled copy of the token. Its `jsonPath` must give an
object (`$`), and the ExternalSecret gets one key, `value`.

## Test and build

The tests use real HTTP over loopback (`net/http/httptest`), with the token and seed in the test's own
temporary folder. They cover every route, every refusal and every fault, and check that the log never
holds a token, a header's value or a body. Run them in the Go image the Dockerfile pins:

```bash
docker run --rm -v "$PWD":/src -w /src -e GOTOOLCHAIN=local -e CGO_ENABLED=0 \
  docker.io/library/golang:1.27.4@sha256:5e8afd493a7124a8586e134d9b532731161d4b9becf9dee5a5956b107426f93d \
  sh -c 'go vet ./... && go test ./...'
docker build -t lab-secrets-backend:dev .   # runs the same vet and tests first
```

The image is published by the workflow `external-secrets-backend` in this repository.
