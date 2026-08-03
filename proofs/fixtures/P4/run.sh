#!/usr/bin/env bash
set -Eeuo pipefail

root=/root/ship-proofs/P4
image=localhost/ship-p4:fixture
barrier=ship-p4-barrier.service
edge=ship-p4-caddy.service
mkdir -p "$root" "$root/versions" "$root/logs"

managed_names() {
  podman ps -a --filter label=ship.p4=1 --format '{{.Names}}' | sort
}

remove_managed() {
  mapfile -t ids < <(podman ps -aq --filter label=ship.p4=1)
  if [ "${#ids[@]}" -gt 0 ]; then podman rm -f "${ids[@]}" >/dev/null; fi
}

write_record() {
  version=$1
  printf '{"version":"%s"}\n' "$version" >"$root/versions/$version.json.tmp"
  python3 - "$root/versions/$version.json.tmp" <<'PY'
import os,sys
fd=os.open(sys.argv[1],os.O_RDONLY); os.fsync(fd); os.close(fd)
PY
  mv "$root/versions/$version.json.tmp" "$root/versions/$version.json"
  python3 - "$root/versions" <<'PY'
import os,sys
fd=os.open(sys.argv[1],os.O_RDONLY); os.fsync(fd); os.close(fd)
PY
}

select_version() {
  printf '%s\n' "$1" >"$root/current.tmp"
  python3 - "$root/current.tmp" <<'PY'
import os,sys
fd=os.open(sys.argv[1],os.O_RDONLY); os.fsync(fd); os.close(fd)
PY
  mv "$root/current.tmp" "$root/current"
  python3 - "$root" <<'PY'
import os,sys
fd=os.open(sys.argv[1],os.O_RDONLY); os.fsync(fd); os.close(fd)
PY
}

create_web() {
  version=$1
  podman run -d --name "ship-p4-web-$version" --label ship.p4=1 --label "ship.version=$version" --label ship.process=web --restart=always -p 127.0.0.1::8080 "$image" sh -c "echo web-$version >/web/index.html; exec /usr/sbin/httpd -f -p 0.0.0.0:8080 -h /web" >/dev/null
}

create_worker() {
  version=$1
  podman run -d --name "ship-p4-worker-$version" --label ship.p4=1 --label "ship.version=$version" --label ship.process=worker --restart=always --network none -v "$root/logs:/logs" "$image" sh -c "while :; do printf '%s version=%s\n' \"\$(cat /proc/sys/kernel/random/boot_id)\" '$version' >>/logs/worker.log; sleep 1; done" >/dev/null
}

write_route() {
  version=$1
  port=$(podman port "ship-p4-web-$version" 8080/tcp | sed -E 's/.*:([0-9]+)$/\1/' | head -1)
  test -n "$port"
  cat >"$root/Caddyfile.tmp" <<EOF
{
  admin off
}
:19090 {
  reverse_proxy 127.0.0.1:$port
}
EOF
  mv "$root/Caddyfile.tmp" "$root/Caddyfile"
  printf '%s\n' "$version" >"$root/route-version"
}

reset_scenario() {
  systemctl stop "$edge" "$barrier" >/dev/null 2>&1 || true
  systemctl reset-failed "$edge" "$barrier" podman-restart.service >/dev/null 2>&1 || true
  remove_managed
  rm -rf "$root/versions" "$root/logs"
  mkdir -p "$root/versions" "$root/logs"
  rm -f "$root/current" "$root/current.tmp" "$root/Caddyfile" "$root/Caddyfile.tmp" "$root/route-version" "$root/reconcile-result"
}

baseline_v1() {
  write_record v1
  select_version v1
  create_web v1
  create_worker v1
  write_route v1
}

reconcile() {
  test -s "$root/current"
  version=$(tr -d '\n' <"$root/current")
  test -s "$root/versions/$version.json"

  while IFS= read -r name; do
    case "$name" in
      "ship-p4-web-$version"|"ship-p4-worker-$version") ;;
      '') ;;
      *) podman rm -f "$name" >/dev/null ;;
    esac
  done < <(managed_names)

  if ! podman container exists "ship-p4-web-$version"; then
    create_web "$version"
  elif [ "$(podman inspect -f '{{.State.Status}}' "ship-p4-web-$version")" != running ] && ! podman start "ship-p4-web-$version" >/dev/null; then
    podman rm -f "ship-p4-web-$version" >/dev/null 2>&1 || true
    create_web "$version"
  fi
  if ! podman container exists "ship-p4-worker-$version"; then
    create_worker "$version"
  elif [ "$(podman inspect -f '{{.State.Status}}' "ship-p4-worker-$version")" != running ] && ! podman start "ship-p4-worker-$version" >/dev/null; then
    podman rm -f "ship-p4-worker-$version" >/dev/null 2>&1 || true
    create_worker "$version"
  fi

  port=$(podman port "ship-p4-web-$version" 8080/tcp | sed -E 's/.*:([0-9]+)$/\1/' | head -1)
  for _ in $(seq 1 30); do
    if [ "$(curl -fsS "http://127.0.0.1:$port/" 2>/dev/null || true)" = "web-$version" ]; then break; fi
    sleep 0.2
  done
  test "$(curl -fsS "http://127.0.0.1:$port/")" = "web-$version"
  write_route "$version"
  printf 'current=%s port=%s reconciled_at=%s\n' "$version" "$port" "$(date -u +%FT%TZ)" >"$root/reconcile-result.tmp"
  mv "$root/reconcile-result.tmp" "$root/reconcile-result"
}

setup() {
  cat >"$root/Containerfile" <<'EOF'
FROM docker.io/library/alpine:3.20
RUN apk add --no-cache busybox-extras && mkdir -p /web
EOF
  podman build -q -t "$image" "$root" >/dev/null

  cat >/etc/systemd/system/ship-p4-barrier.service <<'EOF'
[Unit]
Description=Ship P4 fixed boot barrier
After=local-fs.target network-online.target
Before=podman-restart.service caddy.service ship-p4-caddy.service
Wants=network-online.target
[Service]
Type=oneshot
ExecStart=/root/ship-proofs/P4/run.sh reconcile
RemainAfterExit=yes
[Install]
WantedBy=multi-user.target
EOF
  cat >/etc/systemd/system/ship-p4-caddy.service <<'EOF'
[Unit]
Description=Ship P4 proof edge
Requires=ship-p4-barrier.service
After=ship-p4-barrier.service
[Service]
ExecStart=/usr/bin/caddy run --config /root/ship-proofs/P4/Caddyfile --adapter caddyfile
Restart=on-failure
[Install]
WantedBy=multi-user.target
EOF
  install -d -m 0755 /etc/systemd/system/podman-restart.service.d
  cat >/etc/systemd/system/podman-restart.service.d/ship-p4.conf <<'EOF'
[Unit]
Requires=ship-p4-barrier.service
After=ship-p4-barrier.service
EOF
  systemctl daemon-reload
  systemctl enable ship-p4-barrier.service ship-p4-caddy.service >/dev/null
  sync
}

prepare() {
  scenario=$1
  reset_scenario
  case "$scenario" in
    record_only)
      baseline_v1
      write_record v2
      ;;
    candidate_ready)
      baseline_v1
      write_record v2
      create_web v2
      ;;
    committed_before_cutover)
      baseline_v1
      write_record v2
      create_web v2
      select_version v2
      ;;
    committed_old_worker_stopped)
      baseline_v1
      write_record v2
      create_web v2
      select_version v2
      podman stop ship-p4-worker-v1 >/dev/null
      ;;
    target_worker_started_route_stale)
      baseline_v1
      write_record v2
      create_web v2
      select_version v2
      podman stop ship-p4-worker-v1 >/dev/null
      create_worker v2
      ;;
    activated_cleanup_pending)
      baseline_v1
      write_record v2
      create_web v2
      select_version v2
      podman stop ship-p4-worker-v1 >/dev/null
      create_worker v2
      write_route v2
      ;;
    rollback_committed_before_cutover)
      write_record v1
      write_record v2
      select_version v2
      create_web v2
      create_worker v2
      create_web v1
      write_route v2
      printf '{"version":"v1","rollback_from":"v2"}\n' >"$root/versions/rollback-v1.json.tmp"
      mv "$root/versions/rollback-v1.json.tmp" "$root/versions/rollback-v1.json"
      select_version v1
      ;;
    missing_record_degraded)
      baseline_v1
      select_version missing
      ;;
    *) printf 'unknown scenario: %s\n' "$scenario" >&2; exit 2 ;;
  esac
}

pre_snapshot() {
  printf 'PRE current=%s route=%s\n' "$(cat "$root/current")" "$(cat "$root/route-version")"
  podman ps -a --filter label=ship.p4=1 --format 'PRE container={{.Names}} status={{.Status}}' | sort
}

snapshot() {
  expected=$1
  scenario=$2
  sleep 2
  boot_id=$(cat /proc/sys/kernel/random/boot_id)
  current=$(tr -d '\n' <"$root/current")
  test "$current" = "$expected"
  actual=$(managed_names)
  wanted=$(printf 'ship-p4-web-%s\nship-p4-worker-%s\n' "$expected" "$expected" | sort)
  test "$actual" = "$wanted"
  test "$(podman ps --filter label=ship.p4=1 --format '{{.Names}}' | sort)" = "$wanted"
  body=$(curl -fsS http://127.0.0.1:19090/)
  test "$body" = "web-$expected"
  worker_lines=$(awk -v id="$boot_id" '$1==id' "$root/logs/worker.log")
  test -n "$worker_lines"
  test "$(printf '%s\n' "$worker_lines" | grep -vc "version=$expected" || true)" -eq 0
  test "$(systemctl is-active ship-p4-barrier.service)" = active
  test "$(systemctl is-active ship-p4-caddy.service)" = active
  test "$(systemctl is-active podman-restart.service)" = active
  printf 'PASS scenario=%s boot_id=%s current=%s body=%s\n' "$scenario" "$boot_id" "$current" "$body"
  printf '%s\n' "$actual"
  printf '%s\n' "$worker_lines"
  systemctl show ship-p4-barrier.service -p Before -p After -p Result
  systemctl show podman-restart.service -p Requires -p After -p Result
}

snapshot_degraded() {
  scenario=$1
  sleep 2
  boot_id=$(cat /proc/sys/kernel/random/boot_id)
  test "$(systemctl is-failed ship-p4-barrier.service)" = failed
  test "$(systemctl is-active ship-p4-caddy.service)" != active
  test "$(systemctl is-active podman-restart.service)" != active
  if [ -f "$root/logs/worker.log" ]; then
    test -z "$(awk -v id="$boot_id" '$1==id' "$root/logs/worker.log")"
  fi
  test -z "$(podman ps --filter label=ship.p4=1 --format '{{.Names}}')"
  printf 'PASS scenario=%s named_state=barrier-failed current=missing no_worker_started\n' "$scenario"
  systemctl show ship-p4-barrier.service -p ActiveState -p SubState -p Result
  systemctl show podman-restart.service -p ActiveState -p SubState -p Result
  systemctl show ship-p4-caddy.service -p ActiveState -p SubState -p Result
}

cleanup() {
  systemctl disable --now ship-p4-caddy.service ship-p4-barrier.service >/dev/null 2>&1 || true
  systemctl reset-failed ship-p4-caddy.service ship-p4-barrier.service podman-restart.service >/dev/null 2>&1 || true
  remove_managed
  rm -f /etc/systemd/system/podman-restart.service.d/ship-p4.conf
  rmdir /etc/systemd/system/podman-restart.service.d 2>/dev/null || true
  rm -f /etc/systemd/system/ship-p4-caddy.service /etc/systemd/system/ship-p4-barrier.service
  systemctl daemon-reload
  systemctl start podman-restart.service >/dev/null 2>&1 || true
  systemctl restart caddy.service >/dev/null 2>&1 || true
  podman rmi -f "$image" >/dev/null 2>&1 || true
}

case "${1:-}" in
  setup) setup ;;
  prepare) prepare "${2:?scenario}" ;;
  reconcile) reconcile ;;
  pre-snapshot) pre_snapshot ;;
  snapshot) snapshot "${2:?expected}" "${3:?scenario}" ;;
  snapshot-degraded) snapshot_degraded "${2:?scenario}" ;;
  cleanup) cleanup ;;
  *) printf 'usage: %s setup|prepare SCENARIO|reconcile|pre-snapshot|snapshot EXPECTED SCENARIO|snapshot-degraded SCENARIO|cleanup\n' "$0" >&2; exit 2 ;;
esac
