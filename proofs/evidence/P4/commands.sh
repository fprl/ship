#!/usr/bin/env bash
set -Eeuo pipefail

server_id=133872969
server_name=ship-proof
host=root@128.140.3.159
known_hosts=/tmp/ship-proof-known_hosts
ssh_opts=(-o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$known_hosts")
remote=/root/ship-proofs/P4/run.sh
fixture=$(cd "$(dirname "$0")/../../fixtures/P4" && pwd)/run.sh
cleanup_needed=0

ssh_run() { ssh "${ssh_opts[@]}" "$host" "$@"; }

wait_for_ssh() {
  for _ in $(seq 1 80); do
    if [ "$(hcloud server describe "$server_id" -o json | jq -r .status)" = running ] && ssh_run true >/dev/null 2>&1; then return 0; fi
    sleep 3
  done
  return 1
}

power_cut() {
  hcloud server poweroff "$server_id"
  hcloud server poweron "$server_id"
  wait_for_ssh
}

cleanup() {
  rc=$?
  trap - EXIT
  if [ "$cleanup_needed" -eq 1 ] && [ "$rc" -eq 0 ]; then
    if [ "$(hcloud server describe "$server_id" -o json | jq -r .status)" != running ]; then hcloud server poweron "$server_id" >/dev/null; fi
    wait_for_ssh || true
    ssh_run "$remote cleanup" || true
  fi
  exit "$rc"
}
trap cleanup EXIT

test "$(hcloud server describe "$server_id" -o json | jq -r .name)" = "$server_name"
test "$(hcloud server describe "$server_id" -o json | jq -r .public_net.ipv4.ip)" = 128.140.3.159
wait_for_ssh
ssh_run "mkdir -p /root/ship-proofs/P4"
scp "${ssh_opts[@]}" "$fixture" "$host:$remote" >/dev/null
ssh_run "chmod 0700 '$remote'; '$remote' cleanup || true; '$remote' setup"
cleanup_needed=1

scenarios=(
  record_only:v1
  candidate_ready:v1
  committed_before_cutover:v2
  committed_old_worker_stopped:v2
  target_worker_started_route_stale:v2
  activated_cleanup_pending:v2
  rollback_committed_before_cutover:v1
)

for item in "${scenarios[@]}"; do
  scenario=${item%%:*}
  expected=${item##*:}
  printf '=== PREPARE %s expected=%s ===\n' "$scenario" "$expected"
  ssh_run "'$remote' prepare '$scenario'; '$remote' pre-snapshot"
  printf '=== HARD POWER CUT %s ===\n' "$scenario"
  power_cut
  ssh_run "'$remote' snapshot '$expected' '$scenario'"
done

printf '%s\n' '=== PREPARE missing_record_degraded ==='
ssh_run "'$remote' prepare missing_record_degraded; '$remote' pre-snapshot"
printf '%s\n' '=== HARD POWER CUT missing_record_degraded ==='
power_cut
ssh_run "'$remote' snapshot-degraded missing_record_degraded"

printf '%s\n' '=== ENVIRONMENT AND ORDERING ==='
ssh_run "uname -a; sed -n '1,8p' /etc/os-release; findmnt -no SOURCE,FSTYPE,OPTIONS /; podman --version; caddy version; systemd --version | head -1; systemctl cat podman-restart.service; systemctl cat ship-p4-barrier.service; systemctl cat ship-p4-caddy.service"

ssh_run "'$remote' cleanup"
cleanup_needed=0
printf '%s\n' 'P4 assertions passed'
