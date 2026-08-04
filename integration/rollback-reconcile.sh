#!/usr/bin/env bash
set -euo pipefail

source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/lib.sh"

readonly BOOT_BARRIER_UNIT="/etc/systemd/system/ship-boot-barrier.service"
readonly ROUTES_UNIT="/etc/systemd/system/ship-routes.service"
readonly RECONCILE_UNIT="/etc/systemd/system/ship-reconcile.service"
readonly RECONCILE_TIMER="/etc/systemd/system/ship-reconcile.timer"
readonly PODMAN_RESTART_DROPIN="/etc/systemd/system/podman-restart.service.d/99-ship-boot-barrier.conf"
readonly CADDY_BOOT_DROPIN="/etc/systemd/system/caddy.service.d/98-ship-boot-barrier.conf"

V1_DIGEST=""
V2_DIGEST=""
V3_DIGEST=""
V4_DIGEST=""
V5_DIGEST=""
V1_CONTAINER=""

capture_reconcile_diagnostics() {
  local artifact_dir
  artifact_dir="${SCRIPT_DIR}/.artifacts"
  [[ -d "${artifact_dir}" ]] || return 0
  artifact_dir="$(find "${artifact_dir}" -mindepth 1 -maxdepth 1 -type d -name '20*' -print | sort | tail -n 1)"
  [[ -n "${artifact_dir}" ]] || return 0
  ssh_proof journalctl --no-pager -n 200 -u ship-boot-barrier.service -u ship-routes.service -u ship-reconcile.service -u ship-reconcile.timer \
    >"${artifact_dir}/reconcile-journals.txt" 2>&1 || true
  ssh_proof systemctl status --no-pager ship-boot-barrier.service ship-routes.service ship-reconcile.service ship-reconcile.timer \
    >"${artifact_dir}/reconcile-systemctl-status.txt" 2>&1 || true
}

build_phase() {
  mkdir -p -- "${REPO_ROOT}/dist"
  if ! (cd -- "${REPO_ROOT}" && CGO_ENABLED=0 go build -o dist/ship ./cmd/ship); then
    failure "BUILD_HOST_FAILED: unable to build the host executable"
    return 1
  fi
  if ! (cd -- "${REPO_ROOT}" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o dist/ship-linux-amd64 ./cmd/ship); then
    failure "BUILD_BOX_FAILED: unable to build the linux/amd64 box executable"
    return 1
  fi
}

pre_clean_slice2() {
  if ! ssh_proof_script <<'EOF'
set -euo pipefail
systemctl disable --now ship-reconcile.timer ship-routes.service ship-boot-barrier.service >/dev/null 2>&1 || true
rm -f -- \
  /etc/systemd/system/ship-boot-barrier.service \
  /etc/systemd/system/ship-routes.service \
  /etc/systemd/system/ship-reconcile.service \
  /etc/systemd/system/ship-reconcile.timer \
  /etc/systemd/system/podman-restart.service.d/99-ship-boot-barrier.conf \
  /etc/systemd/system/caddy.service.d/98-ship-boot-barrier.conf
systemctl daemon-reload
EOF
  then
    failure "PRE_CLEAN_RECONCILE_FAILED: unable to disable and remove Ship reconcile units"
    return 1
  fi
  if ! pre_clean; then
    return 1
  fi
}

configure_retention() {
  if ! ssh_proof_script <<'EOF'
set -euo pipefail
umask 077
cat > /etc/ship/box.toml <<'BOX_CONFIG'
storage_root = "/var/lib/ship"
domain = "push.romanolosada.com"

[retention]
versions = 3
parents_for = "24h"

[edge]
admin_socket = "/run/caddy/admin.sock"
BOX_CONFIG
chown root:root /etc/ship/box.toml
chmod 0600 /etc/ship/box.toml
EOF
  then
    failure "CONFIGURE_RETENTION_FAILED: unable to install the slice-2 box retention policy"
    return 1
  fi
}

install_reconcile_units() {
  if ! ssh_proof_script <<'EOF'
set -euo pipefail
install -d -m 0755 /etc/systemd/system/podman-restart.service.d /etc/systemd/system/caddy.service.d
umask 022
cat > /etc/systemd/system/ship-boot-barrier.service <<'UNIT'
[Unit]
Description=Ship boot reconciliation barrier
Before=podman-restart.service caddy.service

[Service]
Type=oneshot
KillMode=process
ExecStart=/usr/local/bin/ship _reconcile

[Install]
WantedBy=multi-user.target
UNIT
cat > /etc/systemd/system/ship-routes.service <<'UNIT'
[Unit]
Description=Ship route projection
Requires=ship-boot-barrier.service caddy.service
After=ship-boot-barrier.service caddy.service

[Service]
Type=oneshot
KillMode=process
ExecStart=/usr/local/bin/ship _reconcile

[Install]
WantedBy=multi-user.target
UNIT
cat > /etc/systemd/system/ship-reconcile.service <<'UNIT'
[Unit]
Description=Ship periodic reconciliation
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
KillMode=process
ExecStart=/usr/local/bin/ship _reconcile
UNIT
cat > /etc/systemd/system/ship-reconcile.timer <<'UNIT'
[Unit]
Description=Run Ship reconciliation every five minutes

[Timer]
OnBootSec=5min
OnUnitActiveSec=5min
Unit=ship-reconcile.service
Persistent=true

[Install]
WantedBy=timers.target
UNIT
cat > /etc/systemd/system/podman-restart.service.d/99-ship-boot-barrier.conf <<'UNIT'
[Unit]
Requires=ship-boot-barrier.service
After=ship-boot-barrier.service
UNIT
cat > /etc/systemd/system/caddy.service.d/98-ship-boot-barrier.conf <<'UNIT'
[Unit]
Requires=ship-boot-barrier.service
After=ship-boot-barrier.service
UNIT
chown root:root \
  /etc/systemd/system/ship-boot-barrier.service \
  /etc/systemd/system/ship-routes.service \
  /etc/systemd/system/ship-reconcile.service \
  /etc/systemd/system/ship-reconcile.timer \
  /etc/systemd/system/podman-restart.service.d/99-ship-boot-barrier.conf \
  /etc/systemd/system/caddy.service.d/98-ship-boot-barrier.conf
chmod 0644 \
  /etc/systemd/system/ship-boot-barrier.service \
  /etc/systemd/system/ship-routes.service \
  /etc/systemd/system/ship-reconcile.service \
  /etc/systemd/system/ship-reconcile.timer \
  /etc/systemd/system/podman-restart.service.d/99-ship-boot-barrier.conf \
  /etc/systemd/system/caddy.service.d/98-ship-boot-barrier.conf
systemd-analyze verify \
  /etc/systemd/system/ship-boot-barrier.service \
  /etc/systemd/system/ship-routes.service \
  /etc/systemd/system/ship-reconcile.service \
  /etc/systemd/system/ship-reconcile.timer \
  podman-restart.service caddy.service
systemctl daemon-reload
systemctl enable ship-boot-barrier.service ship-routes.service ship-reconcile.timer
systemctl start ship-reconcile.timer
EOF
  then
    failure "INSTALL_RECONCILE_UNITS_INVALID: systemd rejected the barrier, timer, or ordering drop-ins"
    return 1
  fi
}

fixture_deploy() {
  if ! (cd -- "${FIXTURE_DIR}" && "${REPO_ROOT}/dist/ship" deploy --json); then
    return 1
  fi
}

deploy_marker() {
  local marker="$1"
  local output_name="$2"
  local expected_version="$3"
  local expected_deployment="$4"
  local deploy_json

  if ! grep -Fq "body = b\"${marker}\"" "${FIXTURE_DIR}/server.py"; then
    failure "${output_name}_FIXTURE_MARKER_INVALID: fixture does not contain ${marker} before deploy"
    return 1
  fi

  if ! run_product_probe_with_timeout "${output_name}" "${RUN_DIR}/${output_name}.output" 600 \
    fixture_deploy; then
    failure "${output_name}_COMMAND_FAILED: deploy command did not complete"
    return 1
  fi
  deploy_json="$(tail -n 1 "${RUN_DIR}/${output_name}.output")"
  if ! jq -e --arg v "${expected_version}" --arg d "${expected_deployment}" \
    '.ok == true and .result.success == true and .result.version_id == $v and .result.deployment_id == $d' \
    <<<"${deploy_json}" >/dev/null; then
    failure "${output_name}_RESULT_INVALID: deploy did not return the expected successful operation result"
    return 1
  fi
  if ! ssh_proof cat "/var/lib/ship/apps/a_slice/versions/${expected_version}/image" >"${RUN_DIR}/${expected_version}.digest"; then
    failure "${output_name}_DIGEST_FETCH_FAILED: unable to read the committed Version image digest"
    return 1
  fi
  case "${expected_version}" in
    v_1) V1_DIGEST="$(<"${RUN_DIR}/${expected_version}.digest")" ;;
    v_2) V2_DIGEST="$(<"${RUN_DIR}/${expected_version}.digest")" ;;
    v_3) V3_DIGEST="$(<"${RUN_DIR}/${expected_version}.digest")" ;;
    v_4) V4_DIGEST="$(<"${RUN_DIR}/${expected_version}.digest")" ;;
    v_5) V5_DIGEST="$(<"${RUN_DIR}/${expected_version}.digest")" ;;
  esac
}

replace_marker() {
  local marker="$1"
  if ! (cd -- "${FIXTURE_DIR}" && sed -i.bak "s/rr-mark-[1-5]/${marker}/" server.py && rm -f -- server.py.bak); then
    failure "FIXTURE_MUTATION_FAILED: unable to change the fixture marker to ${marker}"
    return 1
  fi
}

wait_for_marker() {
  local marker="$1"
  local deadline=$(( $(date +%s) + 180 ))
  local body="${RUN_DIR}/serving-${marker}.body"
  local status
  while (( $(date +%s) < deadline )); do
    status="$(curl --silent --show-error --max-time 10 -o "${body}" -w '%{http_code}' \
      "https://${PROOF_SERVER_HOST}/" 2>"${body}.stderr" || true)"
    if [[ "${status}" == 200 ]] && grep -Fq "${marker}" "${body}"; then
      return 0
    fi
    sleep 3
  done
  return 1
}

wait_for_short_marker() {
  local marker="$1"
  local deadline=$(( $(date +%s) + 30 ))
  local body="${RUN_DIR}/short-serving-${marker}.body"
  local status
  while (( $(date +%s) < deadline )); do
    status="$(curl --silent --show-error --max-time 10 -o "${body}" -w '%{http_code}' \
      "https://${PROOF_SERVER_HOST}/" 2>"${body}.stderr" || true)"
    if [[ "${status}" == 200 ]] && grep -Fq "${marker}" "${body}"; then
      return 0
    fi
    sleep 1
  done
  return 1
}

assert_marker() {
  local marker="$1"
  local probe_name="$2"
  local probe_timeout="$3"
  local probe_function="$4"
  if ! run_product_probe_with_timeout "${probe_name}" "${RUN_DIR}/${probe_name}.output" "${probe_timeout}" \
    "${probe_function}" "${marker}"; then
    failure "${probe_name}_SERVING_FAILED: HTTPS did not serve ${marker} within its bounded window"
    return 1
  fi
}

capture_managed_containers() {
  ssh_proof_script <<'EOF'
set -euo pipefail
ids="$(podman ps --filter label=ship.managed=true --filter label=ship.app=a_slice --format '{{.ID}}')"
if [[ -z "${ids}" ]]; then
  printf '[]\n'
  exit 0
fi
for id in ${ids}; do
  podman inspect "${id}"
done | jq -s '[.[] | .[0] | {id: .Id, status: .State.Status, app: .Config.Labels["ship.app"], version: .Config.Labels["ship.version"], spec: .Config.Labels["ship.spec"]}]'
EOF
}

managed_snapshot() {
  local name="$1"
  if ! run_product_probe_with_timeout "${name}" "${RUN_DIR}/${name}.json" 30 capture_managed_containers; then
    failure "${name}_CONTAINER_PROBE_FAILED: unable to inspect running managed containers"
    return 1
  fi
  if ! jq -e . "${RUN_DIR}/${name}.json" >/dev/null; then
    failure "${name}_CONTAINER_PROBE_INVALID: managed container inspection was not JSON"
    return 1
  fi
}

assert_managed_versions() {
  local snapshot="$1"
  local expected="$2"
  if ! jq -e --argjson expected "${expected}" \
    '([.[] | select(.status == "running" and .app == "a_slice") | .version] | sort) == ($expected | sort)' \
    "${RUN_DIR}/${snapshot}.json" >/dev/null; then
    failure "${snapshot}_CONTAINER_SET_INVALID: managed running containers differ from the expected Version set"
    return 1
  fi
}

managed_versions_match() {
  local snapshot="$1"
  local expected="$2"
  jq -e --argjson expected "${expected}" \
    '([.[] | select(.status == "running" and .app == "a_slice") | .version] | sort) == ($expected | sort)' \
    "${RUN_DIR}/${snapshot}.json" >/dev/null
}

wait_for_managed_versions() {
  local expected="$1"
  local name="$2"
  local deadline=$(( $(date +%s) + 180 ))
  while (( $(date +%s) < deadline )); do
    if run_product_probe_with_timeout "${name}_PROBE" "${RUN_DIR}/${name}.json" 30 capture_managed_containers 2>/dev/null && \
      managed_versions_match "${name}" "${expected}"; then
      return 0
    fi
    sleep 3
  done
  failure "${name}_TIMEOUT: managed containers did not converge to the expected Version set within 180 seconds"
  return 1
}

post_reboot_containers_match() {
  jq -e '
    ([.[] | select(.status == "running")] | length) == 1 and
    ([.[] | select(.status == "running")][0].version == "v_1") and
    ([.[] | select(.version == "v_2")] | length) <= 1 and
    all(.[];
      (.version == "v_1" and .status == "running") or
      (.version == "v_2" and .status != "running")
    )
  ' "${RUN_DIR}/$1.json" >/dev/null
}

wait_for_post_reboot_containers() {
  local name="$1"
  local deadline=$(( $(date +%s) + 180 ))
  while (( $(date +%s) < deadline )); do
    if run_product_probe_with_timeout "${name}_PROBE" "${RUN_DIR}/${name}.json" 30 capture_managed_containers 2>/dev/null && \
      post_reboot_containers_match "${name}"; then
      return 0
    fi
    sleep 3
  done
  failure "${name}_TIMEOUT: reconcile did not converge to one running v_1 container within 180 seconds"
  return 1
}

active_caddy_config() {
  ssh_proof_script <<'EOF'
curl --fail --silent --show-error --unix-socket /run/caddy/admin.sock http://localhost/config/apps/http -H 'Host: localhost'
EOF
}

assert_route() {
  local deployment="$1"
  local version="$2"
  local name="$3"
  local route_id route_host route_dial
  if ! run_product_probe_with_timeout "${name}" "${RUN_DIR}/${name}.json" 30 active_caddy_config; then
    failure "${name}_CADDY_FETCH_FAILED: unable to read the active Caddy projection"
    return 1
  fi
  route_id="$(jq -er '[.servers[]?.routes[]? | select((."@id" // "") | startswith("ship/"))][0]."@id"' "${RUN_DIR}/${name}.json")" || {
    failure "${name}_CADDY_ROUTE_INVALID: active Caddy projection has no Ship route"
    return 1
  }
  if ! route_host="$(jq -er '[.servers[]?.routes[]? | select((."@id" // "") | startswith("ship/"))][0].match[0].host[0]' "${RUN_DIR}/${name}.json")"; then
    failure "${name}_CADDY_HOST_INVALID: active route has no host"
    return 1
  fi
  if ! route_dial="$(jq -er '[.servers[]?.routes[]? | select((."@id" // "") | startswith("ship/"))][0].handle[] | select(.handler == "reverse_proxy") | .upstreams[0].dial' "${RUN_DIR}/${name}.json")"; then
    failure "${name}_CADDY_UPSTREAM_INVALID: active route has no reverse proxy upstream"
    return 1
  fi
  if [[ "${route_id}" != "ship/a_slice/${deployment}/${version}/web/web" || "${route_host}" != "${PROOF_SERVER_HOST}" || ! "${route_dial}" =~ ^127\.0\.0\.1:[0-9]+$ ]]; then
    failure "${name}_CADDY_ROUTE_INVALID: active route does not encode the committed Deployment and Version"
    return 1
  fi
}

run_fixture() {
  local inspect_json
  export_client_env
  if ! "${REPO_ROOT}/dist/ship" app create slice >"${RUN_DIR}/app-create.output"; then
    failure "FIXTURE_APP_CREATE_FAILED: app create slice failed"
    return 1
  fi
  if ! inspect_json="$("${REPO_ROOT}/dist/ship" app inspect slice --json)"; then
    failure "FIXTURE_APP_INSPECT_FAILED: app inspect slice --json failed"
    return 1
  fi
  if ! jq -e '.ok == true and .result.id == "a_slice"' <<<"${inspect_json}" >/dev/null; then
    failure "FIXTURE_APP_INSPECT_INVALID: app inspect did not return a_slice"
    return 1
  fi
  if ! ssh_proof cat /var/lib/ship/apps/a_slice/app.json >"${RUN_DIR}/app.json"; then
    failure "FIXTURE_APP_RECORD_FETCH_FAILED: unable to read the strict App record"
    return 1
  fi
  if ! jq -S -e '.result | {id,name,created_at,creator,sponsor}' <<<"${inspect_json}" >"${RUN_DIR}/inspect-app.json" || \
    ! jq -S -e '{id,name,created_at,creator,sponsor}' "${RUN_DIR}/app.json" >"${RUN_DIR}/strict-app.json" || \
    ! cmp -s "${RUN_DIR}/inspect-app.json" "${RUN_DIR}/strict-app.json"; then
    failure "FIXTURE_APP_RECORD_MISMATCH: app inspect disagrees with the strict App record"
    return 1
  fi

  FIXTURE_DIR="${RUN_DIR}/slice-fixture"
  mkdir -p -- "${FIXTURE_DIR}"
  create_fixture_repository "${FIXTURE_DIR}" "rr-mark-1"
  deploy_marker rr-mark-1 "DEPLOY_1" v_1 d_1
  if ! assert_marker rr-mark-1 "DEPLOY_1_SERVING" 180 wait_for_marker; then return 1; fi
  managed_snapshot "DEPLOY_1_CONTAINERS"
  assert_managed_versions "DEPLOY_1_CONTAINERS" '["v_1"]'
  if ! ssh_proof cat /var/lib/ship/apps/a_slice/deployments/d_1.json >"${RUN_DIR}/d_1.before.json"; then
    failure "DEPLOY_1_RECORD_FETCH_FAILED: unable to read d_1"
    return 1
  fi

  replace_marker rr-mark-2
  deploy_marker rr-mark-2 "DEPLOY_2" v_2 d_2
  if ! assert_marker rr-mark-2 "DEPLOY_2_SERVING" 180 wait_for_marker; then return 1; fi
  managed_snapshot "DEPLOY_2_CONTAINERS"
  assert_managed_versions "DEPLOY_2_CONTAINERS" '["v_1","v_2"]'
  V1_CONTAINER="$(jq -er '[.[] | select(.version == "v_1" and .status == "running")][0].id' "${RUN_DIR}/DEPLOY_2_CONTAINERS.json")" || {
    failure "DEPLOY_2_PARENT_CONTAINER_MISSING: v_1 warm parent is not running"
    return 1
  }
  if ! ssh_proof cat /var/lib/ship/apps/a_slice/deployments/d_2.json >"${RUN_DIR}/d_2.before.json"; then
    failure "DEPLOY_2_RECORD_FETCH_FAILED: unable to read d_2"
    return 1
  fi
}

run_rollback() {
  local rollback_json rollback_container
  export_client_env
  if ! run_product_probe_with_timeout "ROLLBACK_COMMAND" "${RUN_DIR}/rollback.output" 600 \
    bash -c 'cd -- "$1" && "$2" rollback --json' _ "${FIXTURE_DIR}" "${REPO_ROOT}/dist/ship"; then
    failure "ROLLBACK_COMMAND_FAILED: rollback did not complete"
    return 1
  fi
  rollback_json="$(tail -n 1 "${RUN_DIR}/rollback.output")"
  if ! jq -e '.ok == true and .result.success == true and .result.version_id == "v_1" and .result.deployment_id == "d_3"' <<<"${rollback_json}" >/dev/null; then
    failure "ROLLBACK_RESULT_INVALID: rollback did not return success for v_1 and d_3"
    return 1
  fi
  if ! ssh_proof cat /var/lib/ship/apps/a_slice/current >"${RUN_DIR}/current-after-rollback" || \
    ! printf '%s\n' d_3 | cmp -s - "${RUN_DIR}/current-after-rollback"; then
    failure "ROLLBACK_CURRENT_INVALID: current does not select d_3"
    return 1
  fi
  if ! ssh_proof cat /var/lib/ship/apps/a_slice/deployments/d_3.json >"${RUN_DIR}/d_3.json"; then
    failure "ROLLBACK_RECORD_FETCH_FAILED: unable to read d_3"
    return 1
  fi
  if ! jq -e '.version == "v_1" and .parent == "d_2" and .reason == "rollback"' "${RUN_DIR}/d_3.json" >/dev/null; then
    failure "ROLLBACK_RECORD_INVALID: d_3 does not select v_1 with parent d_2 and reason rollback"
    return 1
  fi
  if ! cmp -s "${RUN_DIR}/d_1.before.json" <(ssh_proof cat /var/lib/ship/apps/a_slice/deployments/d_1.json) || \
    ! cmp -s "${RUN_DIR}/d_2.before.json" <(ssh_proof cat /var/lib/ship/apps/a_slice/deployments/d_2.json); then
    failure "ROLLBACK_HISTORY_MUTATED: d_1 or d_2 changed during rollback"
    return 1
  fi
  if ! assert_marker rr-mark-1 "ROLLBACK_SERVING" 30 wait_for_short_marker; then return 1; fi
  managed_snapshot "ROLLBACK_CONTAINERS"
  assert_managed_versions "ROLLBACK_CONTAINERS" '["v_1","v_2"]'
  rollback_container="$(jq -er '[.[] | select(.version == "v_1" and .status == "running")][0].id' "${RUN_DIR}/ROLLBACK_CONTAINERS.json")" || {
    failure "ROLLBACK_CURRENT_CONTAINER_MISSING: v_1 is not running after rollback"
    return 1
  }
  if [[ "${rollback_container}" != "${V1_CONTAINER}" ]]; then
    failure "ROLLBACK_CONTAINER_RECREATED: rollback did not reuse the warm v_1 container"
    return 1
  fi
}

hcloud_poweroff() {
  hcloud server poweroff "${PROOF_SERVER_NAME}"
}

hcloud_poweron() {
  hcloud server poweron "${PROOF_SERVER_NAME}"
}

hcloud_status() {
  hcloud server describe "${PROOF_SERVER_NAME}" -o json | jq -er '.status'
}

poll_hcloud_status() {
  local expected="$1"
  local name="$2"
  local deadline_seconds="$3"
  local deadline=$(( $(date +%s) + deadline_seconds ))
  local status
  while (( $(date +%s) < deadline )); do
    if ! run_product_probe_with_timeout "${name}_POLL" "${RUN_DIR}/${name}.status" 30 hcloud_status; then
      failure "${name}_POLL_FAILED: hcloud status probe failed"
      return 1
    fi
    status="$(tail -n 1 "${RUN_DIR}/${name}.status")"
    if [[ "${status}" == "${expected}" ]]; then return 0; fi
    sleep 5
  done
  failure "${name}_TIMEOUT: server did not reach ${expected} within ${deadline_seconds} seconds"
  return 1
}

wait_for_proof_ssh() {
  local deadline=$(( $(date +%s) + 300 ))
  while (( $(date +%s) < deadline )); do
    if run_product_probe_with_timeout "POWER_CYCLE_SSH_POLL" "${RUN_DIR}/power-cycle-ssh.status" 30 ssh_proof true 2>/dev/null; then
      return 0
    fi
    sleep 5
  done
  failure "POWER_CYCLE_SSH_TIMEOUT: pinned SSH did not return within 300 seconds after poweron"
  return 1
}

strict_state_probe() {
  ssh_proof_script <<EOF
set -euo pipefail
[[ "\$(cat /var/lib/ship/apps/a_slice/current)" == d_3 ]]
jq -e '.version == "v_1"' /var/lib/ship/apps/a_slice/deployments/d_3.json >/dev/null
jq -e --arg digest "${V1_DIGEST}" '.id == "v_1" and .image_digest == \$digest' /var/lib/ship/apps/a_slice/versions/v_1/version.json >/dev/null
EOF
}

image_presence_probe() {
  local digest="$1"
  if ssh_proof podman image exists "${digest}"; then
    printf '%s\n' present
  else
    printf '%s\n' absent
  fi
}

power_cycle() {
  if ! run_product_probe_with_timeout "POWER_CYCLE_POWEROFF" "${RUN_DIR}/poweroff.output" 60 hcloud_poweroff; then
    failure "POWER_CYCLE_POWEROFF_FAILED: hcloud did not accept poweroff for the proof server"
    return 1
  fi
  poll_hcloud_status off "POWER_CYCLE_OFF" 120
  if ! run_product_probe_with_timeout "POWER_CYCLE_POWERON" "${RUN_DIR}/poweron.output" 60 hcloud_poweron; then
    failure "POWER_CYCLE_POWERON_FAILED: hcloud did not accept poweron for the proof server"
    return 1
  fi
  wait_for_proof_ssh
}

assert_post_reboot() {
  local inspect_json
  if ! run_product_probe_with_timeout "POST_REBOOT_BARRIER_RESULT" "${RUN_DIR}/barrier-result.output" 30 \
    ssh_proof systemctl show -p Result --value ship-boot-barrier.service; then
    failure "POST_REBOOT_BARRIER_STATUS_FAILED: unable to read the boot barrier result"
    return 1
  fi
  if [[ "$(tail -n 1 "${RUN_DIR}/barrier-result.output")" != success ]]; then
    failure "POST_REBOOT_BARRIER_FAILED: ship-boot-barrier.service did not report Result=success"
    return 1
  fi
  if ! run_product_probe_with_timeout "POST_REBOOT_ROUTES_RESULT" "${RUN_DIR}/routes-result.output" 30 \
    ssh_proof systemctl show -p Result --value ship-routes.service; then
    failure "POST_REBOOT_ROUTES_STATUS_FAILED: unable to read the ship-routes result"
    return 1
  fi
  if [[ "$(tail -n 1 "${RUN_DIR}/routes-result.output")" != success ]]; then
    failure "POST_REBOOT_ROUTES_FAILED: ship-routes.service did not report Result=success"
    return 1
  fi
  if ! wait_for_post_reboot_containers "POST_REBOOT_CONTAINERS"; then return 1; fi
  if ! assert_marker rr-mark-1 "POST_REBOOT_SERVING" 180 wait_for_marker; then return 1; fi
  assert_route d_3 v_1 "POST_REBOOT_ROUTE"

  if ! inspect_json="$("${REPO_ROOT}/dist/ship" app inspect slice --json)"; then
    failure "POST_REBOOT_INSPECT_FAILED: app inspect slice --json failed"
    return 1
  fi
  if ! jq -e '.ok == true and .result.current.deployment == "d_3" and .result.current.version == "v_1" and .result.runtime.running == true and .result.route.host == "slice.push.romanolosada.com"' <<<"${inspect_json}" >/dev/null; then
    failure "POST_REBOOT_INSPECT_INVALID: app inspect disagrees with committed rollback state"
    return 1
  fi
  if ! run_product_probe_with_timeout "POST_REBOOT_STRICT_STATE" "${RUN_DIR}/strict-state.output" 30 strict_state_probe
  then
    failure "POST_REBOOT_STRICT_STATE_INVALID: strict current, Deployment, or Version state disagrees"
    return 1
  fi
  if ! run_product_probe_with_timeout "POST_REBOOT_TIMER_ENABLED" "${RUN_DIR}/timer-enabled.output" 30 \
    ssh_proof systemctl is-enabled ship-reconcile.timer; then
    failure "POST_REBOOT_TIMER_DISABLED: ship-reconcile.timer is not enabled"
    return 1
  fi
  if [[ "$(tail -n 1 "${RUN_DIR}/timer-enabled.output")" != enabled ]]; then
    failure "POST_REBOOT_TIMER_STATE_INVALID: ship-reconcile.timer did not report enabled"
    return 1
  fi
}

assert_retention() {
  managed_snapshot "RETENTION_CONTAINERS"
  assert_managed_versions "RETENTION_CONTAINERS" '["v_4","v_5"]'
  if ! run_product_probe_with_timeout "RETENTION_VERSIONS" "${RUN_DIR}/retention-versions.output" 30 \
    ssh_proof ls /var/lib/ship/apps/a_slice/versions; then
    failure "RETENTION_VERSION_SCAN_FAILED: unable to list retained Version directories"
    return 1
  fi
  sort "${RUN_DIR}/retention-versions.output" >"${RUN_DIR}/retention-versions.sorted"
  if ! printf '%s\n' v_3 v_4 v_5 | cmp -s - "${RUN_DIR}/retention-versions.sorted"; then
    failure "RETENTION_VERSIONS_INVALID: retained Version directories are not exactly v_3, v_4, v_5"
    return 1
  fi
  local digest
  for digest in "${V1_DIGEST}" "${V2_DIGEST}"; do
    if [[ "${digest}" == "${V3_DIGEST}" || "${digest}" == "${V4_DIGEST}" || "${digest}" == "${V5_DIGEST}" ]]; then
      continue
    fi
    if ! run_product_probe_with_timeout "RETENTION_IMAGE" "${RUN_DIR}/retention-image.output" 30 image_presence_probe "${digest}"; then
      failure "RETENTION_IMAGE_PROBE_FAILED: unable to test whether a pruned Version image remains"
      return 1
    fi
    if [[ "$(tail -n 1 "${RUN_DIR}/retention-image.output")" == present ]]; then
      failure "RETENTION_ORPHAN_IMAGE_REMAINS: pruned Version image digest remains in Podman"
      return 1
    fi
  done
  if ! run_product_probe_with_timeout "RETENTION_HISTORY" "${RUN_DIR}/retention-history.output" 30 retention_history_probe; then
    failure "RETENTION_HISTORY_PRUNED: Deployment history is missing or malformed"
    return 1
  fi
}

retention_history_probe() {
  ssh_proof_script <<'EOF'
set -euo pipefail
for id in d_1 d_2 d_3 d_4 d_5 d_6; do
  test -f "/var/lib/ship/apps/a_slice/deployments/${id}.json"
  jq -e --arg id "${id}" '.id == $id' "/var/lib/ship/apps/a_slice/deployments/${id}.json" >/dev/null
done
test "$(find /var/lib/ship/apps/a_slice/deployments -maxdepth 1 -type f -name 'd_*.json' | wc -l | tr -d ' ')" = 6
EOF
}

run_retention_deploys() {
  replace_marker rr-mark-3
  deploy_marker rr-mark-3 "DEPLOY_3" v_3 d_4
  if ! assert_marker rr-mark-3 "DEPLOY_3_SERVING" 180 wait_for_marker; then return 1; fi
  replace_marker rr-mark-4
  deploy_marker rr-mark-4 "DEPLOY_4" v_4 d_5
  if ! assert_marker rr-mark-4 "DEPLOY_4_SERVING" 180 wait_for_marker; then return 1; fi
  replace_marker rr-mark-5
  deploy_marker rr-mark-5 "DEPLOY_5" v_5 d_6
  if ! assert_marker rr-mark-5 "DEPLOY_5_SERVING" 180 wait_for_marker; then return 1; fi
  assert_retention
}

run_real_phase_slice2() {
  local phase="$1"
  shift
  CURRENT_PHASE="${phase}"
  if ! "$@"; then
    capture_diagnostics
    capture_reconcile_diagnostics
    return 1
  fi
}

main() {
  refusal_gate
  run_real_phase_slice2 build build_phase
  run_real_phase_slice2 pre-clean pre_clean_slice2
  run_real_phase_slice2 install-box-artifacts install_box_artifacts
  run_real_phase_slice2 configure-retention configure_retention
  run_real_phase_slice2 install-reconcile-units install_reconcile_units
  run_real_phase_slice2 configure-forced-key configure_forced_key >/dev/null
  run_real_phase_slice2 fixture run_fixture
  run_real_phase_slice2 rollback run_rollback
  run_real_phase_slice2 power-cycle power_cycle
  run_real_phase_slice2 post-reboot assert_post_reboot
  run_real_phase_slice2 retention run_retention_deploys
  printf '%s\n' 'ROLLBACK RECONCILE PASS'
}

main "$@"
