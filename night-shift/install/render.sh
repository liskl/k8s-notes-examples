#!/usr/bin/env bash
# How each rendered.yaml was made: helm template on the pinned charts, nothing else. Readers never run
# this. It needs Helm 3.13 or later and overwrites every rendered.yaml.
set -euo pipefail
cd "$(dirname "$0")"
S=oci://ghcr.io/kagent-dev/substrate/helm K=oci://ghcr.io/kagent-dev/kagent/helm
render() { # base chart version namespace
  local values=(); [ -f "$1/values.yaml" ] && values=(-f "$1/values.yaml")
  helm template "$1" "$2/$1" --version "$3" --namespace "$4" --kube-version 1.37.0 --include-crds \
    "${values[@]}" | sed 's/\xe2\x80\x94/-/g' > "$1/rendered.yaml"
  echo "$1: $(grep -c '^kind:' "$1/rendered.yaml") objects"
}
render substrate-crds    $S 1.1.0 ate-system
render substrate-podcert $S 1.1.0 podcertificate-controller-system
render substrate-atelet  $S 1.1.0 ate-system
render substrate         $S 1.1.0 ate-system
# cnpg/ is not rendered: it is the release file of CloudNativePG 1.30.3.
render kagent-crds       $K 1.1.1 kagent
render kagent            $K 1.1.1 kagent
