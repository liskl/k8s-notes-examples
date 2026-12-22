# teashop

The demo application of Field Guide 12. One Go module, one static binary, one image. The first
argument picks the role.

```text
customer --> front ---> pricing    HTTP:  what does it cost?
               |------> stock      HTTP:  take it off the shelf
               '------> worker     queue: pack it, later

load  --> front          plays the customers
pager <-- Alertmanager   prints the alerts
```

## Build and test

```sh
go vet . && go test -race .
docker build -t teashop:dev .              # --build-arg VERSION=1.0.0 sets service.version
docker build --platform linux/arm64 -t teashop:arm64 .   # cross-compiles, no emulation
python3 test/e2e.py                        # needs Docker; ports 18900 to 18902 on 127.0.0.1
kind load docker-image teashop:dev --name <cluster>
kubectl apply --server-side -k ../shop/bare   # or ../shop/base, or ../shop/profiles
```

## Files

| File | What it holds |
|---|---|
| `main.go` | the roles, the two ports, the way out |
| `telemetry.go` | traces, metrics, SDK logs, profiles, and `trace_id` on each log line |
| `faults.go` | the switches |
| `front.go` `pricing.go` `stock.go` `worker.go` | the shop, each with its own faults |
| `load.go` `pager.go` | the customers, the alert receiver |

## Commands and flags

| Command | Flags |
|---|---|
| `teashop front`, `pricing`, `stock`, `worker` | none; see the variables |
| `teashop load` | `-target http://front:8080` `-host` (a Host header, for the lab's Gateway) `-rate 5` (orders a second) `-gold 0.1` (share of gold customers) `-customers 500` `-count 0` (0 never stops) |
| `teashop pager` | `-deadman 3m` (longest silence of the Watchdog alert) |
| `teashop fault [name \| name=number \| name=off]...` | talks to the role in the same Pod; no name lists |

## Variables

| Variable | Default | Meaning |
|---|---|---|
| `TELEMETRY` | on | `off` stops traces, metrics, SDK logs and profiles. The JSON log on stdout stays |
| `SDK_LOGS` | off | `on` also sends each log record by OTLP, so each line then exists twice |
| `PYROSCOPE_ADDRESS` | none | the push address, such as `http://pyroscope.observability.svc:4040`. Turns on span profiles too |
| `FAULTS` | none | `slow,errors=2`. A role skips the faults of other roles. A misspelled one stops the role |
| `LISTEN_ADDR` | `:8080` | the public port |
| `ADMIN_ADDR` | `localhost:8081` | the admin port. Use `:8081` only if something must scrape pprof |
| `PRICING_URL` `STOCK_URL` `WORKER_URL` | `http://<role>:8080` | where front finds the others |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | the SDK's | gRPC, port 4317, `http://` for plain text |
| `OTEL_METRIC_EXPORT_INTERVAL` | 60000 | milliseconds; the base sets 10000 |
| `OTEL_SERVICE_NAME` `OTEL_RESOURCE_ATTRIBUTES` | role, build version | both win over the built-in names |

The other `OTEL_*` variables of the Go SDK work as well (sampler, batch delay, exemplar filter).

## Endpoints

| Role | Port | Endpoint |
|---|---|---|
| front | 8080 | `POST /order`, a form: `tea` (sencha, assam, oolong, matcha), `tier` (gold or standard), `quantity`, `customer`, `password` |
| pricing | 8080 | `GET /quote?tea=&tier=&quantity=` |
| stock | 8080 | `POST /reserve?tea=&quantity=` |
| worker | 8080 | `POST /queue`, JSON with `headers` and `order` |
| pager | 8080 | `POST /alerts`, and `POST /deadman`, which does the same |
| all but load | 8080 | `GET /healthz`, never traced |
| all but load | localhost:8081 | `GET /faults`, `POST /faults` with a list as the body, `/debug/pprof/` |

`curl -d tier=gold -d tea=oolong teashop.localhost:8080/order` answers with the order and its
`trace_id`.

## Faults

All are off at the start. `kubectl -n teashop exec deploy/pricing -- /teashop fault slow` turns one
on, `fault slow=off` turns it off, and `FAULTS` does it at the start of a Pod.

| Fault | Role | The number, and its default | Function | Where it shows |
|---|---|---|---|---|
| `slow` | pricing | past orders of a gold customer, in thousands: 50 | `main.loyaltyDiscount` under `main.priceOrder` | latency of gold orders, the span `price order`, the CPU profile |
| `errors` | stock | one reservation in this many fails: 5 | `main.confirmWithSupplier` | 502 at front, error spans, ERROR lines |
| `wait` | stock | milliseconds: 800 | `main.waitForWarehouse` | the span `reserve tea`, the block profile; not in the CPU profile |
| `lock` | stock | milliseconds under the lock: 150 | `main.takeFromShelf`, which calls `main.writeLedger` | latency only when orders overlap; mutex and block profiles |
| `leak` | worker | KiB kept per order: 256 | `main.keepReceipt` | `go.memory.used`, the heap profile, then OOMKilled |
| `panic` | worker | on or off | `main.countTins` | the worker restarts at the next order; the panic is many lines on stderr |
| `drop-header` | front | on or off | `main.newPricingClient` | two traces where one was |
| `log-password` | front | on or off | `main.logOrderForm` | `"form":{"password":...}` in the log |
| `user-label` | front | on or off | `main.labelByCustomer` | `user.id` on `http.server.request.duration` |
| `answer` | pager | the HTTP status: 500 | | Alertmanager's log; it retries a 500 and gives up on a 400 |
| `hang` | pager | on or off | | Alertmanager's log |

`errors` and the last three shop faults leave no mark in a flame graph. Their names are for reading the
code. Three things do not undo themselves when a fault is switched off: leaked memory stays, the
extra series of `user-label` are exported until the Pod restarts, and a logged password stays logged.

`slow` grows with the square of its number: 50 took about 0.63 s on the fast machine this was built
on, 25 takes a quarter of that. Set it so that a gold order takes 0.6 to 2 seconds on yours.

## Names

| Signal | Names |
|---|---|
| Services | `front`, `pricing`, `stock`, `worker`, in `service.namespace` `teashop` |
| Spans | `POST /order`, `GET /quote`, `POST /reserve` (server); `GET`, `POST` (client); `price order`, `reserve tea` (internal); `send orders` (producer); `process orders` (consumer) |
| Span attributes | `teashop.tier`, `teashop.tea`, `user.id`, `messaging.*`, `http.*` |
| Metrics | `teashop.orders` by `teashop.tier` and `teashop.outcome` (placed, failed); `http.server.request.duration`; `http.client.request.duration`; `go.*` |
| Log fields | `time`, `level`, `msg`, `order`, `customer`, `tier`, `tea`, `cents`, `ms`, `err`, `trace_id`, `span_id` |
| Profile labels | `service_name`, `service_namespace`, `version`, `span_id`, `span_name`, `trace_id` |

The consumer span is a child of the producer span, and it links to it as well. That keeps one trace ID
across all four roles.

## The pager's lines

```text
05:59:52 WATCHDOG alive, 0s since the last sign
05:59:52 FIRING   OrdersSlow warning teashop/front for 1m15s: 19% of orders take over 500ms
05:59:52 RESOLVED OrdersSlow warning teashop/front lasted 1m15s
05:59:52 REFUSED  /alerts with 500
05:59:54 HUNG     /alerts, the caller left after 2s
05:59:56 DEADMAN  no Watchdog for 4s: the alert pipeline is broken
05:59:58 WATCHDOG back, 6s since the last sign
```

The clock is UTC, and no line is longer than 99 characters. The time after `for` counts from the
alert's `startsAt`. The DEADMAN clock starts with the pager, so a pipeline that never worked is
reported too.

## What is made up

The passwords (`made-up-0042`), the customers, the prices and the supplier. The queue lives in the
worker's memory and is filled by HTTP, which stands in for a broker: a killed worker loses its orders.
