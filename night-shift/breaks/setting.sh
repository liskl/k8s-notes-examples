#!/usr/bin/env bash
# a rollout of pricing changes a setting, and the shop turns slow
set -euo pipefail
kubectl -n teashop set env deploy/pricing FAULTS=slow
