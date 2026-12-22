#!/usr/bin/env python3
"""End-to-end test of teashop:dev: every role in its own container, a real OpenTelemetry Collector
and a real Pyroscope. No mocks. Needs Docker and the image; removes all it starts,
unless KEEP=1 is set. Takes about two and a half minutes.

    python3 test/e2e.py            # uses 127.0.0.1:18900 (front), 18901 (Pyroscope), 18902 (pager)
"""
import collections, concurrent.futures as cf, json, os, pathlib, re, shutil, signal, subprocess, sys
import tempfile
import time, urllib.error, urllib.parse, urllib.request

IMAGE = os.environ.get("IMAGE", "teashop:dev")
COLLECTOR = "docker.io/otel/opentelemetry-collector-contrib:0.167.0"
PYROSCOPE = "docker.io/grafana/pyroscope:2.5.1"
NET = "teashop-e2e"
FRONT, PYRO, PAGER = "http://127.0.0.1:18900", "http://127.0.0.1:18901", "http://127.0.0.1:18902"
ROLES = ("front", "pricing", "stock", "worker")
out = pathlib.Path(tempfile.mkdtemp(prefix="teashop-e2e-"))
failures = 0


def docker(*args, check=True):
    p = subprocess.run(["docker", *args], capture_output=True, text=True, timeout=120)
    if check and p.returncode:
        raise RuntimeError(f"docker {' '.join(args)}: {p.stderr.strip()}")
    return p.stdout + p.stderr


def run(name, *args, image=IMAGE, opts=()):
    docker("rm", "-f", f"{NET}-{name}", check=False)
    docker("run", "-d", "--name", f"{NET}-{name}", "--network", NET, "--network-alias", name,
           "--read-only", "--cap-drop", "ALL", *opts, image, *args)


def fault(role, *what):
    return docker("exec", f"{NET}-{role}", "/teashop", "fault", *what)


def logs(name):
    return docker("logs", f"{NET}-{name}")


def ok(name, good, note=""):
    global failures
    failures += not good
    print(f"{'ok  ' if good else 'FAIL'} {name}{'  (' + str(note) + ')' if note != '' else ''}", flush=True)


def until(what, seconds=30):
    end = time.time() + seconds
    while time.time() < end:
        try:
            if got := what():
                return got
        except (OSError, ValueError, KeyError):
            pass
        time.sleep(0.5)
    return None


def order(**form):
    """Returns (status, answer, milliseconds)."""
    start = time.time()
    try:
        with urllib.request.urlopen(FRONT + "/order", urllib.parse.urlencode(form).encode(), 60) as r:
            status, body = r.status, json.loads(r.read())
    except urllib.error.HTTPError as e:
        status, body = e.code, {}
    return status, body, round((time.time() - start) * 1000)


def records(signal, top, scope, items):
    """Yields (service, attributes of the resource, item) from the Collector's file."""
    path = out / f"{signal}.json"
    if not path.exists():
        return
    for line in path.read_text().splitlines():
        for res in json.loads(line)[top]:
            who = attrs(res["resource"])
            for s in res[scope]:
                for item in s.get(items, []):
                    yield who.get("service.name"), who, item


def attrs(x):
    return {a["key"]: next(iter(a["value"].values()), None) for a in x.get("attributes", [])}


def spans(trace_id=None):
    return [(svc, s) for svc, _, s in records("traces", "resourceSpans", "scopeSpans", "spans")
            if trace_id in (None, s["traceId"])]


def points(name, service="front"):
    for svc, _, m in records("metrics", "resourceMetrics", "scopeMetrics", "metrics"):
        if m["name"] == name and svc == service:
            for kind in ("sum", "gauge", "histogram"):
                yield from m.get(kind, {}).get("dataPoints", [])


def whole_trace(trace_id, services=set(ROLES)):
    return until(lambda: (s := spans(trace_id)) and {svc for svc, _ in s} >= services and s)


def profile(kind, service):
    q = urllib.parse.urlencode({"query": f'{kind}{{service_name="{service}"}}', "from": "now-10m",
                                "until": "now", "max-nodes": 2000})
    with urllib.request.urlopen(f"{PYRO}/pyroscope/render?{q}", timeout=20) as r:
        return " ".join(json.load(r)["flamebearer"]["names"])


def shop(*env, **per_role):
    base = ["OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4317", "OTEL_METRIC_EXPORT_INTERVAL=2000",
            "OTEL_RESOURCE_ATTRIBUTES=service.namespace=teashop,service.version=1.0.0",
            "OTEL_BSP_SCHEDULE_DELAY=500", *env]
    for role in ROLES:
        opts = [x for e in base + per_role.get(role, []) for x in ("-e", e)]
        if role == "front":
            opts += ["-p", "127.0.0.1:18900:8080"]
        run(role, role, opts=opts)
    until(lambda: urllib.request.urlopen(FRONT + "/healthz", timeout=2).status == 200)


def test():
    out.chmod(0o777)
    docker("network", "create", NET)
    here = pathlib.Path(__file__).parent
    run("collector", "--config=/etc/otelcol.yaml", image=COLLECTOR,
        opts=["-v", f"{here.resolve()}/otelcol.yaml:/etc/otelcol.yaml:ro", "-v", f"{out}:/out",
              "--user", f"{os.getuid()}:{os.getgid()}"])
    run("pyroscope", "-config.file=/etc/pyroscope.yaml", image=PYROSCOPE,
        opts=["-v", f"{here.resolve()}/pyroscope.yaml:/etc/pyroscope.yaml:ro", "-p", "127.0.0.1:18901:4040",
              *(x for d in ("/data", "/data-compactor", "/tmp") for x in ("--tmpfs", f"{d}:mode=777"))])
    until(lambda: urllib.request.urlopen(PYRO + "/ready", timeout=2).status == 200, 90)

    print("# bare")
    shop("TELEMETRY=off", "PYROSCOPE_ADDRESS=http://pyroscope:4040")
    status, got, _ = order(tier="gold")
    time.sleep(4)
    ok("bare: the order works and has no trace", status == 200 and "trace_id" not in got)
    ok("bare: no trace_id in any log", not any("trace_id" in logs(r) for r in ROLES))
    ok("bare: the Collector received nothing", not spans() and not list(points("go.memory.used")))

    print("# telemetry on")
    shop("PYROSCOPE_ADDRESS=http://pyroscope:4040")
    status, got, _ = order(tier="gold", tea="oolong", quantity=2, customer="c-0001", password="made-up-0001")
    ok("an order", status == 200 and got["cents"] == 1240, got)
    tid = got["trace_id"]
    tree = whole_trace(tid) or []
    ok("one trace ID across four roles", {svc for svc, _ in tree} == set(ROLES),
       ", ".join(sorted(f"{svc}:{s['name']}" for svc, s in tree)))
    by_id = {s["spanId"]: (svc, s) for svc, s in tree}
    roots = [s["name"] for _, s in tree if s.get("parentSpanId", "") not in by_id]
    ok("one root, no orphans", roots == ["POST /order"], roots)
    consumer = next(s for _, s in tree if s["name"] == "process orders")
    producer = by_id[consumer["parentSpanId"]][1]
    ok("the consumer links the producer", producer["name"] == "send orders"
       and consumer["links"][0]["spanId"] == producer["spanId"])
    ok("every role logs the trace_id", all(tid in logs(r) for r in ROLES))
    line = next(json.loads(x) for x in logs("front").splitlines() if tid in x)
    ok("the log's span_id is front's server span", by_id[line["span_id"]][1]["name"] == "POST /order", line)
    ok("an exemplar carries the trace ID", until(lambda: any(
        e.get("traceId") == tid for p in points("http.server.request.duration") for e in p.get("exemplars", []))))
    ok("no password in the log", not any("made-up-0001" in logs(r) for r in ROLES))
    ok("runtime metrics", until(lambda: list(points("go.memory.used", "worker"))))
    ok("server spans carry pyroscope.profile.id", all(
        attrs(s).get("pyroscope.profile.id") == s["spanId"] for _, s in tree if s["kind"] in (2, 5)))
    names = {s["name"] for _, s in spans()}
    ok("no /healthz spans, few names", len(names) <= 9 and not any("health" in n for n in names), sorted(names))
    ok("unknown tea is a 404", order(tea="coffee")[0] == 404)

    print("# faults")
    plain = order(tier="gold")[2]
    fault("pricing", "slow")
    slow = [order(tier="gold") for _ in range(8)]
    std = order(tier="standard")[2]
    ok("slow: gold only", slow[0][2] > 10 * plain and slow[0][2] > 5 * std,
       f"gold {plain} ms before, {slow[0][2]} ms after, standard {std} ms")
    cpu = until(lambda: "main.loyaltyDiscount" in (p := profile("process_cpu:cpu:nanoseconds:cpu:nanoseconds", "pricing")) and p, 60)
    ok("slow: main.loyaltyDiscount under main.priceOrder in the CPU profile", cpu and "main.priceOrder" in cpu)
    span_id = next(s["spanId"] for svc, s in whole_trace(slow[-1][1]["trace_id"])
                   if svc == "pricing" and s["kind"] == 2)
    now = int(time.time() * 1000)

    def span_profile():
        req = urllib.request.Request(PYRO + "/querier.v1.QuerierService/SelectMergeSpanProfile", json.dumps({
            "profileTypeID": "process_cpu:cpu:nanoseconds:cpu:nanoseconds", "spanSelector": [span_id],
            "labelSelector": '{service_name="pricing"}', "start": now - 600000, "end": now + 60000}).encode(),
            {"Content-Type": "application/json"})
        with urllib.request.urlopen(req, timeout=20) as r:
            return next(n for n in json.load(r)["flamegraph"]["names"] if n == "main.loyaltyDiscount")
    ok("slow: the span's own profile names main.loyaltyDiscount", until(span_profile, 40))
    fault("pricing", "slow=off")
    ok("slow: off again without a restart", order(tier="gold")[2] < 5 * plain + 20)

    fault("stock", "errors")
    many = [order() for _ in range(10)]
    ok("errors: 2 of 10 fail with 502", [s for s, _, _ in many].count(502) == 2)
    ok("errors: error spans arrive", until(lambda: {n for _, s in spans() if s.get("status", {}).get("code") == 2
       for n in [s["name"]]} >= {"POST /order", "POST /reserve", "reserve tea"}))
    ok("errors: front and stock log the reason", all("supplier did not confirm" in logs(r) for r in ("front", "stock")))
    fault("stock", "errors=off", "wait=400")
    waited = [order()[2] for _ in range(5)]
    ok("wait: 400 ms, and no CPU", min(waited) >= 400, waited)
    fault("stock", "wait=off", "lock")
    with cf.ThreadPoolExecutor(8) as pool:
        locked = sorted(ms for _, _, ms in pool.map(lambda _: order(), range(8)))
    ok("lock: eight at once queue up", locked[-1] >= 8 * 150 and locked[0] < 400, locked)
    fault("stock", "lock=off")
    block = until(lambda: "main.waitForWarehouse" in (p := profile("block:delay:nanoseconds:contentions:count", "stock"))
                  and "main.takeFromShelf" in p and p, 60)
    ok("wait and lock: main.waitForWarehouse and main.takeFromShelf in the block profile", block)
    ok("lock: main.takeFromShelf in the mutex profile", until(
        lambda: "main.takeFromShelf" in profile("mutex:delay:nanoseconds:contentions:count", "stock"), 40))
    stock_cpu = profile("process_cpu:cpu:nanoseconds:cpu:nanoseconds", "stock")
    ok("wait and lock: neither sleeper is in the CPU profile",
       "waitForWarehouse" not in stock_cpu and "writeLedger" not in stock_cpu)

    heap = lambda: sum(int(p["asInt"]) for p in list(points("go.memory.used", "worker"))[-2:])
    before = heap()
    fault("worker", "leak=2048")
    for _ in range(20):
        order()
    ok("leak: go.memory.used grows by 40 MiB", until(lambda: heap() - before > 38 << 20),
       f"{before >> 20} MiB before, {heap() >> 20} MiB after")
    ok("leak: main.keepReceipt in the heap profile", until(
        lambda: "main.keepReceipt" in profile("memory:inuse_space:bytes:space:bytes", "worker"), 60))
    fault("worker", "leak=off")

    fault("front", "drop-header")
    cut = order()[1]["trace_id"]
    tree = whole_trace(cut, {"front", "stock", "worker"}) or []
    time.sleep(2)
    lone = [s for svc, s in spans() if svc == "pricing" and s["kind"] == 2 and not s.get("parentSpanId")]
    ok("drop-header: pricing is a trace of its own", len(lone) == 1 and
       "pricing" not in {svc for svc, _ in spans(cut)}, f"front's trace {cut}, pricing's {lone and lone[0]['traceId']}")
    fault("front", "drop-header=off", "log-password")
    order(customer="c-0002", password="made-up-0002")
    ok("log-password: the made-up password is in the log", '"password":"made-up-0002"' in logs("front"))
    fault("front", "log-password=off", "user-label")
    for i in range(12):
        order(customer=f"c-{i:04d}")
    users = until(lambda: len(u := {attrs(p).get("user.id") for p in points("http.server.request.duration")} - {None}) >= 12 and u)
    ok("user-label: one label set a customer on the latency metric", users and len(users) == 12)
    fault("front", "user-label=off")
    wrong = docker("exec", f"{NET}-front", "/teashop", "fault", "slow", check=False)
    ok("a fault asked of the wrong role is refused", "front has no fault called" in wrong, wrong.strip())
    ok("every fault is off again", all(" off " in x for r in ROLES for x in fault(r).splitlines()))

    print("# SDK logs, env switches, shutdown")
    shop("SDK_LOGS=on", "FAULTS=errors=2,slow=1", front=["OTEL_METRIC_EXPORT_INTERVAL=600000", "OTEL_BSP_SCHEDULE_DELAY=600000"])
    ok("FAULTS: each role takes its own", "errors        2 " in fault("stock") and "slow          1 " in fault("pricing"))
    first, second = order(), order()
    ok("FAULTS=errors=2 fails every second order", (first[0], second[0]) == (200, 502))
    tid = first[1]["trace_id"]
    taken = lambda: sum(int(p["asInt"]) for p in points("teashop.orders") if attrs(p).get("teashop.outcome") == "failed")
    was, had = taken(), len([1 for svc, _ in spans(tid) if svc == "front"])
    start = time.time()
    for r in ROLES:
        docker("stop", "-t", "15", f"{NET}-{r}")
    took = time.time() - start
    ok("SIGTERM flushes: front's spans and metrics arrive at the last moment", until(
        lambda: taken() > was and len([1 for svc, _ in spans(tid) if svc == "front"]) > had, 10) and had == 0,
       f"four stops in {took:.1f}s, exit codes " + " ".join(docker("inspect", "-f", "{{.State.ExitCode}}", f"{NET}-{r}").strip() for r in ROLES))
    sdk = lambda: [r for svc, _, r in records("logs", "resourceLogs", "scopeLogs", "logRecords") if r.get("traceId") == tid]
    ok("SDK logs carry the trace ID, and stdout still has the line", until(lambda: len(sdk()) == 4, 10) and tid in logs("front"),
       f"{len(sdk())} records")

    print("# load and pager")
    shop()
    fault("pricing", "slow")
    docker("rm", "-f", f"{NET}-load", check=False)
    said = docker("run", "--rm", "--name", f"{NET}-load", "--network", NET, IMAGE, "load", "-rate", "40",
                  "-count", "200", "-gold", "0.1")
    report = [json.loads(x) for x in said.splitlines() if "customers served" in x]
    tiers = collections.Counter(json.loads(x)["tier"] for x in logs("front").splitlines() if '"order placed"' in x)
    ok("load: 200 orders, none failed", sum(r["orders"] for r in report) == 200 and not any(r["failed"] for r in report), report[-1])
    ok("load: about 1 in 10 is gold", 8 <= tiers["gold"] <= 36, dict(tiers))

    run("pager", "pager", "-deadman", "3s", opts=["-p", "127.0.0.1:18902:8080"])
    until(lambda: urllib.request.urlopen(PAGER + "/healthz", timeout=2).status == 200)

    def page(name, status="firing"):
        began = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() - 75))
        body = {"alerts": [{"status": status, "labels": {"alertname": name, "severity": "warning", "job": "teashop/front"},
                            "annotations": {"summary": "19% of orders take over 500ms"}, "startsAt": began,
                            "endsAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())}]}
        try:
            return urllib.request.urlopen(urllib.request.Request(PAGER + "/alerts", json.dumps(body).encode()), timeout=2).status
        except urllib.error.HTTPError as e:
            return e.code
        except TimeoutError:
            return "timeout"
    page("Watchdog"), page("OrdersSlow"), page("OrdersSlow", "resolved")
    codes = []
    for how in ("answer=500", "answer=400"):
        fault("pager", how)
        codes.append(page("OrdersSlow"))
    fault("pager", "answer=off", "hang")
    codes.append(page("OrdersSlow"))
    time.sleep(4)
    fault("pager", "hang=off")
    page("Watchdog")
    lines = [x for x in logs("pager").splitlines() if not x.startswith("{")]
    print("     " + "\n     ".join(lines))
    text = "\n".join(lines)
    ok("pager: 500, 400 and hang", codes == [500, 400, "timeout"], codes)
    ok("pager: every line under 100 characters", all(len(x) < 100 for x in lines))
    # startsAt has no fraction of a second, so the age is 1m15s or 1m16s
    ok("pager: firing, resolved, the dead man's switch and back", all(re.search(w, text) for w in (
        r"FIRING   OrdersSlow warning teashop/front for 1m1[56]s: 19%", "RESOLVED OrdersSlow", "DEADMAN  no Watchdog", "WATCHDOG back")))


def cleanup():
    names = docker("ps", "-aq", "--filter", f"name=^{NET}-", check=False).split()
    if names:
        docker("rm", "-f", *names, check=False)
    docker("network", "rm", NET, check=False)
    shutil.rmtree(out, ignore_errors=True)


signal.signal(signal.SIGTERM, lambda *_: sys.exit(1))  # so that a timeout cleans up too
try:
    test()
finally:
    if os.environ.get("KEEP"):
        print("kept:", out)
    else:
        cleanup()
print(f"failures: {failures}")
sys.exit(bool(failures))
