# Field Guide 11's helpers for chapters 3 to 14: small shell functions that shorten what you type.
# Chapter 1 makes the first six by hand (sql, secretkeys, ate, conds, call, said). Load the rest with
#
#   . $K/helpers.sh
#
# in every new terminal, after KUBECONFIG, PATH and K are set. Each page shows a helper the first
# time it uses one. Nothing here holds a key, a token or an address of yours.

WORK=${WORK:-$PWD}
# the kagent controller's door for A2A calls: your port-forward from chapter 7
GW=http://127.0.0.1:${KPORT:-8083}

# now, since T: a time to remember, and the seconds since it (chapters 3, 6 and 12 time things)
now() { date +%s.%N; }
since() { python3 -c "import sys; print(f'{float(sys.argv[2]) - float(sys.argv[1]):.1f}')" "$1" "$(now)"; }

# --- chapter 3 ---------------------------------------------------------------------------------
# store_objects: the snapshot objects in the lab's object store, a count and a size, never a name
store_objects() {
  kubectl -n ate-system exec deploy/rustfs -- sh -c '
    n=$(find /data/ate-snapshots -name xl.meta | wc -l)
    b=$(du -sb /data/ate-snapshots | cut -f1)
    echo "$n objects, $b bytes"'
}

# --- chapter 8 ---------------------------------------------------------------------------------
# new_session AGENT [USER]: make a session and print only its id
new_session() {
  kagent agent session create --agent "$1" ${2:+--user-id "$2"} -o json \
    | python3 -c 'import json,sys; print(json.load(sys.stdin)["session"]["id"])'
}
# end_session ID: delete a session. The delete is refused until the turn has settled, so ask again
# until the session is not found
end_session() {
  local out
  while :; do
    out=$(kagent agent session delete "$1" 2>&1) || true
    case $out in *NotFound*) break ;; esac
    sleep 2
  done
}
# agent_rev NAME desired|latest: the desired or the latest successful revision of an Agent in kagent
agent_rev() {
  local f=desiredRevision
  [ "$2" = latest ] && f=latestSuccessfulRevision
  kubectl -n kagent get agent "$1" -o jsonpath="{.status.$f}"; echo
}
# rev_wait NAME: wait until the newest revision of an Agent is the one that is ready
rev_wait() {
  local want; want=$(agent_rev "$1" desired)
  kubectl -n kagent wait agent/"$1" --timeout=5m \
    --for=jsonpath="{.status.latestSuccessfulRevision}=$want"
}
# tasks_usage AGENT CONTEXT: each task of one session, its state and its input and output tokens
tasks_usage() {
  local body="{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ListTasks\",\"params\":{\"contextId\":\"$2\"}}"
  curl -s "$GW/agents/kagent/$1" -H 'A2A-Version: 1.0' -H 'Content-Type: application/json' \
    -d "$body" | python3 -c '
import json, sys
for t in json.load(sys.stdin)["result"]["tasks"]:
    u = t["metadata"]["https://kagent.dev/extensions/usage/v1"]
    print(t["status"]["state"], "input tokens", u["inputTokens"], "output tokens", u["outputTokens"])'
}
# tool_results AGENT CONTEXT: each tool call of a session, with the tool's name and what it answered
tool_results() {
  local p="\"contextId\":\"$2\",\"includeArtifacts\":true"
  local body="{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ListTasks\",\"params\":{$p}}"
  curl -s "$GW/agents/kagent/$1" -H 'A2A-Version: 1.0' -H 'Content-Type: application/json' \
    -d "$body" | python3 -c '
import json, sys
for t in json.load(sys.stdin)["result"]["tasks"]:
    for a in t.get("artifacts", []):
        for p in a["parts"]:
            if p.get("metadata", {}).get("kagent.dev/a2a/part-type") == "function_response":
                r = p["data"]["response"]
                print(p["data"]["name"], json.dumps(r["output"] if "output" in r else r))'
}
# drop_sessions NAMES: delete every session of the Agents named by NAMES (a regex: a|b|c)
drop_sessions() {
  local id
  for id in $(kagent agent session list \
      | awk -F'|' -v n="$1" '$3 ~ ("kagent/(" n ")[ ]*$") {print $2}'); do
    kagent agent session delete --force "$id" >/dev/null
  done
}
# drop_templates NAMES: delete the actor templates of the Agents named by NAMES (the same regex).
# The server may remove one itself while the list is read, so a miss is fine
drop_templates() {
  local t
  for t in $(kubectl ate get actor-templates -a kagent 2>/dev/null \
      | awk -v n="$1" '$2 ~ ("^(" n ")-") {print $2}'); do
    kubectl ate delete actor-template "$t" -a kagent >/dev/null 2>&1 || true
  done
}

# --- chapter 9 ---------------------------------------------------------------------------------
# a2a AGENT BODY: one JSON-RPC call to an agent's A2A endpoint, with the approval extension on
a2a() {
  curl -s "$GW/agents/kagent/$1" -H 'A2A-Version: 1.0' \
    -H 'A2A-Extensions: https://kagent.dev/extensions/hitl/v1' \
    -H 'Content-Type: application/json' -d "$2"
}
# task_of FILE: the task's id, its state, and each call waiting for a person (id, name, arguments)
task_of() {
  python3 -c 'import json, sys
t = json.load(open(sys.argv[1]))["result"]["task"]
print(t["id"]); print(t["status"]["state"])
meta = (t["status"].get("message") or {}).get("metadata") or {}
for c in meta.get("https://kagent.dev/extensions/hitl/v1", {}).get("tools", []):
    print(c["id"], c["name"], json.dumps(c["args"]))' "$1"
}
# answer_of FILE: the task's state and its answer text
answer_of() {
  python3 -c 'import json, sys
t = json.load(open(sys.argv[1]))["result"]["task"]
print(t["status"]["state"])
for a in t.get("artifacts", []):
    for p in a.get("parts", []):
        if "text" in p: print(p["text"])' "$1"
}
# tool_names SERVER: the tools a RemoteMCPServer discovered, one name a line
tool_names() {
  kubectl -n kagent get remotemcpserver "$1" \
    -o jsonpath='{range .status.discoveredTools[*]}{.name}{"\n"}{end}'
}
# rmcp_status NAME: the message of a RemoteMCPServer's Accepted condition
rmcp_status() {
  kubectl -n kagent get remotemcpserver "$1" \
    -o jsonpath='{.status.conditions[?(@.type=="Accepted")].message}'
  echo
}
# set_timeout SECONDS: the timeout of one tool call on lab-tools (the default is 30s)
set_timeout() {
  kubectl -n kagent patch remotemcpserver lab-tools --type merge \
    -p "{\"spec\":{\"timeout\":\"$1\"}}"
}
# not_offered RULE: the last line lab-model logged for a call its rule named but the request did
# not offer
not_offered() {
  kubectl -n models logs deploy/lab-model --tail=400 | grep -o "$1 (tool not offered)" | tail -n 1
}

# --- chapter 10 --------------------------------------------------------------------------------
# actor_log SESSION_ID: the tool calls a session's actor wrote to the worker logs. A worker logs
# one JSON line an event, and each line names its actor (session-<id> for a session)
actor_log() {
  local p
  for p in $(kubectl -n kagent get pods -l ate.dev/worker-pool=kagent-default -o name); do
    kubectl -n kagent logs "$p" --since=30m 2>/dev/null | grep "session-$1" || true
  done | python3 -c '
import json, sys
for line in sys.stdin:
    try:
        d = json.loads(line)
    except ValueError:
        continue
    if "tool" in d and d.get("msg", "").startswith("tool execution"):
        print(d["time"][11:19], d["msg"], d["tool"])
' | sort
}
# model_rules RULE_PREFIX: the scripted model's own log for one rule: the rule that answered, its
# step, its finish
model_rules() {
  kubectl -n models logs deploy/lab-model --tail=400 2>/dev/null | python3 -c '
import json, sys
prefix = sys.argv[1]
for line in sys.stdin:
    try:
        d = json.loads(line)
    except ValueError:
        continue
    if str(d.get("rule", "")).startswith(prefix):
        print("rule", d["rule"], "step", d["step"], "finish", d["finish"])
' "$1"
}

# --- chapter 11 --------------------------------------------------------------------------------
# follow_turn SESSION_ID RULE_PREFIX: one turn, in three of the places it leaves lines. The
# controller logs a call by its method, not by session: its lines are the last calls it served
follow_turn() {
  echo "controller:"
  kubectl -n kagent logs deploy/kagent-controller --since=5m 2>/dev/null | python3 -c '
import json, sys
for line in sys.stdin:
    try:
        d = json.loads(line)
    except ValueError:
        continue
    if d.get("msg") == "rpc completed" and "TaskStoreService" not in d.get("grpc_method", ""):
        m = d["grpc_method"].rsplit("/", 1)[1]
        print(d["time"][11:19], m, d["grpc_code"], str(d["duration_ms"]) + " ms")
' | tail -n 3
  echo "worker:"
  actor_log "$1"
  echo "model:"
  model_rules "$2" | tail -n 1
}
# db_counts: the rows written and updated in each table of kagent's schema, since the stats began
db_counts() {
  sql "select relname, n_tup_ins, n_tup_upd from pg_stat_user_tables
       where schemaname = 'kagent' order by relname"
}
# db_delta BEFORE AFTER: what one turn wrote, from two files db_counts printed, one row a table
db_delta() {
  python3 - "$1" "$2" <<'PY'
import sys
def load(path):
    rows = {}
    for line in open(path):
        name, ins, upd = line.rstrip("\n").split("|")
        rows[name] = (int(ins), int(upd))
    return rows
before, after = load(sys.argv[1]), load(sys.argv[2])
for name in sorted(after):
    b = before.get(name, (0, 0))
    a = after[name]
    if a != b:
        print(f"{name} rows written {a[0] - b[0]}, updates {a[1] - b[1]}")
PY
}
# db_updates BEFORE AFTER: the updates one turn made, in all of kagent's tables
db_updates() {
  db_delta "$1" "$2" | python3 -c 'import re, sys
print(sum(int(m) for m in re.findall(r"updates (\d+)", sys.stdin.read())))'
}
# model_key_length RULE_PREFIX: the key length the model server logged for the last request of a rule
model_key_length() {
  kubectl -n models logs deploy/lab-model --tail=400 2>/dev/null | python3 -c '
import json, re, sys
found = None
for line in sys.stdin:
    try:
        d = json.loads(line)
    except ValueError:
        continue
    if str(d.get("rule", "")).startswith(sys.argv[1]):
        m = re.match(r"Bearer <(\d+) chars>", d.get("headers", {}).get("Authorization", ""))
        if m:
            found = int(m.group(1))
print(found if found is not None else "none")
' "$1"
}
# list_tasks AGENT CONTEXT_ID: the first task of a session over A2A: its id, its state, and whether
# its usage is on it. The door is $A2A, which the chapter sets
list_tasks() {
  curl -s "$A2A/agents/kagent/$1" -H 'A2A-Version: 1.0' -H 'Content-Type: application/json' \
    -d "{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"ListTasks\",\"params\":{\"contextId\":\"$2\"}}" \
    | python3 -c 'import json,sys; t=json.load(sys.stdin)["result"]["tasks"][0]
u=t["metadata"].get("https://kagent.dev/extensions/usage/v1", {})
print(t["id"]); print(t["status"]["state"])
print("usage", bool(u.get("inputTokens")), bool(u.get("outputTokens")))'
}
# cancel_task AGENT TASK_ID: CancelTask over A2A, and the state the task ends in
cancel_task() {
  curl -s "$A2A/agents/kagent/$1" -H 'A2A-Version: 1.0' -H 'Content-Type: application/json' \
    -d "{\"jsonrpc\":\"2.0\",\"id\":4,\"method\":\"CancelTask\",\"params\":{\"id\":\"$2\"}}" \
    | python3 -c 'import json,sys; print(json.load(sys.stdin)["result"]["status"]["state"])'
}
# hold_turn N: one turn that holds a worker for about 80 seconds, its outcome in hold-N.out
hold_turn() {
  local S; S=$(new_session reader)
  kagent agent invoke --session "$S" --task "hold the worker $1" > "$WORK/hold-$1.out" 2>&1
  echo "rc=$?" >> "$WORK/hold-$1.out"
}
