# Field Guide 12's helpers: small shell functions that shorten what you type. Load them with
#
#   . $O/helpers.sh
#
# in every new terminal, after KUBECONFIG, PATH and O are set. Each page shows a helper the first
# time it uses one. They need kubectl, curl and python3. The one password here is made up, and it
# opens nothing but the lab's Grafana.
DOOR=${DOOR:-127.0.0.1:8080}
TEA=${TEA:-admin:made-up-tea}

# order [curl flags]: one customer orders tea, through the lab's Gateway
order() { curl -s -m 30 -H 'Host: teashop.localhost' -d customer=you -d tea=oolong \
    "$@" "http://$DOOR/order"; }

# fault ROLE [FAULT | FAULT=NUMBER | FAULT=off]...: switch a built-in bug of the shop; no name lists them
fault() { local role=$1 ns=teashop; shift; [ "$role" != pager ] || ns=observability
  kubectl -n $ns exec "deploy/$role" -- /teashop fault "$@"; }

# grafana SOURCE PATH [curl flags]: ask a data source through Grafana, the way your browser does
grafana() { local at=$1/$2; shift 2
  curl -s -m 60 -u "$TEA" -H 'Host: grafana.localhost' "$@" "http://$DOOR/api/datasources/proxy/uid/$at"; }

# lq 'LOGQL' [MINUTES] [LINES]: log lines or values from Loki, oldest first
lq() { grafana loki loki/api/v1/query_range -G --data-urlencode "query=$1" \
    -d "start=$(($(date +%s) - ${2:-15} * 60))" -d "limit=${3:-20}" | python3 -c '
import json, sys
t = sys.stdin.read()
try: r = json.loads(t)["data"]
except ValueError: sys.exit("Loki says: " + t.strip())
if r["resultType"] == "streams":
    for _, line in sorted((v[0], v[1]) for s in r["result"] for v in s["values"]): print(line)
else:
    for s in r["result"]: print(json.dumps(s["metric"]), s["values"][-1][1])'; }

# fields 'LOGQL' [MINUTES]: the newest record that matches: its labels, its structured metadata,
# what the query parsed, and the line
fields() { grafana loki loki/api/v1/query_range -G --data-urlencode "query=$1" \
    -d limit=1 -d "start=$(($(date +%s) - ${2:-15} * 60))" \
    -H 'X-Loki-Response-Encoding-Flags: categorize-labels' | python3 -c '
import json, sys, textwrap
r = json.load(sys.stdin)["data"]["result"]
if not r: sys.exit("no line matches")
def show(title, fields):
    print(title)
    for k, v in sorted(fields.items()): print("  %-27s %s" % (k, v if len(v) < 75 else "..." + v[-70:]))
stamp, line, rest = r[0]["values"][0]
show("LABELS: one set of these is one stream", r[0]["stream"])
show("STRUCTURED METADATA: belongs to this line alone", rest.get("structuredMetadata", {}))
if "parsed" in rest: show("PARSED: read out of the line by this query", rest["parsed"])
print("THE LINE")
for part in textwrap.wrap(line, 100, break_on_hyphens=False): print("  " + part)'; }

# cost 'LOGQL': what a query made Loki read, over the last 15 minutes
cost() { grafana loki loki/api/v1/query_range -G --data-urlencode "query=$1" \
    -d "start=$(($(date +%s) - 900))" | python3 -c '
import json, sys
s = json.load(sys.stdin)["data"]["stats"]["summary"]
print("%7d lines, %6d kB read, %4d ms" % (s["totalLinesProcessed"],
      s["totalBytesProcessed"] / 1000, s["execTime"] * 1000))'; }

# pq 'PROMQL': the value of every series now, from Prometheus
pq() { grafana prom api/v1/query -G --data-urlencode "query=$1" | python3 -c '
import json, sys
r = json.load(sys.stdin)
if r["status"] != "success": sys.exit("Prometheus says: " + r["error"])
d = r["data"]
if d["resultType"] == "scalar": print(d["result"][1])
else:
    for s in sorted(d["result"], key=lambda s: str(s["metric"])):
        m = dict(s["metric"]); name = m.pop("__name__", "")
        v = s["value"][1] if "value" in s else "%d samples" % len(s["values"])
        print(name + "{" + ", ".join(k + "=\"" + x + "\"" for k, x in sorted(m.items())) + "}", v)'; }

# raw 'NAME{...}[RANGE]': the samples behind a number, one a line with its time (UTC), as Prometheus
# keeps them.
# The k8s_ and service_ labels are left out, to keep the lines short.
raw() { grafana prom api/v1/query -G --data-urlencode "query=$1" | python3 -c '
import json, sys, textwrap, time
r = json.load(sys.stdin)
if r["status"] != "success": sys.exit("Prometheus says: " + r["error"])
for s in sorted(r["data"]["result"], key=lambda s: str(s["metric"])):
    m = s["metric"]; name = m.pop("__name__", "")
    print(textwrap.fill(name + "{" + ", ".join(k + "=\"" + v + "\"" for k, v in sorted(m.items())
          if not k.startswith(("k8s_", "service_"))) + "}", 100))
    for t, v in s.get("values") or [s.get("value") or s["histogram"]]:
        if isinstance(v, dict): v = "count %(count)s, sum %(sum)s" % v
        print("  " + time.strftime("%H:%M:%S", time.gmtime(t)), v)'; }

# exemplars [MS] [MINUTES]: orders slower than MS (500), each with its trace ID, newest first
exemplars() { grafana prom api/v1/query_exemplars -G \
    --data-urlencode 'query=http_server_request_duration_seconds_bucket{job="teashop/front"}' \
    -d "start=$(($(date +%s) - ${2:-5} * 60))" -d "end=$(date +%s)" | python3 -c '
import json, sys, time
seen = {}
for s in json.load(sys.stdin)["data"]:
    for e in s["exemplars"]:
        if float(e["value"]) * 1000 >= float(sys.argv[1]): seen[e["labels"].get("trace_id")] = e
for t, e in sorted(seen.items(), key=lambda x: -x[1]["timestamp"]):
    print(time.strftime("%H:%M:%S", time.gmtime(e["timestamp"])), "%6.0f ms " % (float(e["value"]) * 1000), t)
' "${1:-500}"; }

# tq 'TRACEQL' [MINUTES] [TRACES]: traces that match, newest first, their IDs padded to 32 digits
tq() { grafana tempo api/search -G --data-urlencode "q=$1 with (most_recent=true)" -d "limit=${3:-5}" \
    -d "start=$(($(date +%s) - ${2:-15} * 60))" -d "end=$(date +%s)" | python3 -c '
import json, sys
t = sys.stdin.read()
try: r = json.loads(t)
except ValueError: sys.exit("Tempo says: " + t.strip())
for x in sorted(r.get("traces", []), key=lambda x: -int(x["startTimeUnixNano"])):
    print(x["traceID"].zfill(32), "%5d ms" % x.get("durationMs", 0),
          x.get("rootServiceName", "?"), "|", x.get("rootTraceName", "?"))'; }

# tspans 'TRACEQL' [MINUTES] [TRACES]: the spans that matched, not only their traces, with what select() adds
# with (most_recent=true): without it Tempo stops at the first traces it finds, which are seldom the newest
tspans() { grafana tempo api/search -G --data-urlencode "q=$1 | select(name) with (most_recent=true)" \
    -d "limit=${3:-3}" -d spss=10 \
    -d "start=$(($(date +%s) - ${2:-15} * 60))" -d "end=$(date +%s)" | python3 -c '
import json, sys
t = sys.stdin.read()
try: r = json.loads(t)
except ValueError: sys.exit("Tempo says: " + t.strip())
def line(attributes):
    return ", ".join(sorted("%s=%s" % (a["key"], next(iter(a["value"].values()), "")) for a in attributes))
for x in sorted(r.get("traces", []), key=lambda x: -int(x["startTimeUnixNano"])):
    for group in x["spanSets"]:
        print(x["traceID"].zfill(32), group["matched"], "matched", line(group.get("attributes", [])))
        for s in sorted(group["spans"], key=lambda s: int(s["startTimeUnixNano"])):
            print("  %-38s %7.1f ms  %s" % (s["name"], int(s["durationNanos"]) / 1e6,
                  line(s.get("attributes", []))))'; }

# tm 'TRACEQL' [MINUTES]: one number a group, counted by Tempo from the spans themselves
tm() { grafana tempo api/metrics/query -G --data-urlencode "q=$1" \
    -d "start=$(($(date +%s) - ${2:-5} * 60))" -d "end=$(date +%s)" | python3 -c '
import json, sys
t = sys.stdin.read()
try: r = json.loads(t)
except ValueError: sys.exit("Tempo says: " + t.strip())
for s in sorted(r.get("series", []), key=str):
    names = ["%s=%s" % (l["key"], next(iter(l["value"].values()))) for l in s["labels"]]
    print("%10.4f  %s" % (s.get("value", float("nan")), ", ".join(names)))'; }

# trace ID: one trace as a tree, each span with its service, its start and its length
trace() { grafana tempo "api/v2/traces/$1" | python3 -c '
import json, sys
t = sys.stdin.read()
try: r = json.loads(t)["trace"].get("resourceSpans", [])
except (ValueError, KeyError): sys.exit("Tempo says: " + (t.strip() or "no such trace"))
spans = {}
for rs in r:
    a = {x["key"]: x["value"].get("stringValue") for x in rs["resource"]["attributes"]}
    for ss in rs["scopeSpans"]:
        for s in ss["spans"]: spans[s["spanId"]] = dict(s, service=a.get("service.name", "?"))
if not spans: sys.exit("Tempo knows no such trace (yet)")
start = min(int(s["startTimeUnixNano"]) for s in spans.values())
def show(parent, depth):
    for s in sorted(spans.values(), key=lambda s: int(s["startTimeUnixNano"])):
        p = s.get("parentSpanId") or ""
        if p == parent or (parent == "" and p not in spans):
            at, end = int(s["startTimeUnixNano"]), int(s["endTimeUnixNano"])
            bad = "  ERROR" if s.get("status", {}).get("code") in (2, "STATUS_CODE_ERROR") else ""
            print("%-44s %-8s +%6.1f ms %7.1f ms%s" % ("  " * depth + s["name"], s["service"],
                  (at - start) / 1e6, (end - at) / 1e6, bad))
            show(s["spanId"], depth + 1)
show("", 0)'; }

# whole ID [SPANS]: wait until a trace has that many spans (9 unless you say), then print it
whole() { local n=${2:-9} try
  for try in $(seq 40); do [ "$(trace "$1" 2>/dev/null | wc -l)" -ge "$n" ] && break; sleep 1; done
  trace "$1"; }

# span ID NAME: every span with this name in one trace, with all that it carries
span() { grafana tempo "api/v2/traces/$1" | python3 -c '
import base64, json, sys
def short(id): return base64.b64decode(id or "").hex()
def show(title, attributes):
    for a in sorted(attributes, key=lambda a: a["key"]):
        print("  %-9s %-28s %s" % (title, a["key"], next(iter(a["value"].values()), "")))
for rs in json.load(sys.stdin)["trace"].get("resourceSpans", []):
    for s in (s for ss in rs["scopeSpans"] for s in ss["spans"] if s["name"] == sys.argv[1]):
        status = s.get("status", {})
        print(s["name"], "|", s["kind"][10:].lower(), "|", "%.1f ms" % (
              (int(s["endTimeUnixNano"]) - int(s["startTimeUnixNano"])) / 1e6), "| status",
              status.get("code", "STATUS_CODE_UNSET")[12:].lower(), status.get("message", ""))
        print("  %-9s %-28s %s" % ("id", "span", short(s["spanId"])))
        print("  %-9s %-28s %s" % ("id", "parent", short(s.get("parentSpanId")) or "none"))
        show("attribute", s.get("attributes", []))
        for e in s.get("events", []): show("event", e.get("attributes", []))
        for l in s.get("links", []): print("  %-9s %-28s %s" % ("link", "span", short(l["spanId"])))
        show("resource", rs["resource"]["attributes"])' "$2"; }

# ptype TYPE: Pyroscope's full name of a profile type, for the short one
ptype() { case ${1:-cpu} in
    cpu) echo process_cpu:cpu:nanoseconds:cpu:nanoseconds ;;
    heap) echo memory:inuse_space:bytes:space:bytes ;; # still held
    alloc) echo memory:alloc_space:bytes:space:bytes ;; # ever asked for
    goroutine) echo goroutine:goroutine:count:goroutine:count ;;
    mutex|block) echo "$1:delay:nanoseconds:contentions:count" ;;
  esac; }

# pyro SERVICE [TYPE] [MINUTES] [TRACE]: one merged profile as JSON, of a service or of one trace
# AT=SECONDS in front of it moves the end of the window from now to that moment
pyro() { local now=${AT:-$(date +%s)}
  printf '{"profileTypeID":"%s","labelSelector":"{service_name=\\"%s\\"}","start":%d000,"end":%d000%s}' \
    "$(ptype "$2")" "$1" $((now - ${3:-5} * 60)) "$now" "${4:+,\"traceIdSelector\":[\"$4\"]}" \
    | grafana pyroscope querier.v1.QuerierService/SelectMergeProfile \
        -H 'Content-Type: application/json' -d @-; }

# flame SERVICE [TYPE] [MINUTES] [TRACE]: a flame graph as text, the root on top, 5% and more
flame() { pyro "$@" | python3 -c '
import json, sys
p = json.load(sys.stdin); s = p.get("stringTable", [])
if not p.get("sample"): sys.exit("an empty graph: no samples")
unit = s[int(p["sampleType"][0].get("unit", 0))]
def size(v): return {"nanoseconds": "%.2f s" % (v / 1e9), "bytes": "%.1f MiB" % (v / 2**20)}.get(unit, str(v))
func = {f["id"]: s[int(f["name"])].rsplit("/", 1)[-1] for f in p["function"]}
code = {l["id"]: [func[x["functionId"]] for x in l["line"]][::-1] for l in p["location"]}
root = {"name": "all of it", "total": 0, "self": 0, "calls": {}}
for one in p["sample"]:
    v, at = int(one["value"][0]), root
    at["total"] += v
    for name in (n for l in reversed(one["locationId"]) for n in code[l]):
        at = at["calls"].setdefault(name, {"name": name, "total": 0, "self": 0, "calls": {}})
        at["total"] += v
    at["self"] += v
out = ["  TOTAL      SELF       SHARE"]
def show(f, depth):
    if f["total"] * 20 < root["total"]: return
    out.append("%10s %10s %5.1f%%  %s" % (size(f["total"]), size(f["self"]), 100 * f["total"] / root["total"],
               ("| " * depth + f["name"])[:74]))
    for c in sorted(f["calls"].values(), key=lambda c: -c["total"]): show(c, depth + 1)
show(root, 0); print("\n".join(out))'; }

# hot SERVICE [TYPE] [MINUTES] [TRACE]: the lines of code by their own cost (flat), then the calls (cum)
hot() { pyro "$@" | python3 -c '
import collections, json, sys
p = json.load(sys.stdin); s = p.get("stringTable", [])
if not p.get("sample"): sys.exit("an empty graph: no samples")
func = {f["id"]: (s[int(f["name"])], s[int(f["filename"])]) for f in p["function"]}
unit = s[int(p["sampleType"][0].get("unit", 0))]
def size(v): return {"nanoseconds": "%.2f s" % (v / 1e9), "bytes": "%.1f MiB" % (v / 2**20)}.get(unit, str(v))
def last(path): return path.rsplit("/", 1)[-1]
def line(x): n, f = func[x["functionId"]]; return "%s %s:%s" % (last(n), last(f), x["line"])
code = {l["id"]: [line(x) for x in l["line"]] for l in p["location"]}
flat, cum, total = collections.Counter(), collections.Counter(), 0
for one in p["sample"]:
    v = int(one["value"][0]); stack = [n for l in one["locationId"] for n in code[l]]
    total += v; flat[stack[0]] += v
    for n in set(stack): cum[n] += v
out = ["  FLAT    CUM          CUM  function, file:line"]
for n in sorted(cum, key=lambda n: (-flat[n], -cum[n])):
    if flat[n] * 20 >= total or (n.startswith("main.") and cum[n] * 250 >= total):
        shares = 100 * flat[n] / total, 100 * cum[n] / total
        out.append("%5.1f%% %5.1f%% %11s  %s" % (*shares, size(cum[n]), n[:76]))
print("\n".join(out))'; }

# pages [MINUTES]: what the pager printed, without the Watchdog's sign of life
pages() { kubectl -n observability logs deploy/pager --since="${1:-15}m" | grep -v -e WATCHDOG -e '^{'; }

# fresh: how old is the newest thing each store holds about front, and the pager's last sign of life
# (Tempo is asked about five minutes only: over an hour, one search in twenty missed the newest trace)
fresh() { local now; now=$(date +%s)
  { echo "loki|its newest log line|$(grafana loki loki/api/v1/query_range -G -d limit=1 -d since=1h \
      --data-urlencode 'query={service_name="front"}' | grep -oE '\["[0-9]{10}' | tail -n 1)"
    echo "prometheus|its newest sample|$(grafana prom api/v1/query -G --data-urlencode "query=max(
      max_over_time(timestamp(http_server_request_duration_seconds_count{job=\"teashop/front\"})[1h:5s]))" \
      | grep -oE '"[0-9]{10}[.0-9]*"')"
    echo "tempo|its newest trace, by search|$(grafana tempo api/search -G -d limit=20 \
      -d "start=$((now - 300))" -d "end=$now" \
      --data-urlencode 'q={ resource.service.name = "front" } with (most_recent=true)' \
      | grep -oE 'startTimeUnixNano":"[0-9]{10}' | sort | tail -n 1)"
    echo "pyroscope|its newest heap profile|$(printf \
      '{"profileTypeID":"%s","labelSelector":"%s","step":5,"start":%d000,"end":%d000}' \
      "$(ptype heap)" '{service_name=\"front\"}' $((now - 3600)) "$now" \
      | grafana pyroscope querier.v1.QuerierService/SelectSeries -H 'Content-Type: application/json' -d @- \
      | grep -oE 'timestamp":"[0-9]{10}' | tail -n 1)"
    echo "pager|the last WATCHDOG line|$(kubectl -n observability logs deploy/pager --since=1h --timestamps \
      | grep WATCHDOG | tail -n 1 | cut -d' ' -f1 | date -f - +%s)"
  } | python3 -c '
import re, sys
for l in sys.stdin:
    store, what, at = l.split("|"); at = re.search(r"\d{10}", at)
    age = "%d s" % (int(sys.argv[1]) - int(at[0])) if at else "nothing"
    print("%-11s %9s  %s" % (store, age, what))' "$now"; }
