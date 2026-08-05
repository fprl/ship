#!/usr/bin/env bash
set -euo pipefail

# Disposable proof target. Keep these values explicit so the refusal gate is
# auditable before any remote or local state-changing phase starts.
readonly PROOF_SERVER_ID="133872969"
readonly PROOF_SERVER_NAME="ship-proof"
readonly PROOF_SERVER_LABEL_PURPOSE="ship-proof"
readonly PROOF_SERVER_IPV4="128.140.3.159"
readonly PROOF_SERVER_HOST="slice.push.romanolosada.com"
readonly PROOF_SSH_USER="root"
readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPO_ROOT="$(cd -- "${SCRIPT_DIR}/.." && pwd)"
readonly KNOWN_HOSTS_FILE="${SCRIPT_DIR}/ship-proof.known_hosts"
readonly SHIP_TARGET="${PROOF_SSH_USER}@${PROOF_SERVER_IPV4}"
readonly SSHD_SHIP_FRAGMENT="/etc/ssh/sshd_config.d/40-ship.conf"
readonly CADDY_SHIP_CONFIG="/etc/caddy/ship.json"

CURRENT_PHASE="refusal-gate"
DIAGNOSTICS_CAPTURED=0
RUN_DIR=""
PRODUCT_IDENTITY=""
FIXTURE_DIR=""
VERSION_OPERATION=""
DEPLOYMENT_ID=""
VERSION_ID=""
VERSION_ID_2=""
DEPLOYMENT_RECORD=""

failure() {
  printf 'FAIL %s\n' "$1" >&2
  return 1
}

ssh_proof() {
  ssh \
    -q \
    -o BatchMode=yes \
    -o ConnectTimeout=10 \
    -o StrictHostKeyChecking=yes \
    -o UserKnownHostsFile="${KNOWN_HOSTS_FILE}" \
    "${PROOF_SSH_USER}@${PROOF_SERVER_IPV4}" "$@"
}

ssh_product() {
  ssh \
    -q \
    -o BatchMode=yes \
    -o ConnectTimeout=10 \
    -o IdentitiesOnly=yes \
    -o RequestTTY=no \
    -o StrictHostKeyChecking=yes \
    -o UserKnownHostsFile="${KNOWN_HOSTS_FILE}" \
    -i "${PRODUCT_IDENTITY}" \
    "${SHIP_TARGET}" "$@"
}

ssh_proof_script() {
  ssh_proof bash -s -- "$@"
}

ssh_product_script() {
  ssh_product bash -s -- "$@"
}

gateway_probe() {
  printf '%s\n' '{"protocol":1,"request_id":"probe","action":"app.inspect","app":"slice","args":{"name":"slice"},"body_kind":"none","body_bytes":0,"body_sha256":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855","client_version":"integration-probe"}' |
    ssh_product
}

run_product_probe() {
  run_product_probe_with_timeout "$1" "$2" 30 "${@:3}"
}

run_product_probe_with_timeout() {
  local probe_name="$1"
  local output_file="$2"
  local timeout_seconds="$3"
  shift 2
  shift

  ("$@" </dev/null >"${output_file}" 2>"${output_file}.stderr") &
  local probe_pid=$!
  local deadline=$(( $(date +%s) + timeout_seconds ))
  while kill -0 "${probe_pid}" 2>/dev/null; do
    if (( $(date +%s) >= deadline )); then
      kill -TERM "${probe_pid}" 2>/dev/null || true
      sleep 1
      kill -0 "${probe_pid}" 2>/dev/null && kill -KILL "${probe_pid}" 2>/dev/null || true
      wait "${probe_pid}" 2>/dev/null || true
      failure "${probe_name}_TIMEOUT: product-key SSH probe exceeded ${timeout_seconds} seconds"
      return 1
    fi
    sleep 1
  done

  if ! wait "${probe_pid}"; then
    failure "${probe_name}_FAILED: product-key SSH probe failed"
    return 1
  fi
}

capture_diagnostics() {
  local artifact_dir="${SCRIPT_DIR}/.artifacts"
  local stamp
  local entry entry_name

  (( DIAGNOSTICS_CAPTURED == 0 )) || return 0
  DIAGNOSTICS_CAPTURED=1
  stamp="$(date -u +%Y%m%dT%H%M%SZ)"
  artifact_dir="${artifact_dir}/${stamp}"
  mkdir -p -- "${artifact_dir}"

  if [[ -n "${RUN_DIR}" && -d "${RUN_DIR}" ]]; then
    for entry in "${RUN_DIR}"/* "${RUN_DIR}"/.[!.]*; do
      [[ -e "${entry}" ]] || continue
      entry_name="$(basename -- "${entry}")"
      case "${entry_name}" in
        proof-ed25519|proof-ed25519.pub) continue ;;
      esac
      cp -a -- "${entry}" "${artifact_dir}/"
    done
  fi

  ssh_proof journalctl --no-pager -n 200 -u ship.service -u caddy.service \
    >"${artifact_dir}/journals.txt" 2>&1 || true
  ssh_proof journalctl --no-pager -n 200 -u caddy.service \
    >"${artifact_dir}/caddy-journal-tail.txt" 2>&1 || true
  ssh_proof_script <<'EOF' \
    journal="$(journalctl --no-pager -n 300 -u 'ship-op-*' 2>/dev/null || true)"
    if [[ -n "${journal}" ]]; then
      printf "%s\n" "${journal}"
    else
      operation_id="$(find /var/lib/ship/operations -mindepth 1 -maxdepth 1 -type d -printf "%T@ %f\n" 2>/dev/null | sort -nr | grep -o 'op_[^ ]*' | head -n 1)"
      if [[ -n "${operation_id}" ]]; then
        journalctl --no-pager -n 300 -u "ship-op-${operation_id}.service"
      else
        echo "no ship-op operation found"
      fi
    fi
EOF
    >"${artifact_dir}/latest-ship-op-journal.txt" 2>&1 || true
  ssh_proof podman ps --all --no-trunc \
    >"${artifact_dir}/podman-ps.txt" 2>&1 || true
  ssh_proof ls -laR /var/lib/ship \
    | sed -E 's/(ssh-(rsa|ed25519)|ecdsa-[^[:space:]]+|SHA256:[A-Za-z0-9+/=]+|[A-Za-z0-9+/]{30,}={0,2})/[REDACTED]/g' \
    >"${artifact_dir}/ship-state.txt" 2>&1 || true
  ssh_proof journalctl --no-pager -n 100 -u sshd -u ssh -t sshd \
    | sed -E 's/(ssh-(rsa|ed25519)|ecdsa-[^[:space:]]+|SHA256:[A-Za-z0-9+/=]+|[A-Za-z0-9+/]{30,}={0,2})/[REDACTED]/g' \
    >"${artifact_dir}/sshd-auth-journal.txt" 2>&1 || true
  ssh_proof_script <<'EOF' \
    >"${artifact_dir}/podman-auto-update-state.txt" 2>&1 || true
for unit in podman-auto-update.timer podman-auto-update.service; do
  printf '%s: ' "${unit}"
  systemctl is-enabled "${unit}" 2>&1 || true
done
EOF
  ssh_proof_script <<'EOF' \
    >"${artifact_dir}/sshd-authorized-keys.txt" 2>&1 || true
sshd -T | grep -i authorizedkeysfile
EOF
  ssh_proof_script <<'EOF' \
    | sed -E 's/("(password|secret|token|private_key|bearer)"[[:space:]]*:[[:space:]]*")[^"]*/\1[REDACTED]/Ig' \
    >"${artifact_dir}/caddy-http-config.json" 2>&1 || true
    curl --fail --silent --show-error --unix-socket /run/caddy/admin.sock http://localhost/config/apps/http -H 'Host: localhost'
EOF
}

on_failure() {
  local status=$?
  capture_diagnostics
  exit "${status}"
}
trap on_failure ERR

cleanup_run_dir() {
  if [[ -n "${RUN_DIR}" && -d "${RUN_DIR}" ]]; then
    rm -rf -- "${RUN_DIR}"
  fi
}
trap cleanup_run_dir EXIT

refusal_gate() {
  local server_json server_id server_name server_label server_ipv4

  if ! server_json="$(hcloud server describe "${PROOF_SERVER_NAME}" -o json 2>/dev/null)"; then
    failure "REFUSAL_SERVER_LOOKUP_FAILED: cannot describe ${PROOF_SERVER_NAME}"
    return 1
  fi
  if ! server_id="$(jq -er '.id | tostring' <<<"${server_json}")"; then
    failure "REFUSAL_SERVER_RESPONSE_INVALID: missing server ID"
    return 1
  fi
  if ! server_name="$(jq -er '.name' <<<"${server_json}")"; then
    failure "REFUSAL_SERVER_RESPONSE_INVALID: missing server name"
    return 1
  fi
  if ! server_label="$(jq -er '.labels.purpose' <<<"${server_json}")"; then
    failure "REFUSAL_SERVER_RESPONSE_INVALID: missing purpose label"
    return 1
  fi
  if ! server_ipv4="$(jq -er '.public_net.ipv4.ip' <<<"${server_json}")"; then
    failure "REFUSAL_SERVER_RESPONSE_INVALID: missing IPv4 address"
    return 1
  fi

  if [[ "${server_id}" != "${PROOF_SERVER_ID}" ]]; then
    failure "REFUSAL_SERVER_ID_MISMATCH: expected ${PROOF_SERVER_ID}, got ${server_id}"
    return 1
  fi
  if [[ "${server_name}" != "${PROOF_SERVER_NAME}" ]]; then
    failure "REFUSAL_SERVER_NAME_MISMATCH: expected ${PROOF_SERVER_NAME}, got ${server_name}"
    return 1
  fi
  if [[ "${server_label}" != "${PROOF_SERVER_LABEL_PURPOSE}" ]]; then
    failure "REFUSAL_SERVER_LABEL_MISMATCH: expected purpose=${PROOF_SERVER_LABEL_PURPOSE}, got ${server_label}"
    return 1
  fi
  if [[ "${server_ipv4}" != "${PROOF_SERVER_IPV4}" ]]; then
    failure "REFUSAL_SERVER_IPV4_MISMATCH: expected ${PROOF_SERVER_IPV4}, got ${server_ipv4}"
    return 1
  fi

  if ! dig +short A "${PROOF_SERVER_HOST}" | awk -v expected="${PROOF_SERVER_IPV4}" '$1 == expected { found = 1 } END { exit(found ? 0 : 1) }'; then
    failure "REFUSAL_DNS_MISMATCH: ${PROOF_SERVER_HOST} does not resolve to ${PROOF_SERVER_IPV4}"
    return 1
  fi
  if [[ ! -s "${KNOWN_HOSTS_FILE}" ]]; then
    failure "REFUSAL_PINNED_HOST_KEY_MISSING: ${KNOWN_HOSTS_FILE}"
    return 1
  fi
  if ! ssh_proof true >/dev/null 2>&1; then
    failure "REFUSAL_SSH_PINNING_FAILED: pinned SSH connectivity check failed"
    return 1
  fi
}

pre_clean() {
  if ! ssh_proof_script <<'EOF'; then
podman ps -aq --filter label=ship.managed=true | xargs -r podman rm -f
EOF
    failure "PRE_CLEAN_FAILED: unable to remove Ship-managed containers"
    return 1
  fi
  if ! ssh_proof_script <<'EOF'; then
set -euo pipefail
systemctl unmask podman-auto-update.timer podman-auto-update.service >/dev/null 2>&1 || true
systemctl disable --now ship-reconcile.timer ship-reconcile.service ship-routes.service ship-boot-barrier.service >/dev/null 2>&1 || true
rm -f -- \
  /etc/systemd/system/ship-boot-barrier.service \
  /etc/systemd/system/ship-routes.service \
  /etc/systemd/system/ship-reconcile.service \
  /etc/systemd/system/ship-reconcile.timer \
  /etc/systemd/system/podman-restart.service.d/99-ship-boot-barrier.conf \
  /etc/systemd/system/caddy.service.d/98-ship-boot-barrier.conf \
  /etc/systemd/system/caddy.service.d/99-ship-proof.conf
systemctl daemon-reload
EOF
    failure "PRE_CLEAN_FAILED: unable to remove Ship-owned proof state"
    return 1
  fi
  if ! ssh_proof rm -f -- /usr/local/bin/ship /etc/ship/authorized_keys /etc/ship/box.toml "${SSHD_SHIP_FRAGMENT}" "${CADDY_SHIP_CONFIG}"; then
    failure "PRE_CLEAN_FAILED: unable to remove Ship-owned proof state"
    return 1
  fi
  if ! ssh_proof_script <<'EOF'; then
systemctl restart caddy.service
EOF
    failure "PRE_CLEAN_CADDY_RESTORE_FAILED: unable to restore and restart stock Caddy configuration"
    return 1
  fi
  local sshd_status
  if ssh_proof_script <<'EOF'
if sshd -t; then
  :
else
  exit 42
fi
if systemctl cat ssh.service >/dev/null 2>&1; then
  systemctl reload ssh
elif systemctl cat sshd.service >/dev/null 2>&1; then
  systemctl reload sshd
else
  exit 43
fi
EOF
  then
    :
  else
    sshd_status=$?
    case "${sshd_status}" in
      42) failure "PRE_CLEAN_SSHD_CONFIG_INVALID: effective sshd configuration failed validation after removing Ship fragment" ;;
      43) failure "PRE_CLEAN_SSHD_UNIT_MISSING: neither ssh.service nor sshd.service exists" ;;
      *) failure "PRE_CLEAN_SSHD_RELOAD_FAILED: unable to safely reload sshd after removing Ship fragment" ;;
    esac
    return 1
  fi
  if ! ssh_proof rm -rf -- /var/lib/ship; then
    failure "PRE_CLEAN_FAILED: unable to remove Ship-owned proof state"
    return 1
  fi
}

install_box_artifacts() {
  if [[ ! -x "${REPO_ROOT}/dist/ship-linux-amd64" ]]; then
    failure "INSTALL_BOX_BINARY_MISSING: dist/ship-linux-amd64 is not executable"
    return 1
  fi
  if ! scp \
    -q \
    -o BatchMode=yes \
    -o ConnectTimeout=10 \
    -o StrictHostKeyChecking=yes \
    -o UserKnownHostsFile="${KNOWN_HOSTS_FILE}" \
    "${REPO_ROOT}/dist/ship-linux-amd64" "${SHIP_TARGET}:/usr/local/bin/ship"; then
    failure "INSTALL_BOX_COPY_FAILED: unable to copy the box binary"
    return 1
  fi
  if ! ssh_proof_script <<'EOF'; then
chown root:root /usr/local/bin/ship && chmod 0755 /usr/local/bin/ship && mkdir -p /etc/ship /var/lib/ship && chown root:root /etc/ship /var/lib/ship && chmod 0700 /etc/ship /var/lib/ship
EOF
    failure "INSTALL_BOX_PERMISSIONS_FAILED: unable to install Ship directories"
    return 1
  fi
  if ! ssh_proof_script <<'EOF'; then
umask 077
cat > /etc/ship/box.toml <<'CONFIG'
storage_root = "/var/lib/ship"
domain = "push.romanolosada.com"

# retention defaults apply; per-test values are set by a later wave

[edge]
admin_socket = "/run/caddy/admin.sock"
CONFIG
chown root:root /etc/ship/box.toml && chmod 0600 /etc/ship/box.toml
EOF
    failure "INSTALL_BOX_CONFIG_FAILED: unable to install /etc/ship/box.toml"
    return 1
  fi

  if ! ssh_proof_script <<'EOF'
set -euo pipefail
    # No distro job may prune images retained Versions reference.
    systemctl mask --now podman-auto-update.timer podman-auto-update.service
    install -d -m 0755 /etc/systemd/system/caddy.service.d
    install -d -m 0700 /run/caddy
    umask 077
    cat > /etc/caddy/ship.json <<"CADDY_CONFIG"
{"admin":{"listen":"unix//run/caddy/admin.sock","origins":["localhost","127.0.0.1"]},"apps":{"http":{"servers":{"ship":{"listen":[":443"],"routes":[]}}}}}
CADDY_CONFIG
    cat > /etc/systemd/system/caddy.service.d/99-ship-proof.conf <<"CADDY_DROPIN"
[Service]
ExecStart=
ExecStart=/usr/bin/caddy run --environ --config /etc/caddy/ship.json
RuntimeDirectory=caddy
RuntimeDirectoryMode=0700
ExecStartPost=/bin/sh -c "chmod 0600 /run/caddy/admin.sock"
CADDY_DROPIN
    chown root:caddy /etc/caddy/ship.json
    chown root:root /etc/systemd/system/caddy.service.d/99-ship-proof.conf
    chmod 0640 /etc/caddy/ship.json
    chmod 0644 /etc/systemd/system/caddy.service.d/99-ship-proof.conf
    caddy validate --config /etc/caddy/ship.json
    systemctl daemon-reload
    systemctl restart caddy.service
    for attempt in $(seq 1 30); do
      [[ -S /run/caddy/admin.sock ]] && curl --fail --silent --show-error --unix-socket /run/caddy/admin.sock http://localhost/config/ -H 'Host: localhost' >/dev/null && break
      sleep 1
    done
    [[ -S /run/caddy/admin.sock ]]
    [[ "$(stat -c %a /run/caddy/admin.sock)" == 600 ]]
EOF
  then
    failure "INSTALL_CADDY_FAILED: unable to validate, restart, or verify Ship Caddy admin socket"
    return 1
  fi

  if ssh_proof_script <<EOF
mkdir -p /etc/ssh/sshd_config.d
printf '%s\\n' 'AuthorizedKeysFile .ssh/authorized_keys .ssh/authorized_keys2 /etc/ship/authorized_keys' > '${SSHD_SHIP_FRAGMENT}'
chmod 0644 '${SSHD_SHIP_FRAGMENT}'
if sshd -t; then
  :
else
  rm -f -- '${SSHD_SHIP_FRAGMENT}' || exit 42
  exit 41
fi
if systemctl cat ssh.service >/dev/null 2>&1; then
  systemctl reload ssh
elif systemctl cat sshd.service >/dev/null 2>&1; then
  systemctl reload sshd
else
  exit 43
fi
EOF
  then
    :
  else
    sshd_status=$?
    case "${sshd_status}" in
      41) failure "INSTALL_SSHD_CONFIG_INVALID: sshd rejected Ship authorized-keys fragment; fragment removed" ;;
      42) failure "INSTALL_SSHD_FRAGMENT_CLEANUP_FAILED: sshd validation failed and Ship fragment could not be removed" ;;
      43) failure "INSTALL_SSHD_UNIT_MISSING: neither ssh.service nor sshd.service exists" ;;
      *) failure "INSTALL_SSHD_RELOAD_FAILED: unable to safely reload sshd after installing Ship authorized-keys fragment" ;;
    esac
    return 1
  fi
  if ! ssh_proof true >/dev/null 2>&1; then
    failure "INSTALL_BREAK_GLASS_LOST: human root key no longer works after sshd reload"
    return 1
  fi

  local unknown_output unknown_status
  if unknown_output="$(ssh_proof ship _integration_unknown 2>&1)"; then
    unknown_status=0
  else
    unknown_status=$?
  fi
  if [[ -z "${unknown_output}" ]]; then
    failure "INSTALL_BOX_UNKNOWN_COMMAND_EMPTY: box binary produced no controlled response"
    return 1
  fi
  if (( unknown_status == 255 )); then
    failure "INSTALL_BOX_UNKNOWN_COMMAND_TRANSPORT: unknown-command check lost SSH transport"
    return 1
  fi
}

configure_forced_key() {
  mkdir -p -- "${SCRIPT_DIR}/.artifacts"
  RUN_DIR="$(mktemp -d "${SCRIPT_DIR}/.artifacts/run.XXXXXX")"
  chmod 0700 "${RUN_DIR}"
  PRODUCT_IDENTITY="${RUN_DIR}/proof-ed25519"
  if ! ssh-keygen -q -t ed25519 -N '' -f "${PRODUCT_IDENTITY}" >/dev/null 2>&1; then
    failure "CONFIGURE_KEYGEN_FAILED: unable to create disposable proof identity"
    return 1
  fi
  chmod 0600 "${PRODUCT_IDENTITY}" "${PRODUCT_IDENTITY}.pub"

  if ! ssh_proof ship _bootstrap proof <"${PRODUCT_IDENTITY}.pub"; then
    failure "CONFIGURE_BOOTSTRAP_FAILED: box rejected _bootstrap proof"
    return 1
  fi

  local gateway_output
  if ! run_product_probe "CONFIGURE_GATEWAY" "${RUN_DIR}/gateway-output" gateway_probe; then
    return 1
  fi
  gateway_output="$(<"${RUN_DIR}/gateway-output")"
  if [[ -z "${gateway_output}" ]] ||
    [[ "$(wc -l <"${RUN_DIR}/gateway-output")" -ne 1 ]] ||
    ! jq -e '.protocol == 1' "${RUN_DIR}/gateway-output" >/dev/null; then
    failure "CONFIGURE_GATEWAY_INVALID: gateway did not return one protocol response line"
    return 1
  fi

  if ! ssh_proof rm -f -- /root/ship-escape-marker >/dev/null 2>&1; then
    failure "CONFIGURE_ESCAPE_MARKER_PREP_FAILED: unable to clear restrict probe marker"
    return 1
  fi
  local restrict_status
  if ssh_product touch /root/ship-escape-marker \
    >"${RUN_DIR}/restrict-output" 2>"${RUN_DIR}/restrict-output.stderr"; then
    restrict_status=0
  else
    restrict_status=$?
  fi
  if (( restrict_status == 0 )); then
    failure "CONFIGURE_RESTRICT_COMMAND_ACCEPTED: arbitrary remote command was not refused"
    return 1
  fi
  if ! grep -Fq 'ship: only git-receive-pack and the gateway protocol are permitted' \
    "${RUN_DIR}/restrict-output.stderr"; then
    failure "CONFIGURE_RESTRICT_COMMAND_REFUSAL_MISSING: arbitrary remote command did not return the refusal"
    return 1
  fi
  if ! ssh_proof test ! -e /root/ship-escape-marker >/dev/null 2>&1; then
    failure "CONFIGURE_RESTRICT_COMMAND_ESCAPED: product key must not execute arbitrary commands; arbitrary command created the escape marker"
    return 1
  fi
  if ! ssh_proof true >/dev/null 2>&1; then
    failure "CONFIGURE_BREAK_GLASS_LOST: human root key no longer works"
    return 1
  fi
}

production_curl() {
  local probe_name="$1" deadline body status
  body="${RUN_DIR}/${probe_name}-body"
  deadline=$(( $(date +%s) + 120 ))
  while (( $(date +%s) < deadline )); do
    status="$(curl --silent --show-error --max-time 10 -o "${body}" -w '%{http_code}' "https://${PROOF_SERVER_HOST}/" 2>"${body}.stderr" || true)"
    if [[ "${status}" == 200 ]] && grep -Fq 'ship-slice-ok' "${body}"; then return 0; fi
    sleep 5
  done
  failure "${probe_name}_SERVING_FAILED: HTTPS did not return marker with HTTP 200 within 120 seconds"
  return 1
}


export_client_env() {
  export SHIP_TARGET SHIP_KNOWN_HOSTS="${KNOWN_HOSTS_FILE}" SHIP_IDENTITY="${PRODUCT_IDENTITY}"
}

create_fixture_repository() {
  local fixture_dir="$1"
  local marker="$2"

  (cd -- "${fixture_dir}" &&
    git init -q &&
    git config user.name "Ship proof" &&
    git config user.email "ship-proof@example.invalid" &&
    printf '%s\n' 'FROM docker.io/library/python:3-alpine' 'COPY server.py /server.py' 'EXPOSE 8000' 'CMD ["python", "/server.py"]' >Dockerfile &&
    printf '%s\n' 'from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer' '' 'class Handler(BaseHTTPRequestHandler):' '    timeout = 10' '' '    def _handle(self, head):' '        if self.path == "/":' '            body = b"placeholder"' '        elif self.path == "/up":' '            body = b"ok"' '        else:' '            self.send_response(404)' '            self.send_header("Content-Length", "0")' '            self.end_headers()' '            return' '        self.send_response(200)' '        self.send_header("Content-Length", str(len(body)))' '        self.end_headers()' '        if not head:' '            self.wfile.write(body)' '' '    def do_GET(self):' '        self._handle(False)' '' '    def do_HEAD(self):' '        self._handle(True)' '' 'class FixtureHTTPServer(ThreadingHTTPServer):' '    daemon_threads = True' '' 'FixtureHTTPServer(("0.0.0.0", 8000), Handler).serve_forever()' >server.py &&
    printf '%s\n' 'app = "slice"' 'box = "ship-proof"' '' '[processes]' 'web = { healthcheck = { http = "/up" } }' >app.toml &&
    printf '%s\n' 'secret.txt' >.dockerignore &&
    printf '%s\n' 'never-ships' >secret.txt &&
    git add Dockerfile server.py app.toml .dockerignore secret.txt &&
    git commit -q -m 'fixture baseline' &&
    sed -i.bak "s/body = b\"placeholder\"/body = b\"${marker}\"/" server.py &&
    rm -f -- server.py.bak &&
    printf '%s\n' 'fixture notes' >notes.txt)
}
