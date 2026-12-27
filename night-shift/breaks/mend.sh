#!/usr/bin/env bash
# the shop as it was, an empty board and a full budget
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
if kubectl -n night-shift get fence night-shift > /dev/null 2>&1; then
  # the switch back on, and the count of tonight's acts from zero: a person may, the hands may not
  kubectl -n night-shift delete configmap night-shift-budget --ignore-not-found
  kubectl apply -f "$here/../hands/limits.yaml"
fi
# the customers leave first and come back last, so the repair leaves no error in anybody's log
shop="$here/../../observability/shop/profiles"
kubectl -n teashop delete deploy load --ignore-not-found
kubectl -n teashop wait pod -l app=load --for=delete --timeout=1m
kubectl -n teashop delete deploy --all
kubectl kustomize "$shop" | python3 -c '
import sys
print("\n---\n".join(d for d in sys.stdin.read().split("\n---\n") if "\n  name: load\n" not in d))' |
  kubectl apply --server-side --force-conflicts -f - > /dev/null
for d in stock pricing worker front; do kubectl -n teashop rollout status "deploy/$d" --timeout=2m; done
kubectl apply --server-side --force-conflicts -k "$shop" > /dev/null
kubectl -n teashop rollout status deploy/load --timeout=2m
if [ "$(kubectl get namespace teashop -o jsonpath='{.metadata.labels.nightshift\.example/scope}')" = lab ]; then
  kubectl -n teashop label deploy front stock pricing worker nightshift.example/hands=allowed
fi
kubectl -n teashop delete events --all > /dev/null
if kubectl get crd workitems.board.nightshift.example > /dev/null 2>&1; then
  kubectl -n night-shift delete workitems --all
fi
