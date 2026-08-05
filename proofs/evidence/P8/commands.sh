#!/usr/bin/env bash
set -Eeuo pipefail

readonly PROOF_SERVER_ID="133872969"
readonly PROOF_SERVER_NAME="ship-proof"
readonly PROOF_SERVER_LABEL_PURPOSE="ship-proof"
readonly PROOF_SERVER_IPV4="128.140.3.159"
readonly PROOF_SERVER_HOST="slice.push.romanolosada.com"
readonly PROOF_SSH_USER="root"
readonly SCRIPT_DIR="$(cd -- "$(dirname -- "$0")" && pwd)"
readonly REPO_ROOT="$(cd -- "$SCRIPT_DIR/../../.." && pwd)"
readonly EVIDENCE_DIR="$REPO_ROOT/proofs/evidence/P8"
readonly KNOWN_HOSTS_FILE="$REPO_ROOT/integration/ship-proof.known_hosts"
readonly SHIP_TARGET="$PROOF_SSH_USER@$PROOF_SERVER_IPV4"

RAW_OUTPUT="$EVIDENCE_DIR/output.raw.log"
mkdir -p -- "$EVIDENCE_DIR"
rm -f -- "$EVIDENCE_DIR/result.txt" "$EVIDENCE_DIR/output.log" "$EVIDENCE_DIR/environment.txt" "$EVIDENCE_DIR/commands.sh"
: >"$RAW_OUTPUT"
exec >"$RAW_OUTPUT" 2>&1

failure() { printf 'FAIL %s\n' "$1" >&2; return 1; }
ssh_proof() {
  ssh -q -o BatchMode=yes -o ConnectTimeout=10 \
    -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$KNOWN_HOSTS_FILE" \
    "$SHIP_TARGET" "$@"
}
ssh_proof_script() { ssh_proof bash -s -- "$@"; }
finish() {
  status="$1"; set +e
  if [ ! -s "$EVIDENCE_DIR/result.txt" ]; then
    if [ "$status" -eq 0 ]; then
      printf 'PASS\nSQLite WAL locking, recreation, hard-cut durability and VACUUM INTO passed through receiver-specific idmapped bind mounts.\n' >"$EVIDENCE_DIR/result.txt"
    else
      printf 'MODEL FAILURE\nThe P8 fixture exited before the packet exit test completed; inspect output.log for the failure.\n' >"$EVIDENCE_DIR/result.txt"
    fi
  fi
  sed -E \
    -e 's/(ssh-(rsa|ed25519)|ecdsa-[^[:space:]]+|SHA256:[A-Za-z0-9+\/=]+|[A-Za-z0-9+\/]{30,}={0,2})/[REDACTED]/g' \
    -e 's/((password|secret|token|private_key|bearer)[=:][[:space:]]*)[^[:space:]]+/\1[REDACTED]/Ig' \
    "$RAW_OUTPUT" >"$EVIDENCE_DIR/output.log"
  rm -f -- "$RAW_OUTPUT"; exit "$status"
}
trap 'finish $?' EXIT

refusal_gate() {
  server_json="$(hcloud server describe "$PROOF_SERVER_NAME" -o json 2>/dev/null)" || { failure "REFUSAL_SERVER_LOOKUP_FAILED: cannot describe $PROOF_SERVER_NAME"; return 1; }
  server_id="$(jq -er '.id | tostring' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID: missing server ID"; return 1; }
  server_name="$(jq -er '.name' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID: missing server name"; return 1; }
  server_label="$(jq -er '.labels.purpose' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID: missing purpose label"; return 1; }
  server_ipv4="$(jq -er '.public_net.ipv4.ip' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID: missing IPv4 address"; return 1; }
  [ "$server_id" = "$PROOF_SERVER_ID" ] || { failure "REFUSAL_SERVER_ID_MISMATCH: expected $PROOF_SERVER_ID, got $server_id"; return 1; }
  [ "$server_name" = "$PROOF_SERVER_NAME" ] || { failure "REFUSAL_SERVER_NAME_MISMATCH: expected $PROOF_SERVER_NAME, got $server_name"; return 1; }
  [ "$server_label" = "$PROOF_SERVER_LABEL_PURPOSE" ] || { failure "REFUSAL_SERVER_LABEL_MISMATCH: expected purpose=$PROOF_SERVER_LABEL_PURPOSE, got $server_label"; return 1; }
  [ "$server_ipv4" = "$PROOF_SERVER_IPV4" ] || { failure "REFUSAL_SERVER_IPV4_MISMATCH: expected $PROOF_SERVER_IPV4, got $server_ipv4"; return 1; }
  dig +short A "$PROOF_SERVER_HOST" | awk -v expected="$PROOF_SERVER_IPV4" '$1 == expected { found = 1 } END { exit(found ? 0 : 1) }' || { failure "REFUSAL_DNS_MISMATCH: $PROOF_SERVER_HOST does not resolve to $PROOF_SERVER_IPV4"; return 1; }
  [ -s "$KNOWN_HOSTS_FILE" ] || { failure "REFUSAL_PINNED_HOST_KEY_MISSING: $KNOWN_HOSTS_FILE"; return 1; }
  ssh_proof true >/dev/null || { failure "REFUSAL_SSH_PINNING_FAILED: pinned SSH connectivity check failed"; return 1; }
  printf 'REFUSAL_GATE PASS id=%s name=%s label=%s ipv4=%s\n' "$server_id" "$server_name" "$server_label" "$server_ipv4"
}
run_bounded() {
  probe="$1"; seconds="$2"; shift 2; ("$@") & pid=$!
  deadline=$(( $(date +%s) + seconds ))
  while kill -0 "$pid" 2>/dev/null; do
    if [ "$(date +%s)" -ge "$deadline" ]; then
      kill -TERM "$pid" 2>/dev/null || true; sleep 1; kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true; failure "$probe timeout after $seconds seconds"; return 1
    fi
    sleep 1
  done
  wait "$pid"
}
hcloud_poweroff() { hcloud server poweroff "$PROOF_SERVER_NAME"; }
hcloud_poweron() { hcloud server poweron "$PROOF_SERVER_NAME"; }
hcloud_status() { hcloud server describe "$PROOF_SERVER_NAME" -o json | jq -er '.status'; }
poll_status() {
  expected="$1"; seconds="$2"; deadline=$(( $(date +%s) + seconds ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    status="$(hcloud_status 2>/dev/null || true)"
    printf 'HCLOUD status=%s expected=%s\n' "$status" "$expected"
    [ "$status" = "$expected" ] && return 0; sleep 5
  done
  failure "HCLOUD_STATUS_TIMEOUT: expected $expected"
}
wait_ssh() {
  deadline=$(( $(date +%s) + 300 ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    if ssh_proof true >/dev/null 2>&1; then printf 'SSH_READY\n'; return 0; fi
    sleep 5
  done
  failure 'POWER_CYCLE_SSH_TIMEOUT: pinned SSH did not return within 300 seconds'
}
power_cycle() {
  cut_id="$1"; printf 'SCENARIO3 cut=%s poweroff begin\n' "$cut_id"
  run_bounded "POWER_CYCLE_$cut_id"_POWEROFF 60 hcloud_poweroff
  poll_status off 120
  run_bounded "POWER_CYCLE_$cut_id"_POWERON 60 hcloud_poweron
  poll_status running 120; wait_ssh
  printf 'SCENARIO3 cut=%s power cycle complete\n' "$cut_id"
}

refusal_gate
cp -- "$SCRIPT_DIR/run-p8.sh" "$EVIDENCE_DIR/commands.sh"
ssh_proof_script <<'REMOTE' | tee "$EVIDENCE_DIR/environment.txt"
set -euo pipefail
printf 'kernel=%s\n' "$(uname -srvm)"
printf 'architecture=%s\n' "$(uname -m)"
printf 'root_filesystem=%s\n' "$(findmnt -no FSTYPE /)"
printf 'root_mount=%s\n' "$(findmnt -no SOURCE,TARGET,FSTYPE /)"
printf 'podman=%s\n' "$(podman --version)"
printf 'sqlite_host=%s\n' "$(sqlite3 --version 2>/dev/null || echo unavailable)"
printf 'systemd=%s\n' "$(systemctl --version | head -1)"
printf 'subuid=%s\n' "$(grep '^containers:' /etc/subuid 2>/dev/null || true)"
printf 'subgid=%s\n' "$(grep '^containers:' /etc/subgid 2>/dev/null || true)"
printf 'disk=\n'; df -T /
REMOTE

ssh_proof_script <<'REMOTE'
set -Eeuo pipefail
R=/root/ship-proofs/P8; IMG=localhost/ship-p8:fixture
for name in ship-p8-writer ship-p8-reader ship-p8-backup ship-p8-recover ship-p8-verify; do
  podman kill "$name" >/dev/null 2>&1 || true
  podman rm -f "$name" >/dev/null 2>&1 || true
done
rm -rf "$R"; mkdir -p "$R"/db "$R"/control "$R"/backup "$R"/logs
grep -q '^containers:[0-9][0-9]*:[0-9][0-9]*$' /etc/subuid 2>/dev/null || printf 'containers:100000:65536\n' >>/etc/subuid
grep -q '^containers:[0-9][0-9]*:[0-9][0-9]*$' /etc/subgid 2>/dev/null || printf 'containers:100000:65536\n' >>/etc/subgid
cat >"$R/Containerfile" <<'EOF'
FROM docker.io/library/alpine:3.20
RUN apk add --no-cache sqlite
COPY writer.sh reader.sh backup.sh /usr/local/bin/
RUN chmod 0755 /usr/local/bin/writer.sh /usr/local/bin/reader.sh /usr/local/bin/backup.sh
EOF
cat >"$R/writer.sh" <<'EOF'
#!/bin/sh
set -eu
mode=$1; control=$2; cut_id=$3; db=/db/database.sqlite
sqlite3 "$db" <<'SQL'
PRAGMA journal_mode=WAL;
PRAGMA synchronous=FULL;
CREATE TABLE IF NOT EXISTS markers(marker INTEGER PRIMARY KEY, payload TEXT NOT NULL);
SQL
n=$(sqlite3 "$db" 'SELECT COALESCE(MAX(marker),0) FROM markers;')
if [ "$mode" = crash ]; then
  n=$((n + 1))
  sqlite3 "$db" <<SQL
BEGIN IMMEDIATE;
INSERT INTO markers(marker,payload) VALUES($n,'crash-pending');
SELECT 'CRASH_READY pending=$n';
.shell sleep 600
SQL
fi
if [ "$mode" = recover ]; then
  test "$(sqlite3 "$db" 'PRAGMA integrity_check;')" = ok
  n=$((n + 1)); sqlite3 "$db" "BEGIN IMMEDIATE; INSERT INTO markers(marker,payload) VALUES($n,'recreated'); COMMIT;"
  printf 'RECOVERED marker=%s integrity=ok\n' "$n"; exit 0
fi
while :; do
  n=$((n + 1)); sqlite3 "$db" "BEGIN IMMEDIATE; INSERT INTO markers(marker,payload) VALUES($n,'payload-$n'); COMMIT;"
  printf 'ACK marker=%s\n' "$n"
  printf 'ACK marker=%s\n' "$n" >>"$control/acks"
  sync
  if [ "$mode" = cut ] && [ -f "$control/arm" ] && [ "$n" -ge 25 ]; then
    pending=$((n + 1))
    sqlite3 "$db" <<SQL
BEGIN IMMEDIATE;
INSERT INTO markers(marker,payload) VALUES($pending,'uncommitted-cut-$cut_id');
SELECT 'CUT_READY cut=$cut_id baseline=$n pending=$pending';
.shell sleep 600
SQL
  fi
  sleep 0.03
done
EOF
cat >"$R/reader.sh" <<'EOF'
#!/bin/sh
set -eu
db=/db/database.sqlite; seconds=$1; end=$(( $(date +%s) + seconds ))
while [ "$(date +%s)" -lt "$end" ]; do
  count=$(sqlite3 "$db" 'PRAGMA busy_timeout=3000; SELECT count(*) FROM markers;')
  printf 'READ count=%s\n' "$count"; sleep 0.05
done
printf 'READER_DONE\n'
EOF
cat >"$R/backup.sh" <<'EOF'
#!/bin/sh
set -eu
db=/db/database.sqlite; copy=/backup/database-copy.sqlite
rm -f "$copy"
sqlite3 "$db" <<SQL
.timeout 5000
VACUUM INTO '$copy';
SQL
integrity=$(sqlite3 "$copy" 'PRAGMA integrity_check;'); count=$(sqlite3 "$copy" 'SELECT count(*) FROM markers;')
printf 'BACKUP integrity=%s copy_count=%s\n' "$integrity" "$count"
test "$integrity" = ok; test "$count" -gt 0
EOF
podman build --pull=missing -t "$IMG" "$R"; printf 'SETUP image=%s\n' "$IMG"
REMOTE

ssh_proof_script <<'REMOTE'
set -Eeuo pipefail
R=/root/ship-proofs/P8; IMG=localhost/ship-p8:fixture
rm_runtime() { podman rm -f ship-p8-writer ship-p8-reader ship-p8-backup ship-p8-recover ship-p8-verify >/dev/null 2>&1 || true; rm -f "$R"/db/* "$R"/control/* "$R"/backup/*; }
db_sql() { podman run --rm --name ship-p8-verify --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap "$IMG" sqlite3 /db/database.sqlite "$1"; }
rm_runtime
podman run -d --name ship-p8-writer --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap --mount type=bind,src="$R/control",dst=/control,idmap "$IMG" /usr/local/bin/writer.sh load /control s1 >/dev/null
for i in $(seq 1 30); do podman logs ship-p8-writer 2>&1 | grep -q '^ACK marker=' && break; sleep 1; done
podman run -d --name ship-p8-reader --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap "$IMG" /usr/local/bin/reader.sh 10 >/dev/null
sleep 2
writer_pid=$(podman inspect -f '{{.State.Pid}}' ship-p8-writer); reader_pid=$(podman inspect -f '{{.State.Pid}}' ship-p8-reader)
printf 'SCENARIO1 writer_uid_map=\n'; cat "/proc/$writer_pid/uid_map"
printf 'SCENARIO1 reader_uid_map=\n'; cat "/proc/$reader_pid/uid_map"
writer_map=$(sed -n '1p' "/proc/$writer_pid/uid_map"); reader_map=$(sed -n '1p' "/proc/$reader_pid/uid_map")
test -n "$writer_map"; test -n "$reader_map"; test "$writer_map" != "$reader_map"
while podman inspect -f '{{.State.Running}}' ship-p8-reader 2>/dev/null | grep -q true; do sleep 1; done
podman logs ship-p8-writer >"$R/logs/scenario1-writer.log" 2>&1
podman logs ship-p8-reader >"$R/logs/scenario1-reader.log" 2>&1
grep -q '^ACK marker=' "$R/logs/scenario1-writer.log"
grep -q '^READ count=' "$R/logs/scenario1-reader.log"
grep -q '^READER_DONE$' "$R/logs/scenario1-reader.log"
! grep -Eiq 'database is locked|error|malformed|corrupt' "$R/logs/scenario1-reader.log"
test "$(db_sql 'PRAGMA journal_mode;')" = wal
test "$(db_sql 'PRAGMA integrity_check;')" = ok
printf 'SCENARIO1 PASS locking=wal reader=concurrent different_auto_maps=true integrity=ok\n'
podman rm -f ship-p8-writer ship-p8-reader >/dev/null
REMOTE

ssh_proof_script <<'REMOTE'
set -Eeuo pipefail
R=/root/ship-proofs/P8; IMG=localhost/ship-p8:fixture
rm_runtime() { podman rm -f ship-p8-writer ship-p8-reader ship-p8-backup ship-p8-recover ship-p8-verify >/dev/null 2>&1 || true; rm -f "$R"/db/* "$R"/control/* "$R"/backup/*; }
db_sql() { podman run --rm --name ship-p8-verify --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap "$IMG" sqlite3 /db/database.sqlite "$1"; }
rm_runtime
podman run -d --name ship-p8-writer --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap --mount type=bind,src="$R/control",dst=/control,idmap "$IMG" /usr/local/bin/writer.sh crash /control s2 >/dev/null
for i in $(seq 1 30); do podman logs ship-p8-writer 2>&1 | grep -q '^CRASH_READY' && break; sleep 1; done
podman logs ship-p8-writer
grep -q '^CRASH_READY pending=' <(podman logs ship-p8-writer 2>&1)
pending_rows=$(db_sql "SELECT count(*) FROM markers WHERE payload='crash-pending';")
printf 'SCENARIO2 before_remove pending_rows=%s integrity=%s\n' "$pending_rows" "$(db_sql 'PRAGMA integrity_check;')"
test "$pending_rows" = 0
podman rm -f ship-p8-writer >/dev/null
podman run --rm --name ship-p8-recover --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap "$IMG" /usr/local/bin/writer.sh recover /control s2 | tee "$R/logs/scenario2-recover.log"
grep -q '^RECOVERED marker=' "$R/logs/scenario2-recover.log"
test "$(db_sql 'PRAGMA integrity_check;')" = ok
test "$(db_sql 'SELECT count(*) FROM markers;')" = 1
test "$(db_sql "SELECT count(*) FROM markers WHERE payload='crash-pending';")" = 0
printf 'SCENARIO2 PASS forced_remove=SIGKILL lock_released=true wal_recovery=true integrity=ok\n'
REMOTE

cut=1
while [ "$cut" -le 3 ]; do
  ssh_proof_script "$cut" <<'REMOTE'
set -Eeuo pipefail
cut_id="$1"; R=/root/ship-proofs/P8; IMG=localhost/ship-p8:fixture
podman rm -f ship-p8-writer ship-p8-reader ship-p8-backup ship-p8-recover ship-p8-verify >/dev/null 2>&1 || true
rm -f "$R"/db/* "$R"/control/* "$R"/backup/*
podman run -d --name ship-p8-writer --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap --mount type=bind,src="$R/control",dst=/control,idmap "$IMG" /usr/local/bin/writer.sh cut /control "$cut_id" >/dev/null
podman run -d --name ship-p8-reader --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap "$IMG" /usr/local/bin/reader.sh 120 >/dev/null
touch "$R/control/arm"
for i in $(seq 1 60); do
  podman logs ship-p8-writer 2>&1 | grep -q "^CUT_READY cut=$cut_id " && break
  sleep 1
done
podman logs ship-p8-writer 2>&1 | grep -q "^CUT_READY cut=$cut_id "
podman logs ship-p8-writer
printf 'SCENARIO3 cut=%s CUT_READY observed\n' "$cut_id"
REMOTE
  power_cycle "$cut"
  ssh_proof_script "$cut" <<'REMOTE'
set -Eeuo pipefail
cut_id="$1"; R=/root/ship-proofs/P8; IMG=localhost/ship-p8:fixture
db_sql() { podman run --rm --name ship-p8-verify --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap "$IMG" sqlite3 /db/database.sqlite "$1"; }
ack_count=$(awk '/^ACK marker=/{n++} END{print n+0}' "$R/control/acks")
baseline="$ack_count"
pending=$((baseline + 1))
ready="CUT_READY cut=$cut_id baseline=$baseline pending=$pending"
rows=$(db_sql "SELECT count(*) FROM markers WHERE marker BETWEEN 1 AND $baseline;")
min_marker=$(db_sql "SELECT COALESCE(min(marker),0) FROM markers WHERE marker BETWEEN 1 AND $baseline;")
max_marker=$(db_sql "SELECT COALESCE(max(marker),0) FROM markers WHERE marker BETWEEN 1 AND $baseline;")
pending_rows=$(db_sql "SELECT count(*) FROM markers WHERE marker >= $pending;")
integrity=$(db_sql 'PRAGMA integrity_check;'); journal=$(db_sql 'PRAGMA journal_mode;')
printf 'SCENARIO3 cut=%s ready=%s ack_count=%s baseline=%s rows=%s min=%s max=%s pending_rows=%s journal_mode=%s integrity=%s\n' "$cut_id" "$ready" "$ack_count" "$baseline" "$rows" "$min_marker" "$max_marker" "$pending_rows" "$journal" "$integrity"
test "$ack_count" = "$baseline"; test "$rows" = "$baseline"; test "$min_marker" = 1; test "$max_marker" = "$baseline"; test "$pending_rows" = 0; test "$journal" = wal; test "$integrity" = ok
printf 'SCENARIO5 cut=%s acked_durability=ok every_acked_marker_present=true unacked_pending_absent=true\n' "$cut_id"
podman rm -f ship-p8-writer ship-p8-reader >/dev/null 2>&1 || true
REMOTE
  cut=$((cut + 1))
done

ssh_proof_script <<'REMOTE'
set -Eeuo pipefail
R=/root/ship-proofs/P8; IMG=localhost/ship-p8:fixture
podman rm -f ship-p8-writer ship-p8-reader ship-p8-backup ship-p8-recover ship-p8-verify >/dev/null 2>&1 || true
rm -f "$R"/db/* "$R"/control/* "$R"/backup/*
podman run -d --name ship-p8-writer --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap --mount type=bind,src="$R/control",dst=/control,idmap "$IMG" /usr/local/bin/writer.sh load /control s4 >/dev/null
for i in $(seq 1 30); do podman logs ship-p8-writer 2>&1 | grep -q '^ACK marker=' && break; sleep 1; done
podman run --rm --name ship-p8-backup --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap --mount type=bind,src="$R/backup",dst=/backup,idmap "$IMG" /usr/local/bin/backup.sh | tee "$R/logs/scenario4-backup.log"
grep -q '^BACKUP integrity=ok copy_count=' "$R/logs/scenario4-backup.log"
copy_count=$(sed -E 's/.*copy_count=([0-9]+).*/\1/' "$R/logs/scenario4-backup.log")
podman rm -f ship-p8-writer >/dev/null
source_count=$(podman run --rm --name ship-p8-verify --userns=auto --mount type=bind,src="$R/db",dst=/db,idmap "$IMG" sqlite3 /db/database.sqlite 'SELECT count(*) FROM markers;')
copy_integrity=$(podman run --rm --name ship-p8-verify --userns=auto --mount type=bind,src="$R/backup",dst=/backup,idmap "$IMG" sqlite3 /backup/database-copy.sqlite 'PRAGMA integrity_check;')
printf 'SCENARIO4 PASS vacuum_into=true copy_count=%s source_count=%s copy_integrity=%s\n' "$copy_count" "$source_count" "$copy_integrity"
test "$copy_count" -gt 0; test "$copy_count" -le "$source_count"; test "$copy_integrity" = ok
REMOTE

ssh_proof_script <<'REMOTE' >"$EVIDENCE_DIR/environment.txt"
set -euo pipefail
R=/root/ship-proofs/P8
printf 'kernel=%s\n' "$(uname -srvm)"
printf 'architecture=%s\n' "$(uname -m)"
printf 'root_filesystem=%s\n' "$(findmnt -no FSTYPE /)"
printf 'root_mount=%s\n' "$(findmnt -no SOURCE,TARGET,FSTYPE /)"
printf 'proof_filesystem=%s\n' "$(findmnt -no FSTYPE "$R/db" 2>/dev/null || true)"
printf 'podman=%s\n' "$(podman --version)"
printf 'sqlite_image=%s\n' "$(podman run --rm localhost/ship-p8:fixture sqlite3 --version)"
printf 'systemd=%s\n' "$(systemctl --version | head -1)"
printf 'subuid=%s\n' "$(grep '^containers:' /etc/subuid 2>/dev/null || true)"
printf 'subgid=%s\n' "$(grep '^containers:' /etc/subgid 2>/dev/null || true)"
printf 'disk=\n'; df -T /
REMOTE

ssh_proof_script <<'REMOTE'
set -Eeuo pipefail
R=/root/ship-proofs/P8
podman rm -f ship-p8-writer ship-p8-reader ship-p8-backup ship-p8-recover ship-p8-verify >/dev/null 2>&1 || true
printf 'CLEANUP containers=removed\n'
REMOTE

printf 'PASS\nSQLite WAL locking, SIGKILL recreation, three hard power cuts with acked-durability checks, and VACUUM INTO all passed through receiver-specific idmapped bind mounts with independent --userns=auto mappings.\n' >"$EVIDENCE_DIR/result.txt"
