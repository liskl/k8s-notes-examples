#!/usr/bin/env bash
# four times the customers, and stock keeps a ledger that takes one order at a time (since long before tonight)
set -euo pipefail
kubectl -n teashop set env deploy/stock FAULTS=lock=50 --dry-run=client -o json |
  python3 -c '
import json, sys
d = json.load(sys.stdin); d.pop("status", None)
d["metadata"] = {k: d["metadata"][k] for k in ("name", "namespace", "labels")}
print(json.dumps(d))' | kubectl replace --force -f -
kubectl -n teashop rollout status deploy/stock --timeout=2m
kubectl -n teashop patch deploy/load --type=json -p '[{"op": "replace",
  "path": "/spec/template/spec/containers/0/args/3", "value": "-rate=19"}]'
