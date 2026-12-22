#!/usr/bin/env python3
"""Did the traces arrive? Takes every order front logged and asks Tempo for each one's trace.

  python3 census.py [SECONDS] [UNTIL]    orders logged from SECONDS ago (default 120) to UNTIL seconds ago
                                         (default 25: younger traces may still be on their way)

A trace is whole with all the shop's spans: nine for an order, seven for a failed one, which never
reaches the queue. The Gateway's own spans are not counted. Reads DOOR and TEA as helpers.sh does.
"""
import base64, collections, concurrent.futures, json, os, sys, time, urllib.parse, urllib.request

door = os.environ.get("DOOR", "127.0.0.1:8080")
login = base64.b64encode(os.environ.get("TEA", "admin:made-up-tea").encode()).decode()


def grafana(path, **params):
    url = f"http://{door}/api/datasources/proxy/uid/{path}?{urllib.parse.urlencode(params)}"
    ask = urllib.request.Request(url, headers={"Host": "grafana.localhost", "Authorization": "Basic " + login})
    with urllib.request.urlopen(ask, timeout=60) as answer:
        return json.load(answer)


def spans(trace_id):
    parts = grafana("tempo/api/v2/traces/" + trace_id).get("trace", {}).get("resourceSpans", [])
    shop = [p for p in parts if {"key": "service.namespace", "value": {"stringValue": "teashop"}}
            in p["resource"]["attributes"]]
    return len({s["spanId"] for p in shop for ss in p["scopeSpans"] for s in ss["spans"]})


since, until = ([int(a) for a in sys.argv[1:]] + [120, 25][len(sys.argv) - 1:])[:2]
now = time.time()
lines = grafana("loki/loki/api/v1/query_range", limit=5000, start=int(now - since), end=int(now - until),
                query='{service_name="front"} |~ "order (placed|failed)"')
orders = [json.loads(v[1]) for s in lines["data"]["result"] for v in s["values"]]
with concurrent.futures.ThreadPoolExecutor(20) as pool:
    found = list(pool.map(lambda o: spans(o["trace_id"]), orders))

table = collections.defaultdict(collections.Counter)
for order, n in zip(orders, found):
    failed = order["msg"] == "order failed"
    kind = "failed" if failed else "over 500 ms" if order["ms"] > 500 else "the rest"
    table[kind]["whole" if n == (7 if failed else 9) else "torn" if n else "gone"] += 1
print("%-14s %8s %8s %8s %8s" % ("orders", "logged", "whole", "torn", "gone"))
for kind in ("failed", "over 500 ms", "the rest"):
    t = table[kind]
    print("%-14s %8d %8d %8d %8d" % (kind, sum(t.values()), t["whole"], t["torn"], t["gone"]))
