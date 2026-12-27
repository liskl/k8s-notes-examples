#!/usr/bin/env bash
# Everything up.sh and this book put into No. 00's lab, taken off again in the order that works: what a
# controller has to let go of goes before that controller. The lab itself stays.
set -uo pipefail
: "${KUBECONFIG:?set it to the file of your lab, so that nothing here can reach another cluster}"
N=$(cd "$(dirname "$0")" && pwd)
say() { printf '\n== %s\n' "$*"; }
off() { kubectl delete --ignore-not-found --timeout=4m "$@"; }

say 'the night shift, its policies first'
off -k "$N/fence"
off -n night-shift cronjob patrol
off -n kagent agents,agenttemplates,harnesses,remotemcpservers --all
off namespace night-shift
off crd workitems.board.nightshift.example fences.board.nightshift.example
off clusterrole,clusterrolebinding night-shift-look night-shift-board-look

say 'kagent, its workers while Substrate still runs'
off -n kagent workerpools --all
kubectl -n kagent wait pods -l ate.dev/worker-pool --for=delete --timeout=4m
off -k "$N/install/kagent"
off -k "$N/install/kagent-crds"

say 'Agent Substrate, the sandbox class first'
off sandboxconfigs --all
off -k "$N/install/substrate"
off -k "$N/install/substrate-atelet"
off -k "$N/install/substrate-podcert"
off namespace podcertificate-controller-system
off -k "$N/install/substrate-crds"
kubectl get clustertrustbundles -o name | grep -F -e ate.dev | xargs -r kubectl delete

say 'the database, the model server'\''s name, the signals and the shop'
off namespace models db teashop
off -k "$N/install/cnpg"
off -k "$N/observability"
kubectl label nodes -l k8s-notes.lab/state k8s-notes.lab/state-

say 'what is left'
kubectl get namespaces
kubectl get pv
