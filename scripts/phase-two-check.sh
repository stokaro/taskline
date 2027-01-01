#!/usr/bin/env bash
# Run from the repository root. Supply a clean, pinned 0.3.0 source
# checkout. All application data and authorities in this test are synthetic.
set -euo pipefail
umask 077
previous=${1:?supply the previous source checkout}
test "$(git -C "$previous" rev-parse HEAD)" = fc5def54a11da533b02d7797a89e160093ade0d0
test -z "$(git -C "$previous" status --porcelain)"
tmp=$(mktemp -d /tmp/tlr.XXXXXXXX)
old="$tmp/old"
cli="$tmp/current"
server="$tmp/server"
worker="$tmp/agent"
app="$tmp/install"
local_data="$tmp/desktop"
host="$tmp/worker"
export TASKLINE_RUNTIME_DIR="$app/run" TASKLINE_DATA_DIR="$local_data"
pid=
agent_pid=
cleanup() {
	if [[ -n $agent_pid ]]; then
		kill "$agent_pid" 2>/dev/null || true
		wait "$agent_pid" || true
	fi
	if [[ -n $pid ]]; then
		kill "$pid" 2>/dev/null || true
		wait "$pid" || true
	fi
	rm -rf -- "$tmp"
}
trap cleanup EXIT
mkdir -p "$TASKLINE_RUNTIME_DIR"
go build -C "$previous" -o "$old" ./cmd/taskline
go build -o "$cli" ./cmd/taskline
go build -o "$server" ./cmd/taskline/server
go build -o "$worker" ./cmd/taskline/agent

stop() {
	kill "$pid"
	wait "$pid"
	pid=
}
desktop() {
	"$1" core serve-local >"$tmp/local.log" 2>&1 &
	pid=$!
	for _ in {1..150}; do
		if "$1" task list --json >/dev/null 2>&1; then return; fi
		kill -0 "$pid"
		sleep .1
	done
	return 1
}
verify_task() {
	"$1" task list --json | jq -e --arg id "$task" '.tasks | length == 1 and .[0].id==$id and .[0].title=="Confirm maintenance window"' >/dev/null
}
desktop "$old"
"$old" task add 'Confirm maintenance window' --details 'Synthetic on-call rota' --due 2028-05-04 --tz Europe/Paris >/dev/null
task=$("$old" task list --json | jq -er '.tasks[0].id')
"$old" store backup "$tmp/old.sqlite" --json | jq -e '.schema_version==46'
"$old" store export "$tmp/old.json" --json >/dev/null
stop
desktop "$cli"
verify_task "$cli"
verify_task "$old"
"$cli" store export "$tmp/new.json" --json >/dev/null
for export_file in "$tmp/old.json" "$tmp/new.json"; do
	jq -e '.manifest.schema_version==46 and .manifest.tables.tasks.rows==1' "$export_file" >/dev/null
done
test "$(jq -er .manifest.tables.tasks.sha256 "$tmp/old.json")" = "$(jq -er .manifest.tables.tasks.sha256 "$tmp/new.json")"
stop
echo 'Previous release, current standalone helper and old client agree'

openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 -subj '/CN=127.0.0.1' \
	-addext 'subjectAltName=IP:127.0.0.1' -keyout "$tmp/key" -out "$tmp/cert"
read -r port worker_port < <(
	python3 - <<'PY'
import socket
with socket.socket() as a, socket.socket() as b:
    for s in (a, b):
        s.bind(("127.0.0.1", 0))
    print(a.getsockname()[1], b.getsockname()[1])
PY
)
origin="https://127.0.0.1:$port"
address="127.0.0.1:$worker_port"
args=(-data "$app" -listen "127.0.0.1:$port" -origin "$origin" -cert "$tmp/cert" -key "$tmp/key" -agent-listen "$address")
start() {
	"$server" serve "${args[@]}" >>"$tmp/server.log" 2>&1 &
	pid=$!
	for _ in {1..150}; do
		if "$server" health -data "$app" 2>/dev/null; then return; fi
		kill -0 "$pid"
		sleep .1
	done
	return 1
}
refuse() {
	if timeout 20 "$@" >"$tmp/refusal.log" 2>&1; then
		echo 'unexpected success' >&2
		exit 1
	elif [[ $? != 1 ]]; then
		echo 'expected an explicit refusal' >&2
		exit 1
	fi
}
transfer() { "$server" transfer "$@"; }
"$server" init -data "$app" >"$tmp/owner"
desktop_key=$(transfer identity -local "$local_data" | jq -er .key)
server_key=$(transfer identity -data "$app" | jq -er .key)
transfer offer -data "$app" -peer "$desktop_key" >"$tmp/offer"
transfer freeze -local "$local_data" -peer "$server_key" -in "$tmp/offer" >"$tmp/frozen"
snapshot="$local_data/snapshot-$(jq -er .plan.id "$tmp/frozen").sqlite"
head -c 100 "$snapshot" >"$tmp/truncated"
refuse "$server" transfer prepare -data "$app" -in "$tmp/frozen" -snapshot "$tmp/truncated"
transfer prepare -data "$app" -in "$tmp/frozen" -snapshot "$snapshot" >"$tmp/prepared"
transfer surrender -local "$local_data" -in "$tmp/prepared" >"$tmp/surrendered"
refuse "$old" core serve-local
transfer activate -data "$app" -in "$tmp/surrendered" >"$tmp/active"
export TASKLINE_DATA_DIR="$app/workspace"
start
verify_task "$cli"
printf 'Authorization: Bearer %s\n' "$(cat "$tmp/owner")" >"$tmp/header"
request() { curl --cacert "$tmp/cert" --fail --silent --show-error --max-time 10 -H "@$tmp/header" "$@"; }
request "$origin/api/v1/hello" >"$tmp/hello"
ws=$(jq -er '.core.workspaces[0].id' "$tmp/hello")
store=$(jq -er '.core.store.store_id' "$tmp/hello")
jq -e --arg store "$store" '.manifest.store_id==$store' "$tmp/old.json"
request -H 'Content-Type: application/json' --data '{"method":"tasks.list","params":{"workspace_id":"'"$ws"'"}}' \
	"$origin/api/v1/command" | jq -e --arg id "$task" '.result.tasks[0].id==$id'
"$server" backup -data "$app" -out "$tmp/upgrade.sqlite" >"$tmp/backup"
jq -e '.schema_version==46' "$tmp/backup"
"$cli" task add 'Created after the backup' >/dev/null
verify_two() {
	"$cli" task list --json | jq -e --arg id "$task" \
		'.tasks | length==2 and any(.[]; .id==$id) and any(.[]; .title=="Created after the backup")'
}
verify_two
stop
refuse "$server" restore -data "$app" -in "$tmp/truncated"
start
verify_two
"$server" support -data "$app" | jq -e '.history.restore.failed'
stop
"$server" restore -data "$app" -in "$tmp/upgrade.sqlite" >"$tmp/restored"
jq -e --arg store "$store" '.store_id==$store and .schema_version==46 and any(.tables[]; .name=="tasks" and .rows==1)' "$tmp/restored"
start
verify_task "$cli"
request "$origin/api/v1/hello" | jq -e --arg store "$store" --arg ws "$ws" \
	'.core.store.store_id==$store and .core.store.schema_version==46 and .core.workspaces[0].id==$ws'
echo 'Verified transfer, refusal of damaged input, HTTPS read and offline recovery'

admin() { "$server" agents "$1" -data "$app" "${@:2}"; }
enroll() { "$worker" enroll -data "$host" -address "$address" "$@"; }
connect() {
	"$worker" serve -data "$host" -ca "$tmp/cert" >>"$tmp/worker.log" 2>&1 &
	agent_pid=$!
	for _ in {1..150}; do
		if admin status -id "$agent" | jq -e '.agents[0].state=="connected"' >/dev/null; then return; fi
		kill -0 "$agent_pid"
		sleep .1
	done
	return 1
}
revoked() {
	for _ in {1..150}; do
		if ! kill -0 "$agent_pid" 2>/dev/null; then
			if wait "$agent_pid"; then return 1; elif [[ $? != 1 ]]; then return 1; fi
			agent_pid=
			return
		fi
		sleep .1
	done
	return 1
}
grant='{"connection_id":"00000000-0000-4000-8000-000000000002","profile_id":"00000000-0000-4000-8000-000000000003","capability":"delta","resource":"team/alpha"}'
admin create -name Travel -grant "$grant" | enroll
agent=$(admin list | jq -er '.agents[0].id')
connect
admin reset -id "$agent" -revision 1 >"$tmp/rotation"
revoked
refuse "$worker" serve -data "$host" -ca "$tmp/cert"
enroll -replace <"$tmp/rotation"
connect
"$server" support -data "$app" -out "$tmp/support.json" >"$tmp/preview"
cmp "$tmp/support.json" "$tmp/preview"
jq -e '.agents[0] | .state=="connected" and .token_version==2 and has("last_seen")' "$tmp/preview"
jq -e '.history.backup.last_success and .history.restore.last_success' "$tmp/preview"
admin disable -id "$agent" -revision 2 | jq -e '.agents[0].state=="disabled"'
revoked
admin enable -id "$agent" -revision 3 | jq -e '.agents[0].enabled'
connect
admin delete -id "$agent" -revision 4 | jq -e '.agents[0].deleted'
revoked
stop
if grep -Eq 'tla_|Travel|team/alpha|maintenance window' "$tmp/preview" "$tmp/worker.log" "$tmp/server.log"; then
	echo 'unexpected sensitive diagnostic' >&2
	exit 1
fi
echo 'Verified TLS gRPC, rotation, stale reconnect, disable, re-enable, delete and support preview'

export TASKLINE_DATA_DIR="$tmp/new-local"
desktop "$cli"
"$cli" task add 'Review the recovery checklist' >/dev/null
"$cli" task list --json | jq -e '.tasks[0].title=="Review the recovery checklist"'
stop
echo 'Verified independent desktop after server shutdown'

# Recreate the stores and network for each pass. Require the exact test
# names to have passed, so a rename or an accidental skip fails this gate.
unset TASKLINE_DATA_DIR TASKLINE_RUNTIME_DIR
repeat=10
cases=(TestOfflineReceiptReplay TestOfflineRevocation TestOfflineMarkSeen
	TestAgentConcurrentRotation TestStreamNetworkLoss TestAgentLostReceipts
	TestRemoteWorkerCorporateReadToGeneralKey TestRemoteWorkerRejectsOutdatedAndIncompletePages)
pattern=$(
	IFS='|'
	echo "${cases[*]}"
)
if ! go test -count="$repeat" -json -run "^($pattern)$" \
	./internal/core/server ./internal/agents ./internal/transport/agentstream ./internal/agentjobs ./internal/storage/sqlite >"$tmp/results"; then
	jq -r 'select(.Action=="fail") | [.Package,.Test] | @tsv' "$tmp/results" >&2
	exit 1
fi
for name in "${cases[@]}"; do
	jq -se --arg name "$name" --argjson count "$repeat" \
		'[.[] | select(.Action=="pass" and .Test==$name)] | length==$count' "$tmp/results" >/dev/null
	printf '%s passed %d times\n' "$name" "$repeat"
done
