# Field Guide 13's helpers: small shell functions that shorten what you type. Load them with
#
#   . $N/helpers.sh
#
# in every new terminal, after KUBECONFIG, PATH and N are set. Each page shows a helper the first time
# it uses one. Field Guide 12's helpers come along (order, fault, pq, lq, tq and the rest).
. "$(dirname "${BASH_SOURCE[0]:-$0}")/../observability/helpers.sh"

# night VERB...: run the night shift's own program in the board's Pod: look, case NAMESPACE DEPLOYMENT
night() { kubectl -n night-shift exec deploy/board -- /night-shift "$@"; }

# look: what the board would see now. A Pod of its own, as the board, gone when it has answered.
look() { kubectl -n night-shift run "look-$RANDOM" --rm -i -q --restart=Never --image=x \
    --overrides="$(cat "$N/look/as-board.json")" 2> /dev/null; }

# board, hands TOOL [NAME=VALUE]...: play the agent. The same without a tool lists what there is.
board() { kubectl -n night-shift exec deploy/board -- /night-shift call "$@"; }
hands() { kubectl -n night-shift exec deploy/hands -- /night-shift call "$@"; }

# tidy: a refusal without its preamble, in lines that fit
tidy() { sed 's/^.*denied request: /REFUSED: /' | fold -s -w 105; }

# try DEPLOYMENT PATCH: would the cluster take this patch from the hands? A dry run, so nothing changes.
try() { kubectl -n teashop patch deploy "$1" --patch-file "$N/fence/tries/$2.yaml" --dry-run=server \
    --as=system:serviceaccount:night-shift:hands 2>&1 | tidy; }

# items: the list a person reads in the morning
items() { kubectl -n night-shift get workitems "$@"; }

# said ITEM: what the agent wrote on it
said() { kubectl -n night-shift get workitem "$1" -o jsonpath='{.status.report}{"\n"}' | fold -s -w 100; }

# until_phase ITEM PHASE...: wait until the item is in one of these phases, at most seven minutes
until_phase() { local item=$1 i now=; shift
  for i in $(seq 140); do
    now=$(kubectl -n night-shift get workitem "$item" -o jsonpath='{.status.phase}' 2>/dev/null)
    case " $* " in *" $now "*) echo "$item is $now"; return;; esac; sleep 3
  done; echo "$item is still $now"; return 1; }

# spent: the agent run about the newest item, in Tempo: its tools in order, its model calls, its tokens
spent() { local t from; from=$(kubectl -n night-shift get wi -o json | python3 -c '
import calendar, json, sys, time
print(max(calendar.timegm(time.strptime(i["metadata"]["creationTimestamp"], "%Y-%m-%dT%H:%M:%SZ")) for i in json.load(sys.stdin)["items"]))')
  until t=$(grafana tempo api/search -G --data-urlencode 'q={ resource.service.name = "night-shift" && name =~ ".*SendMessage" } with (most_recent=true)' \
      -d "start=$from" -d "end=$(date +%s)" | python3 -c '
import json, sys
found = [t for t in json.load(sys.stdin).get("traces", []) if int(t["startTimeUnixNano"]) / 1e9 >= float(sys.argv[1])]
print(max(found, key=lambda t: int(t["startTimeUnixNano"]))["traceID"])' "$from" 2> /dev/null); do sleep 3; done
  grafana tempo "api/v2/traces/$t" | python3 -c '
import json, sys
spans = [s for r in json.load(sys.stdin)["trace"]["resourceSpans"] for y in r["scopeSpans"] for s in y["spans"]]
val = lambda s, k: next((v for a in s.get("attributes", []) if a["key"] == k for v in a["value"].values()), 0)
spans.sort(key=lambda s: int(s["startTimeUnixNano"]))
ask = [s for s in spans if s["name"].startswith("generate_content")]
print("tools:", ", ".join(s["name"].split()[-1] + ("" if "message" not in s.get("status", {}) else " (failed)")
                          for s in spans if s["name"].startswith("execute_tool")))
print(len(ask), "model calls,", sum(int(val(s, "gen_ai.usage.input_tokens")) for s in ask), "tokens read,",
      sum(int(val(s, "gen_ai.usage.output_tokens")) for s in ask), "written")'; }

# patrol: one patrol by hand. A Job from the CronJob wakes the board; then its own lines about it.
patrol() { local n=patrol-$(date +%s) since; since=$(date -u +%FT%TZ)
  kubectl -n night-shift create job "$n" --from=cronjob/patrol > /dev/null || return
  for _ in $(seq 150); do
    kubectl -n night-shift logs deploy/board --since-time="$since" | grep -q -E 'patrol (done|failed)' && break; sleep 2
  done
  kubectl -n night-shift logs deploy/board --since-time="$since" | sed 's|^[0-9/]* ||; s| INFO | |' | fold -s -w 105
  kubectl -n night-shift delete job "$n" > /dev/null; }

# broke NAME: break the shop the way breaks/NAME.sh says. mend: the shop as it was, and an empty board.
broke() { bash "$N/breaks/$1.sh"; }
mend() { bash "$N/breaks/mend.sh"; }

# calm: wait until front's orders are fast again and no alert is firing or about to, then clear the list: an alert
# that was still on when the shop was mended may have filed one more item
calm() { local q='job:http_server_request_duration_seconds:slow_ratio1m{job="teashop/front"} < 0.05'
  until pq "$q unless on() ALERTS{alertname!=\"Watchdog\"}" | grep -q front; do sleep 5; done
  kubectl -n night-shift delete workitems --all > /dev/null 2>&1 || true; echo "the shop is calm"; }

# viewer: a Grafana login that can only look, for the board. The token goes into a Secret, not on the screen.
viewer() { local api="http://$DOOR/api/serviceaccounts" id
  g() { curl -sf -m 30 -u "$TEA" -H 'Host: grafana.localhost' -H 'Content-Type: application/json' "$@"; }
  field() { python3 -c 'import json, sys; print(json.load(sys.stdin)[sys.argv[1]], end="")' "$1"; }
  id=$(g "$api" -d '{"name": "night-shift", "role": "Viewer"}' | field id) && [ -n "$id" ] || return
  g "$api/$id/tokens" -d '{"name": "board"}' | field key |
    kubectl -n night-shift create secret generic grafana-viewer --from-file=token=/dev/stdin; }
