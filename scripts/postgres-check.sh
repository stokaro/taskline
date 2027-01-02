#!/usr/bin/env bash
# A private cluster, authenticated by Unix peer identity with no TCP
# listener. The lock and recovery cases use a real server and CLI.
set -euo pipefail
umask 077
root=$(mktemp -d /tmp/tlpg.XXXXXXXX)
export PGHOST="$root" PGPORT=5443 PGUSER
PGUSER=$(id -un)
server="$root/server"
cli="$root/cli"
app="$root/owner"
export TASKLINE_RUNTIME_DIR="$app/run" TASKLINE_DATA_DIR="$app/workspace"
pid=
finish() {
	if [[ -n $pid ]]; then
		kill "$pid" 2>/dev/null || true
		wait "$pid" || true
	fi
	pg_ctl -D "$root/cluster" -m fast -w stop || true
	rm -rf -- "$root"
}
trap finish EXIT
initdb --no-locale -E UTF8 --auth-local=peer --auth-host=reject -U "$PGUSER" -D "$root/cluster" >/dev/null
pg_ctl -D "$root/cluster" -o "-h '' -p $PGPORT -k $root" -l "$root/server.log" -w start
psql postgres -Atc 'SHOW server_version'
pg_dump --version
pg_restore --version

go test -count=1 -parallel=2 -run '^TestPostgres' ./internal/storage/sqlite -pg-socket "$root" -pg-user "$PGUSER"
go build -o "$server" ./cmd/taskline/server
go build -o "$cli" ./cmd/taskline
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 -subj '/CN=127.0.0.1' \
	-addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/key" -out "$root/cert"
port=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
serve=(serve -data "$app" -listen "127.0.0.1:$port" -origin "https://127.0.0.1:$port" -cert "$root/cert" -key "$root/key")
start() {
	"$server" "${serve[@]}" >"$root/authority.log" 2>&1 &
	pid=$!
	for _ in {1..100}; do
		if "$server" health -data "$app" 2>/dev/null; then return; fi
		kill -0 "$pid"
		sleep .15
	done
	return 1
}
stop() {
	kill "$pid"
	wait "$pid"
	pid=
}
convert() {
	local step=$1
	shift
	"$server" convert "$step" -data "$app" "$@"
}
refuse() {
	if "$@" >"$root/refusal.log" 2>&1; then
		echo "unexpected success of a fenced operation" >&2
		exit 1
	elif [[ $? != 1 ]]; then
		echo "expected a normal refusal" >&2
		exit 1
	fi
}
configure() {
	printf '{"host":"%s","port":5443,"database":"%s","user":"%s"}' "$root" "$1" "$PGUSER" >"$root/database"
}
prepare() {
	convert prepare -postgres-config "$root/database"
}
"$server" init -data "$app" >"$root/owner-token"
start
"$cli" task add 'Before cutover Договор'
refuse convert status
stop
configure absent
refuse prepare
convert status | grep -q '"phase":"sqlite"'
createdb rejected
configure rejected
chmod 0644 "$root/database"
refuse prepare
chmod 0600 "$root/database"
prepare
refuse timeout 15 "$server" "${serve[@]}"
psql rejected -v ON_ERROR_STOP=1 -c 'DELETE FROM taskline.search_terms'
refuse convert activate
psql rejected -v ON_ERROR_STOP=1 -c 'SET search_path=taskline; UPDATE tasks SET title=title'
psql rejected -v ON_ERROR_STOP=1 -c 'DROP INDEX taskline.command_receipts_key'
refuse convert activate
convert abort
createdb modified
configure modified
prepare
psql modified -v ON_ERROR_STOP=1 -c "UPDATE taskline.tasks SET title='different'"
refuse convert activate
convert abort
start
"$cli" task list | grep 'Before cutover'
stop

createdb primary_store
configure primary_store
prepare
convert activate
convert activate
refuse convert abort
refuse convert prepare -postgres-config "$root/database"
start
"$cli" task list | grep 'Before cutover'
"$cli" task add 'After cutover Октябрь'
psql primary_store -Atc 'SELECT title FROM taskline.tasks' | grep 'After cutover'
"$server" backup -data "$app" -out "$root/verified.sqlite" >"$root/backup-report"
stop
refuse "$server" restore -data "$app" -in "$root/verified.sqlite"
pg_dump -Fc -f "$root/database.dump" primary_store
createdb recovery
pg_restore --exit-on-error --no-owner --no-acl --single-transaction -d recovery "$root/database.dump"
configure absent
refuse timeout 15 "$server" "${serve[@]}"
createdb incomplete
pg_restore --exit-on-error --no-owner --no-acl --single-transaction -d incomplete "$root/database.dump"
psql incomplete -v ON_ERROR_STOP=1 -c 'ALTER TABLE taskline.tasks DISABLE TRIGGER index_task'
configure incomplete
refuse timeout 15 "$server" "${serve[@]}"
configure recovery
start
"$cli" task list | grep 'After cutover'
stop
convert sqlite
convert status | grep -q '"phase":"sqlite"'
start
"$cli" task list | grep 'After cutover'
"$cli" task list | grep 'Before cutover'
stop
echo 'PostgreSQL conversion, fencing and recovery passed'
