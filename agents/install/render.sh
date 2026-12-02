#!/usr/bin/env bash
# Renders every chart this folder installs into its base's rendered.yaml. You do not need to run it:
# the rendered files are committed, and the book installs them with `kubectl apply -k`. It is here so
# anyone can see, and repeat, exactly how each file was made. Needs Helm 3.13 or later.
#
#   chart, version, values.yaml ──helm template──> <base>/rendered.yaml ──kubectl apply -k──> the lab
set -euo pipefail
cd "$(dirname "$0")"
SUBSTRATE=oci://ghcr.io/kagent-dev/substrate/helm
KAGENT=oci://ghcr.io/kagent-dev/kagent/helm

# render BASE RELEASE NAMESPACE CHART VERSION [helm flags]
render() {
  local base=$1 release=$2 namespace=$3 chart=$4 version=$5
  shift 5
  local values=()
  [ -f "$base/values.yaml" ] && values=(-f "$base/values.yaml")
  helm template "$release" "$chart" --version "$version" --namespace "$namespace" \
    --kube-version 1.37.0 --include-crds "${values[@]}" "$@" | sed 's/ \xe2\x80\x94 / - /g' > "$base/rendered.yaml"
  echo "$base: $(grep -c '^kind:' "$base/rendered.yaml") objects"
}

render cnpg cnpg cnpg-system cloudnative-pg 0.29.2 --repo https://cloudnative-pg.github.io/charts
render substrate-crds substrate-crds ate-system "$SUBSTRATE/substrate-crds" 1.0.1
render substrate-podcert substrate-podcert podcertificate-controller-system "$SUBSTRATE/substrate-podcert" 1.0.1
render substrate-atelet substrate-atelet ate-system "$SUBSTRATE/substrate-atelet" 1.0.1
render substrate substrate ate-system "$SUBSTRATE/substrate" 1.0.1
render substrate-atelet-kagent substrate-atelet ate-system "$SUBSTRATE/substrate-atelet" 1.0.1
render substrate-kagent substrate ate-system "$SUBSTRATE/substrate" 1.0.1
render kagent-crds kagent-crds kagent "$KAGENT/kagent-crds" 1.0.1
render kagent kagent kagent "$KAGENT/kagent" 1.0.1
