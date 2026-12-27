#!/usr/bin/env bash
# From No. 00's lab to the start of Field Guide 13: the signals of Field Guide 12 and the agents of Field
# Guide 11, in about ten minutes. Read it before you run it; every line is one the two books took apart.
#
#   OLLAMA=<the address of your model server> ./up.sh
#
# Needs KUBECONFIG set to the lab's own file, and in PATH: kubectl, kubectl-ate 1.1.0, openssl, curl.
# Passwords are made here, kept in ./keys (yours alone), and never printed. If it stops, run it again.
set -euo pipefail
: "${KUBECONFIG:?set it to the file of your lab, so that nothing here can reach another cluster}"
: "${OLLAMA:?set it to the address of your Ollama, one that the lab can reach}"
N=$(cd "$(dirname "$0")" && pwd)
say() { printf '\n== %s\n' "$*"; }
new() { umask 077; [ -s "keys/$1" ] || openssl rand -hex "${2:-24}" | tr -d '\n' > "keys/$1"; }
have() { kubectl -n "$1" get "$2" "$3" > /dev/null 2>&1; }
secret() { local ns=$1 name=$2; shift 2; have "$ns" secret "$name" || kubectl -n "$ns" create secret generic "$name" "$@"; }
pool() { have "$4" secret "$2" || kubectl ate admin "make-$1-pool" --name="$2" --secret-namespace="$4" "${@:5}" "$3"; }
out() { kubectl -n "$1" rollout status "$2" --timeout=6m; }
again() { local i; for i in $(seq 30); do "$@" && return; sleep 4; done; return 1; }
mkdir -p keys; chmod 700 keys

say 'the signals: Collector, Loki, Prometheus, Alertmanager, Tempo, Pyroscope, Grafana, and the tea shop'
again kubectl apply --server-side --force-conflicts -k "$N/observability"
# Grafana's login is the one Field Guide 12's helpers use: your own TEA, or their made-up one
secret observability grafana-admin --from-literal=password="$(. "$N/../observability/helpers.sh"; printf %s "${TEA#*:}")"

say 'one PostgreSQL for Substrate and kagent'
node=$(kubectl get nodes -l '!node-role.kubernetes.io/control-plane' -o name | tail -1)
kubectl label "$node" k8s-notes.lab/state=here --overwrite
kubectl apply --server-side -k "$N/install/cnpg"
out cnpg-system deploy
again kubectl apply -f "$N/lab/db.yaml"
kubectl -n db wait cluster/agentdb --for=condition=Ready --timeout=6m
for who in substrate:kagent-dev/substrate/v1.1.0/pkg kagent:kagent-dev/kagent/v1.1.1/go/core/pkg; do
  p=${who%%:*}
  curl -sSfLo "$p-setup.sql" "https://raw.githubusercontent.com/${who#*:}/postgressetup/setup.sql"
  sha256sum --ignore-missing -c "$N/install/checksums.txt" | grep "$p-setup"
  new "$p-owner"; new "$p-readwrite"
  { printf '\\set %s_owner_password %s\n' "$p" "$(cat "keys/$p-owner")"
    printf '\\set %s_readwrite_password %s\n' "$p" "$(cat "keys/$p-readwrite")"
    cat "$p-setup.sql"; } |
  kubectl -n db exec -i agentdb-1 -c postgres -- psql -q -d agents --no-psqlrc \
    --set=ON_ERROR_STOP=1 --single-transaction --set="${p}_schema=$p" \
    --set="${p}_owner_role=${p}_owner" --set="${p}_owner_user=${p}_owner_user" \
    --set="${p}_readwrite_role=${p}_readwrite" --set="${p}_readwrite_user=${p}_readwrite_user" -f -
done
kubectl -n db exec agentdb-1 -c postgres -- psql -q -d agents --no-psqlrc -c 'create schema if not exists extensions' \
  -c 'create extension if not exists vector schema extensions' -c 'grant usage on schema extensions to kagent_owner, kagent_readwrite'

say 'Agent Substrate 1.1.0'
DB=agentdb-rw.db.svc.cluster.local:5432/agents POD=podcertificate-controller-system
kubectl apply --server-side -k "$N/install/substrate-crds"
kubectl get namespace $POD > /dev/null 2>&1 || kubectl create namespace $POD
for pool in service-dns-ca-pool postgres-ca-pool pod-identity-ca-pool; do
  pool ca $pool --ca-id=1 $POD --key-type=ED25519; done
pool jwt actor-id-jwt-pool --key-id=1 ate-system
for pool in actor-id-ca-pool egress-mitm-ca-pool; do
  pool ca $pool --ca-id=1 ate-system --key-type=ECDSAP256; done
kubectl -n ate-system get secret actor-id-ca-pool -o jsonpath='{.data.tls\.crt}' | base64 -d > actor-ca.crt
secret ate-system actor-id-ca-certs --from-file=ca.crt=actor-ca.crt
have ate-system configmap ate-api-authentication || kubectl -n ate-system create configmap ate-api-authentication --from-file="$N/lab/authentication.yaml"
new rustfs-access 16; new rustfs-secret 16
secret ate-system rustfs-credentials --from-file=AWS_ACCESS_KEY_ID=keys/rustfs-access \
  --from-file=AWS_SECRET_ACCESS_KEY=keys/rustfs-secret
url() { printf 'postgresql://%s_user:%s@%s?%s' "$1" "$(cat "keys/${1/_/-}")" "$DB" "$2"; }
secret ate-system substrate-postgres-owner --from-file=ownerConnectionString=<(url substrate_owner sslmode=require)
secret ate-system substrate-postgres-readwrite --from-file=readWriteConnectionString=<(url substrate_readwrite sslmode=require)
kubectl apply -k "$N/install/substrate-podcert"; out $POD deploy
kubectl apply -k "$N/install/substrate-atelet"; out ate-system ds/atelet
kubectl apply -k "$N/install/substrate"; out ate-system deploy

say 'kagent 1.1.1'
TLS='sslmode=verify-full&sslrootcert=/run/postgres-ca/ca.crt'
kubectl apply --server-side -k "$N/install/kagent-crds"
kubectl -n db get secret agentdb-ca -o jsonpath='{.data.ca\.crt}' | base64 -d > db-ca.crt
secret kagent kagent-postgres-ca --from-file=ca.crt=db-ca.crt
secret kagent kagent-postgres-owner --from-file=ownerConnectionString=<(url kagent_owner "$TLS")
secret kagent kagent-postgres-readwrite --from-file=readWriteConnectionString=<(url kagent_readwrite "$TLS")
kubectl apply -k "$N/install/kagent"; out kagent deploy

say 'the name of your model server'
kubectl apply -f "$N/models/namespace.yaml"
sed "s/OLLAMA_ADDRESS/$OLLAMA/" "$N/models/ollama.yaml" | kubectl apply -f -

say 'the last ones out'
for what in statefulset/loki statefulset/prometheus statefulset/tempo statefulset/pyroscope statefulset/grafana; do
  out observability "$what"; done
out teashop deploy
say 'ready'
