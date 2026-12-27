#!/usr/bin/env bash
# pricing turns slow by itself: no rollout, no growth
set -euo pipefail
kubectl -n teashop exec deploy/pricing -- /teashop fault slow
