# lab-model

A scripted stand-in for an OpenAI-compatible model server. It answers from a script file, so the
same question gets the same text, the same tool call and the same ids on every run. No model and
no GPU. One static binary, `/lab-model`, Go's standard library only.

- `main.go`: all of it.
- `main_test.go`: the tests, against a real HTTP server.
- `Dockerfile`: the image `lab-model`, a static binary on distroless.

## What it serves

| Request | Answer |
|---|---|
| `POST /v1/chat/completions` | a chat completion from the script, as one JSON object or as server-sent events when the request says `"stream": true` (with the usage chunk when `stream_options.include_usage` is set) |
| `POST /v1/embeddings` | one 768-wide vector an input. Texts that share words point the same way, so a memory search finds them. Any other `dimensions` is a `400` |
| `GET /v1/models` | the script's one model |
| `GET /healthz` | `200 ok` |

The same paths without `/v1` are served too. It logs one JSON line a request to stdout. Header
values that look like credentials are logged by length only, never by value.

## The script

`-script` names the file (default `/etc/lab-model/script.json`), `-listen` the address (default
`:8080`).

```json
{
  "model": "lab-model",
  "created": 1767225600,
  "rules": [
    {"name": "pods-1", "match": "how many pods", "step": 0,
     "reply": {"tool_calls": [{"name": "k8s_get_resources",
                               "arguments": {"resource_type": "pods", "namespace": "kagent"}}]}},
    {"name": "pods-2", "match": "how many pods", "step": 1,
     "reply": {"text": "The listing has {{tool_result_lines}} lines."}},
    {"name": "fail", "match": "break the model", "step": 0,
     "reply": {"error": {"status": 500, "message": "scripted failure"}}}
  ]
}
```

A rule answers a request when its `match` is in the last user message (case does not matter; an
empty `match` fits any) and its `step` equals the number of tool rounds since that message. The
first rule that fits wins. A `reply` is exactly one of `text`, `tool_calls` or `error`.

- In `text`, `{{tool_result_lines}}` becomes the number of lines in the last tool result and
  `{{tool_result}}` its first 500 characters.
- A `tool_calls` reply that names a tool the request did not offer becomes a text answer saying so.
- An `error` reply sends `X-Should-Retry: false` unless it says `"retry": true`. The OpenAI SDKs
  retry a 5xx twice, which would put three requests on a page for one failure.
- A request no rule fits gets a text answer that names the step and the message.

## Tests

`go test ./...` covers a plain answer, a tool call and its follow-up, a tool that was not
offered, no rule, a scripted error and its header, both streamed shapes, the embeddings (width,
norm, related texts closer than unrelated ones, base64, a refused width) and a script that is refused.
