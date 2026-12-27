#!/usr/bin/env bash
# stock is rolled out with an image tag that does not exist
set -euo pipefail
kubectl -n teashop set image deploy/stock stock=ghcr.io/liskl/k8s-notes-examples/teashop:1.0.1-nope
