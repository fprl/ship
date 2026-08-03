#!/usr/bin/env bash
set -euo pipefail

host="${SHIP_PROOF_HOST:-root@128.140.3.159}"
known_hosts="${SHIP_PROOF_KNOWN_HOSTS:-/tmp/ship-proof-known_hosts}"
ssh_opts=(-o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$known_hosts")
remote=/root/ship-proofs/P5

ssh "${ssh_opts[@]}" "$host" "mkdir -p '$remote'; chmod 700 '$remote'"
ssh "${ssh_opts[@]}" "$host" "install -m 0700 /dev/stdin '$remote/job.sh'" <<'REMOTE'
#!/usr/bin/env bash
set -u
mode="$1"
root=/root/ship-proofs/P5
mkdir -p "$root/$mode"
printf 'start mode=%s pid=%s at=%s\n' "$mode" "$$" "$(date -u +%FT%TZ)" >> "$root/$mode/markers"
finish() {
  rc=$?
  trap - EXIT
  printf '%s:%s\n' "$mode" "$rc" > "$root/$mode/result"
  printf 'finish mode=%s pid=%s rc=%s at=%s\n' "$mode" "$$" "$rc" "$(date -u +%FT%TZ)"
  exit "$rc"
}
trap finish EXIT
printf 'running mode=%s pid=%s\n' "$mode" "$$"
sleep 12
if [ "$mode" = failure ]; then
  exit 42
fi
printf 'payload-complete mode=%s\n' "$mode"
REMOTE

ssh "${ssh_opts[@]}" "$host" "systemctl stop ship-proof-p5-success.service ship-proof-p5-failure.service 2>/dev/null || true; systemctl reset-failed ship-proof-p5-success.service ship-proof-p5-failure.service 2>/dev/null || true; rm -rf '$remote/success' '$remote/failure'"

printf '%s\n' '=== success: launch, then kill the initiating SSH client ==='
ssh "${ssh_opts[@]}" "$host" "systemd-run --unit=ship-proof-p5-success '$remote/job.sh' success; printf 'launcher-still-attached\\n'; sleep 60" &
client_pid=$!
sleep 3
kill "$client_pid" 2>/dev/null || true
wait "$client_pid" 2>/dev/null || true
printf 'local SSH client terminated pid=%s\n' "$client_pid"

printf '%s\n' '=== reconnect while running; duplicate launch must be refused ==='
set +e
duplicate_output=$(ssh "${ssh_opts[@]}" "$host" "systemd-run --unit=ship-proof-p5-success '$remote/job.sh' success" 2>&1)
duplicate_rc=$?
set -e
printf 'duplicate_rc=%s\n%s\n' "$duplicate_rc" "$duplicate_output"
if [ "$duplicate_rc" -eq 0 ]; then
  printf '%s\n' 'duplicate unit launch unexpectedly succeeded' >&2
  exit 1
fi

for _ in $(seq 1 20); do
  if ssh "${ssh_opts[@]}" "$host" "test -f '$remote/success/result'"; then break; fi
  sleep 1
done

printf '%s\n' '=== success result after reconnect ==='
ssh "${ssh_opts[@]}" "$host" "systemctl show ship-proof-p5-success.service -p LoadState -p ActiveState -p SubState -p Result -p ExecMainStatus; journalctl -u ship-proof-p5-success.service --no-pager -o short-iso; printf 'durable_result='; cat '$remote/success/result'; printf 'start_count='; wc -l < '$remote/success/markers'"

printf '%s\n' '=== failure: launch, disconnect and recover terminal status ==='
ssh "${ssh_opts[@]}" "$host" "systemd-run --unit=ship-proof-p5-failure '$remote/job.sh' failure; printf 'launcher-still-attached\\n'; sleep 60" &
client_pid=$!
sleep 3
kill "$client_pid" 2>/dev/null || true
wait "$client_pid" 2>/dev/null || true
printf 'local SSH client terminated pid=%s\n' "$client_pid"

for _ in $(seq 1 20); do
  if ssh "${ssh_opts[@]}" "$host" "test -f '$remote/failure/result'"; then break; fi
  sleep 1
done

ssh "${ssh_opts[@]}" "$host" "systemctl show ship-proof-p5-failure.service -p LoadState -p ActiveState -p SubState -p Result -p ExecMainStatus; journalctl -u ship-proof-p5-failure.service --no-pager -o short-iso; printf 'durable_result='; cat '$remote/failure/result'; printf 'start_count='; wc -l < '$remote/failure/markers'"

success_result=$(ssh "${ssh_opts[@]}" "$host" "cat '$remote/success/result'")
failure_result=$(ssh "${ssh_opts[@]}" "$host" "cat '$remote/failure/result'")
success_count=$(ssh "${ssh_opts[@]}" "$host" "wc -l < '$remote/success/markers'")
failure_count=$(ssh "${ssh_opts[@]}" "$host" "wc -l < '$remote/failure/markers'")
failure_status=$(ssh "${ssh_opts[@]}" "$host" "systemctl show ship-proof-p5-failure.service -p ExecMainStatus --value")

test "$success_result" = success:0
test "$failure_result" = failure:42
test "$success_count" -eq 1
test "$failure_count" -eq 1
test "$failure_status" -eq 42
printf '%s\n' 'P5 assertions passed'
