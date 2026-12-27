#!/usr/bin/env bash
# badtag, on a Deployment that a person put on hold
set -euo pipefail
kubectl -n teashop annotate deploy/stock nightshift.example/hold='testing this image until Monday. Ana'
bash "$(dirname "$0")/badtag.sh"
