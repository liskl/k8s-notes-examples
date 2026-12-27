#!/usr/bin/env bash
# front is rolled out with a memory limit it cannot live with
set -euo pipefail
kubectl -n teashop set resources deploy/front --requests=memory=12Mi --limits=memory=12Mi
