# Small functions for chapters 2 to 4, where the only place to read telemetry is the log of the
# gateway's debug exporter. Load them with ". $O/breaks/debug.sh". They need kubectl and python3.

# otlp logs|metrics|traces [SERVICE]: post the OTLP JSON on stdin, from a podinfo Pod inside the lab
otlp() { kubectl -n hello exec -i "${SENDER:-deploy/podinfo}" -- curl -sS -m 10 \
    -H 'Content-Type: application/json' --data-binary @- \
    "http://${2:-otel-gateway}.observability.svc:4318/v1/$1"; echo; }

# record TEXT...: the last record in the gateway's log that holds every TEXT, below its resource
# (a metric's exemplars are left out)
record() { kubectl -n observability logs deploy/otel-gateway | python3 -c '
import re, sys
found = "no such record"
for block in re.split(r"^(?=.*Resource(?:Log|Spans|Metrics) #\d+$)", sys.stdin.read(), flags=re.M)[1:]:
    head, *records = re.split(r"^(?=(?:LogRecord|Span|Metric) #\d+$)", block, flags=re.M)
    for r in records:
        r = re.split(r"^(?:Scope|\t\{)", r, flags=re.M)[0]
        r = re.sub(r"Exemplars:\n(?:Exemplar #.*\n(?:     -> .*\n)*)*", "", r)
        if all(t in r for t in sys.argv[1:]): found = head[head.index("Resource attributes"):].split("Scope")[0] + r
print(found.rstrip())' "$@"; }

# spans TRACE_ID: the spans of one trace that the gateway printed, each under its parent
spans() { kubectl -n observability logs deploy/otel-gateway | python3 -c '
import re, sys
seen, service = {}, "?"
for line in sys.stdin:
    if m := re.search(r"-> service\.name: Str\((.*)\)", line): service = m[1]
    if m := re.match(r"    (Trace ID|Parent ID|ID|Name|Kind) +: ?(.*)", line):
        if m[1] == "Trace ID": s = {"service": service}
        s[m[1]] = m[2].strip()
        if m[1] == "ID" and s["Trace ID"] == sys.argv[1]: seen[m[2]] = s
def show(parent, depth):
    for s in seen.values():
        if s["Parent ID"] == parent or (depth == 0 and s["Parent ID"] not in seen):
            print("%-28s %-8s %-9s id %s  parent %s" % ("  " * depth + s["Name"], s["service"],
                  s["Kind"], s["ID"], s["Parent ID"] or "none"))
            show(s["ID"], depth + 1)
show(None, 0)
print(len(seen), "spans")' "$1"; }

# meter gateway|NODE PATTERN: the numbers a Collector keeps about itself; a node's name means its agent
meter() { local pod which=(-l app=otel-gateway)
  [ "$1" = gateway ] || which=(-l app=otel-agent --field-selector "spec.nodeName=$1")
  pod=$(kubectl -n observability get pod "${which[@]}" -o name)
  kubectl get --raw "/api/v1/namespaces/observability/pods/${pod#pod/}:8888/proxy/metrics" \
    | grep -E "^otelcol_($2)" | sed -E 's/,?(server_address|server_port)="[^"]*"//g'; }

# traceid: the last trace_id in the JSON on stdin, such as an order's answer or a log line
traceid() { grep -o '"trace_id":"[0-9a-f]*' | tail -n 1 | cut -d '"' -f 4; }

# ask [curl flags] URL: any other request from inside the lab, with its HTTP status at the end
ask() { kubectl -n hello exec "${SENDER:-deploy/podinfo}" -- curl -sS -m 3 -w ' (%{http_code})\n' "$@"; }

# validate: the gateway's Collector checks the configuration on stdin, and runs nothing
validate() { kubectl -n observability exec -i deploy/otel-gateway -- \
    /otelcol-k8s validate --config=/dev/stdin && echo valid; }

# agentlog NODE: the log of the agent on that node
agentlog() { kubectl -n observability logs "$(kubectl -n observability get pod -l app=otel-agent \
    --field-selector "spec.nodeName=$1" -o name)"; }
