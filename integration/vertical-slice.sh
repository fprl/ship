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
readonly CADDY_SHIP_DROPIN="/etc/systemd/system/caddy.service.d/99-ship-proof.conf"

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
  ssh_proof 'journal="$(journalctl --no-pager -n 300 -u '\''ship-op-*'\'' 2>/dev/null || true)"; if [[ -n "${journal}" ]]; then printf "%s\n" "${journal}"; else operation_id="$(find /var/lib/ship/operations -mindepth 1 -maxdepth 1 -type d -printf "%T@ %f\n" 2>/dev/null | sort -nr | grep -o '\''op_[^ ]*'\'' | head -n 1)"; if [[ -n "${operation_id}" ]]; then journalctl --no-pager -n 300 -u "ship-op-${operation_id}.service"; else echo "no ship-op operation found"; fi; fi' \
    >"${artifact_dir}/latest-ship-op-journal.txt" 2>&1 || true
  ssh_proof podman ps --all --no-trunc \
    >"${artifact_dir}/podman-ps.txt" 2>&1 || true
  ssh_proof ls -laR /var/lib/ship \
    | sed -E 's/(ssh-(rsa|ed25519)|ecdsa-[^[:space:]]+|SHA256:[A-Za-z0-9+/=]+|[A-Za-z0-9+/]{30,}={0,2})/[REDACTED]/g' \
    >"${artifact_dir}/ship-state.txt" 2>&1 || true
  ssh_proof journalctl --no-pager -n 100 -u sshd -u ssh -t sshd \
    | sed -E 's/(ssh-(rsa|ed25519)|ecdsa-[^[:space:]]+|SHA256:[A-Za-z0-9+/=]+|[A-Za-z0-9+/]{30,}={0,2})/[REDACTED]/g' \
    >"${artifact_dir}/sshd-auth-journal.txt" 2>&1 || true
  ssh_proof 'sshd -T | grep -i authorizedkeysfile' \
    >"${artifact_dir}/sshd-authorized-keys.txt" 2>&1 || true
  ssh_proof bash -s <<'EOF' \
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

pre_clean() {
  if ! ssh_proof 'podman ps -aq --filter label=ship.managed=true | xargs -r podman rm -f'; then
    failure "PRE_CLEAN_FAILED: unable to remove Ship-managed containers"
    return 1
  fi
  if ! ssh_proof rm -f -- /usr/local/bin/ship /etc/ship/authorized_keys /etc/ship/box.toml "${SSHD_SHIP_FRAGMENT}" "${CADDY_SHIP_CONFIG}" "${CADDY_SHIP_DROPIN}"; then
    failure "PRE_CLEAN_FAILED: unable to remove Ship-owned proof state"
    return 1
  fi
  if ! ssh_proof 'systemctl daemon-reload && systemctl restart caddy.service'; then
    failure "PRE_CLEAN_CADDY_RESTORE_FAILED: unable to restore and restart stock Caddy configuration"
    return 1
  fi
  local sshd_status
  if ssh_proof 'set -eu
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
fi'; then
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
  if ! ssh_proof 'chown root:root /usr/local/bin/ship && chmod 0755 /usr/local/bin/ship && mkdir -p /etc/ship /var/lib/ship && chown root:root /etc/ship /var/lib/ship && chmod 0700 /etc/ship /var/lib/ship'; then
    failure "INSTALL_BOX_PERMISSIONS_FAILED: unable to install Ship directories"
    return 1
  fi
  if ! ssh_proof 'umask 077; printf "%s\n" "storage_root = \"/var/lib/ship\"" "domain = \"push.romanolosada.com\"" "" "[edge]" "admin_socket = \"/run/caddy/admin.sock\"" > /etc/ship/box.toml && chown root:root /etc/ship/box.toml && chmod 0600 /etc/ship/box.toml'; then
    failure "INSTALL_BOX_CONFIG_FAILED: unable to install /etc/ship/box.toml"
    return 1
  fi

  if ! ssh_proof bash -s <<'EOF'
set -euo pipefail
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

  if ssh_proof "set -eu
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
fi"; then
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
  if ! run_product_probe "CONFIGURE_GATEWAY" "${RUN_DIR}/gateway-output" ssh_product; then
    return 1
  fi
  gateway_output="$(<"${RUN_DIR}/gateway-output")"
  if [[ -z "${gateway_output}" ]]; then
    failure "CONFIGURE_GATEWAY_EMPTY: gateway returned no protocol response"
    return 1
  fi

  if ! ssh_proof rm -f -- /root/ship-escape-marker >/dev/null 2>&1; then
    failure "CONFIGURE_ESCAPE_MARKER_PREP_FAILED: unable to clear restrict probe marker"
    return 1
  fi
  if ! run_product_probe "CONFIGURE_RESTRICT_COMMAND" "${RUN_DIR}/restrict-output" \
    ssh_product 'touch /root/ship-escape-marker'; then
    return 1
  fi
  if ! grep -Fq '"protocol":1' "${RUN_DIR}/restrict-output"; then
    failure "CONFIGURE_RESTRICT_COMMAND_NOT_CAPTURED: arbitrary command did not return a protocol envelope"
    return 1
  fi
  if ! ssh_proof test '!' -e /root/ship-escape-marker >/dev/null 2>&1; then
    failure "CONFIGURE_RESTRICT_COMMAND_ESCAPED: product key must not execute arbitrary commands; arbitrary command created the escape marker"
    return 1
  fi
  if ! ssh_proof true >/dev/null 2>&1; then
    failure "CONFIGURE_BREAK_GLASS_LOST: human root key no longer works"
    return 1
  fi
}

run_slice() {
  local inspect_json box_json
  export SHIP_TARGET SHIP_KNOWN_HOSTS="${KNOWN_HOSTS_FILE}" SHIP_IDENTITY="${PRODUCT_IDENTITY}"

  if ! "${REPO_ROOT}/dist/ship" app create slice; then
    failure "RUN_SLICE_APP_CREATE_FAILED: app create slice failed"
    return 1
  fi
  if "${REPO_ROOT}/dist/ship" app create slice >/dev/null 2>&1; then
    failure "RUN_SLICE_APP_DUPLICATE_ACCEPTED: second app create succeeded"
    return 1
  fi
  if ! inspect_json="$("${REPO_ROOT}/dist/ship" app inspect slice --json)"; then
    failure "RUN_SLICE_APP_INSPECT_FAILED: app inspect slice --json failed"
    return 1
  fi
  if ! jq -e . >/dev/null 2>&1 <<<"${inspect_json}"; then
    failure "RUN_SLICE_APP_INSPECT_INVALID_JSON: app inspect output is not JSON"
    return 1
  fi
  if ! box_json="$(ssh_proof cat /var/lib/ship/apps/a_slice/app.json)"; then
    failure "RUN_SLICE_APP_RECORD_FETCH_FAILED: unable to fetch strict App record"
    return 1
  fi
  if ! jq -e '.ok == true and .result.id == "a_slice"' <<<"${inspect_json}" >/dev/null; then
    failure "RUN_SLICE_APP_INSPECT_INVALID_RESULT: inspect output is not a successful slice App"
    return 1
  fi
  if ! jq -S -e '.result | {id,name,created_at,creator,sponsor}' <<<"${inspect_json}" >"${RUN_DIR}/inspect.json" || \
    ! jq -S -e '{id,name,created_at,creator,sponsor}' <<<"${box_json}" >"${RUN_DIR}/box-app.json" || \
    ! cmp -s "${RUN_DIR}/inspect.json" "${RUN_DIR}/box-app.json"; then
    failure "RUN_SLICE_APP_RECORD_MISMATCH: inspect output disagrees with strict App record"
    return 1
  fi

  run_slice_version
}

fixture_version_create() {
  (cd -- "${FIXTURE_DIR}" && "${REPO_ROOT}/dist/ship" version create --json)
}

fixture_operation_inspect() {
  "${REPO_ROOT}/dist/ship" operation inspect "${VERSION_OPERATION}" --json
}

fixture_missing_operation() {
  local status
  if "${REPO_ROOT}/dist/ship" operation inspect op_doesnotexist --json; then status=0; else status=$?; fi
  printf '%s\n' "${status}" >"${RUN_DIR}/missing-operation-status"
}

run_slice_version() {
  local version_json version_id_1 version_id_2 digest_1 digest_2
  local version_record_1 image_projection missing_status
  FIXTURE_DIR="${RUN_DIR}/slice-fixture"
  mkdir -p -- "${FIXTURE_DIR}"
  (cd -- "${FIXTURE_DIR}" &&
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
    sed -i.bak 's/body = b"placeholder"/body = b"ship-slice-ok"/' server.py &&
    rm -f -- server.py.bak &&
    printf '%s\n' 'fixture notes' >notes.txt)

  if ! run_product_probe_with_timeout "RUN_SLICE_VERSION_CREATE_1" "${RUN_DIR}/version-create-1-output" 600 fixture_version_create; then return 1; fi
  version_json="$(tail -n 1 "${RUN_DIR}/version-create-1-output")"
  if ! jq -e '.ok == true and .result.success == true and (.result.version_id | test("^v_[1-9][0-9]*$")) and (.result.image_digest | test("^sha256:[0-9a-f]{64}$"))' <<<"${version_json}" >/dev/null; then
    failure "RUN_SLICE_VERSION_CREATE_INVALID: version create did not return a successful operation result"; return 1
  fi
  VERSION_OPERATION="$(jq -er '.result.operation' <<<"${version_json}")"
  version_id_1="$(jq -er '.result.version_id' <<<"${version_json}")"
  digest_1="$(jq -er '.result.image_digest' <<<"${version_json}")"
  [[ "${version_id_1}" == v_1 ]] || { failure "RUN_SLICE_VERSION_ID_1_INVALID: expected v_1, got ${version_id_1}"; return 1; }
  if ! run_product_probe_with_timeout "RUN_SLICE_OPERATION_INSPECT_SUCCESS" "${RUN_DIR}/operation-inspect-output" 600 fixture_operation_inspect; then return 1; fi
  if ! jq -e '.ok == true and .result.success == true and .result.version_id == "v_1" and (.result.image_digest | test("^sha256:[0-9a-f]{64}$"))' < <(tail -n 1 "${RUN_DIR}/operation-inspect-output") >/dev/null; then
    failure "RUN_SLICE_OPERATION_INSPECT_INVALID: operation inspect did not reproduce the successful Version result"; return 1
  fi

  version_record_1="${RUN_DIR}/version-1.json"
  if ! ssh_proof cat "/var/lib/ship/apps/a_slice/versions/${version_id_1}/version.json" >"${version_record_1}"; then failure "RUN_SLICE_VERSION_RECORD_FETCH_FAILED: unable to fetch v_1 record"; return 1; fi
  image_projection="$(ssh_proof cat "/var/lib/ship/apps/a_slice/versions/${version_id_1}/image")"
  if [[ "${image_projection}" != "${digest_1}" ]] || ! jq -e --arg d "${digest_1}" '.image_digest == $d and .process.name == "web" and .process.port == 8000 and .process.healthcheck_http == "/up" and .vars == {} and .routes[0].host == "slice.push.romanolosada.com" and .routes[0].path == "/" and .routes[0].process == "web"' "${version_record_1}" >/dev/null; then
    failure "RUN_SLICE_VERSION_RECORD_MISMATCH: v_1 record, image projection, or resolved manifest disagrees"; return 1
  fi
  if ! ssh_proof podman image exists "${digest_1}"; then failure "RUN_SLICE_VERSION_IMAGE_MISSING: Podman cannot resolve v_1 digest"; return 1; fi

  if ! run_product_probe_with_timeout "RUN_SLICE_VERSION_CREATE_2" "${RUN_DIR}/version-create-2-output" 600 fixture_version_create; then return 1; fi
  version_json="$(tail -n 1 "${RUN_DIR}/version-create-2-output")"
  if ! jq -e '.ok == true and .result.success == true' <<<"${version_json}" >/dev/null; then failure "RUN_SLICE_VERSION_CREATE_2_FAILED: second unchanged version create did not succeed"; return 1; fi
  version_id_2="$(jq -er '.result.version_id' <<<"${version_json}")"
  digest_2="$(jq -er '.result.image_digest' <<<"${version_json}")"
  [[ "${version_id_2}" == v_2 ]] || { failure "RUN_SLICE_VERSION_ID_2_INVALID: expected v_2, got ${version_id_2}"; return 1; }
  [[ "${digest_2}" == "${digest_1}" ]] || { failure "RUN_SLICE_VERSION_DIGEST_CHANGED: unchanged source produced a different image digest"; return 1; }
  if ! cmp -s "${version_record_1}" <(ssh_proof cat "/var/lib/ship/apps/a_slice/versions/${version_id_1}/version.json"); then failure "RUN_SLICE_VERSION_IMMUTABLE_RECORD_CHANGED: v_1 record changed after v_2 publication"; return 1; fi

  local source_tree_1
  source_tree_1="$(jq -er '.source_tree' "${version_record_1}")"
  if ! ssh_proof cat /var/lib/ship/apps/a_slice/versions/v_2/version.json >"${RUN_DIR}/version-2.json" || ! jq -e --arg t "${source_tree_1}" --arg d "${digest_1}" '.source_tree == $t and .image_digest == $d' "${RUN_DIR}/version-2.json" >/dev/null; then failure "RUN_SLICE_VERSION_REPLAY_MISMATCH: unchanged source did not replay the same tree and image"; return 1; fi

  if ! run_product_probe_with_timeout "RUN_SLICE_OPERATION_NOT_FOUND" "${RUN_DIR}/missing-operation-output" 30 fixture_missing_operation; then return 1; fi
  missing_status="$(<"${RUN_DIR}/missing-operation-status")"
  if (( missing_status == 0 )) || ! jq -e '.ok == false and .error.code == "not_found"' < <(tail -n 1 "${RUN_DIR}/missing-operation-output") >/dev/null; then failure "RUN_SLICE_OPERATION_NOT_FOUND_NOT_REPORTED: missing operation did not return named not_found envelope"; return 1; fi
}

run_slice_deploy() {
  local deploy_json active_http route_count route_id route_identity route_host route_dial
  local container_ids container_id container_json version_record spec_digest inspect_json
  export SHIP_TARGET SHIP_KNOWN_HOSTS="${KNOWN_HOSTS_FILE}" SHIP_IDENTITY="${PRODUCT_IDENTITY}"

  if ! run_product_probe_with_timeout "RUN_SLICE_DEPLOY" "${RUN_DIR}/deploy-1-output" 600 \
    bash -c 'cd -- "$1" && "$2" deploy --json' _ "${FIXTURE_DIR}" "${REPO_ROOT}/dist/ship"; then return 1; fi
  deploy_json="$(tail -n 1 "${RUN_DIR}/deploy-1-output")"
  if ! jq -e '.ok == true and .result.success == true and (.result.version_id | test("^v_[1-9][0-9]*$")) and (.result.deployment_id | test("^d_[1-9][0-9]*$"))' <<<"${deploy_json}" >/dev/null; then
    failure "RUN_SLICE_DEPLOY_INVALID: deploy did not return a successful Version and Deployment"; return 1
  fi
  VERSION_ID="$(jq -er '.result.version_id' <<<"${deploy_json}")"
  DEPLOYMENT_ID="$(jq -er '.result.deployment_id' <<<"${deploy_json}")"
  VERSION_OPERATION="$(jq -er '.result.operation // .result.operation_id' <<<"${deploy_json}")"
  [[ "${VERSION_ID}" == v_3 ]] || { failure "RUN_SLICE_DEPLOY_VERSION_INVALID: expected v_3, got ${VERSION_ID}"; return 1; }
  [[ "${DEPLOYMENT_ID}" == d_1 ]] || { failure "RUN_SLICE_DEPLOYMENT_ID_INVALID: expected d_1, got ${DEPLOYMENT_ID}"; return 1; }

  if ! ssh_proof cat /var/lib/ship/apps/a_slice/current >"${RUN_DIR}/current-1" || ! printf '%s\n' "${DEPLOYMENT_ID}" | cmp -s - "${RUN_DIR}/current-1"; then
    failure "RUN_SLICE_CURRENT_REF_INVALID: current does not contain exactly d_1 and a newline"; return 1
  fi
  if ! ssh_proof cat "/var/lib/ship/apps/a_slice/deployments/${DEPLOYMENT_ID}.json" >"${RUN_DIR}/deployment-1.json"; then
    failure "RUN_SLICE_DEPLOYMENT_RECORD_FETCH_FAILED: unable to fetch d_1 record"; return 1
  fi
  if ! jq -e --arg v "${VERSION_ID}" --arg op "${VERSION_OPERATION}" '.version == $v and .operation_id == $op' "${RUN_DIR}/deployment-1.json" >/dev/null; then
    failure "RUN_SLICE_DEPLOYMENT_RECORD_INVALID: d_1 does not name v_3 and its trigger operation"; return 1
  fi
  DEPLOYMENT_RECORD="${RUN_DIR}/deployment-1.json"

  container_ids="$(ssh_proof podman ps --filter label=ship.managed=true --filter label=ship.app=a_slice --format '{{.ID}}')"
  _containers=()
  while IFS= read -r _container; do
    [[ -n "${_container}" ]] && _containers[${#_containers[@]}]="${_container}"
  done < <(printf '%s\n' "${container_ids}" | sed '/^$/d')
  if (( ${#_containers[@]} != 1 )); then
    failure "RUN_SLICE_CONTAINER_COUNT_INVALID: expected exactly one running managed a_slice container"; return 1
  fi
  container_id="${_containers[0]}"
  if ! container_json="$(ssh_proof podman inspect "${container_id}")"; then
    failure "RUN_SLICE_CONTAINER_INSPECT_FAILED: unable to inspect the managed container"; return 1
  fi
  version_record="$(ssh_proof cat "/var/lib/ship/apps/a_slice/versions/${VERSION_ID}/version.json")"
  spec_digest="$(jq -er '.spec_digest' <<<"${version_record}")"
  if ! jq -e --arg v "${VERSION_ID}" --arg s "${spec_digest}" '.[0].State.Status == "running" and .[0].Config.Labels["ship.version"] == $v and .[0].Config.Labels["ship.spec"] == $s' <<<"${container_json}" >/dev/null; then
    failure "RUN_SLICE_CONTAINER_IDENTITY_INVALID: running container labels disagree with the Version"; return 1
  fi

  if ! active_http="$(ssh_proof bash -s <<'EOF'
curl --fail --silent --show-error --unix-socket /run/caddy/admin.sock http://localhost/config/apps/http -H 'Host: localhost'
EOF
)"; then
    failure "RUN_SLICE_CADDY_CONFIG_FETCH_FAILED: unable to read active Ship Caddy projection"; return 1
  fi
  route_count="$(jq '[.servers[]?.routes[]? | select((."@id" // "") | startswith("ship/"))] | length' <<<"${active_http}")"
  if [[ "${route_count}" != 1 ]]; then
    failure "RUN_SLICE_CADDY_ROUTE_COUNT_INVALID: expected exactly one Ship route for a_slice"; return 1
  fi
  route_id="$(jq -er '[.servers[]?.routes[]? | select((."@id" // "") | startswith("ship/"))][0]."@id"' <<<"${active_http}")"
  route_identity="${route_id#ship/}"
  route_identity="${route_identity//\//|}"
  route_host="$(jq -er '[.servers[]?.routes[]? | select((."@id" // "") | startswith("ship/"))][0].match[0].host[0]' <<<"${active_http}")"
  route_dial="$(jq -er '[.servers[]?.routes[]? | select((."@id" // "") | startswith("ship/"))][0].handle[] | select(.handler == "reverse_proxy") | .upstreams[0].dial' <<<"${active_http}")"
  if [[ "${route_id}" != "ship/a_slice/${DEPLOYMENT_ID}/${VERSION_ID}/web/web" || "${route_host}" != "${PROOF_SERVER_HOST}" || ! "${route_dial}" =~ ^127\.0\.0\.1:[0-9]+$ ]]; then
    failure "RUN_SLICE_CADDY_ROUTE_INVALID: active route identity, host, or loopback upstream is wrong"; return 1
  fi
  printf '%s\n' "${route_dial##*:}" >"${RUN_DIR}/route-port"

  if ! production_curl "RUN_SLICE_PRODUCTION"; then return 1; fi
  if ! curl --fail --silent --show-error --max-time 10 "https://${PROOF_SERVER_HOST}/up" >/dev/null; then
    failure "RUN_SLICE_PRODUCTION_HEALTH_INVALID: production /up did not return HTTP 200"; return 1
  fi

  if ! inspect_json="$("${REPO_ROOT}/dist/ship" app inspect slice --json)"; then
    failure "RUN_SLICE_INSPECT_DEPLOYED_FAILED: app inspect after deploy failed"; return 1
  fi
  if ! jq -e --arg d "${DEPLOYMENT_ID}" --arg v "${VERSION_ID}" --arg h "${PROOF_SERVER_HOST}" --arg p "$(<"${RUN_DIR}/route-port")" '.result.current.deployment == $d and .result.current.version == $v and .result.runtime.running == true and .result.runtime.port == ($p | tonumber) and .result.route.host == $h' <<<"${inspect_json}" >/dev/null; then
    failure "RUN_SLICE_INSPECT_DEPLOYED_INVALID: inspect disagrees with current, runtime, or Caddy route"; return 1
  fi
}

verify_invariants() {
  local deploy_json active_http route_id route_identity inspect_json
  local deployment_id_2 operation_2
  export SHIP_TARGET SHIP_KNOWN_HOSTS="${KNOWN_HOSTS_FILE}" SHIP_IDENTITY="${PRODUCT_IDENTITY}"

  if ! run_product_probe_with_timeout "VERIFY_INVARIANTS_DEPLOY_2" "${RUN_DIR}/deploy-2-output" 600 \
    bash -c 'cd -- "$1" && "$2" deploy --json' _ "${FIXTURE_DIR}" "${REPO_ROOT}/dist/ship"; then return 1; fi
  deploy_json="$(tail -n 1 "${RUN_DIR}/deploy-2-output")"
  if ! jq -e '.ok == true and .result.success == true and .result.version_id == "v_4" and .result.deployment_id == "d_2"' <<<"${deploy_json}" >/dev/null; then
    failure "VERIFY_INVARIANTS_SECOND_DEPLOY_INVALID: second deploy did not produce v_4 and d_2"; return 1
  fi
  VERSION_ID_2="$(jq -er '.result.version_id' <<<"${deploy_json}")"
  deployment_id_2="$(jq -er '.result.deployment_id' <<<"${deploy_json}")"
  operation_2="$(jq -er '.result.operation // .result.operation_id' <<<"${deploy_json}")"
  if ! ssh_proof cat /var/lib/ship/apps/a_slice/current >"${RUN_DIR}/current-2" || ! printf '%s\n' "${deployment_id_2}" | cmp -s - "${RUN_DIR}/current-2"; then
    failure "VERIFY_INVARIANTS_CURRENT_INVALID: current did not advance atomically to d_2"; return 1
  fi
  if ! ssh_proof cat "/var/lib/ship/apps/a_slice/deployments/${deployment_id_2}.json" >"${RUN_DIR}/deployment-2.json"; then
    failure "VERIFY_INVARIANTS_DEPLOYMENT_2_FETCH_FAILED: unable to fetch d_2 record"; return 1
  fi
  if ! jq -e --arg v "${VERSION_ID_2}" --arg p "${DEPLOYMENT_ID}" --arg op "${operation_2}" '.version == $v and .parent == $p and .operation_id == $op' "${RUN_DIR}/deployment-2.json" >/dev/null; then
    failure "VERIFY_INVARIANTS_DEPLOYMENT_2_INVALID: d_2 does not name v_4, parent d_1, and its trigger operation"; return 1
  fi
  if ! cmp -s "${DEPLOYMENT_RECORD}" <(ssh_proof cat /var/lib/ship/apps/a_slice/deployments/d_1.json); then
    failure "VERIFY_INVARIANTS_HISTORY_MUTATED: d_1 changed after d_2 deployment"; return 1
  fi
  if ! production_curl "VERIFY_INVARIANTS_PRODUCTION"; then return 1; fi
  if ! active_http="$(ssh_proof bash -s <<'EOF'
curl --fail --silent --show-error --unix-socket /run/caddy/admin.sock http://localhost/config/apps/http -H 'Host: localhost'
EOF
)"; then
    failure "VERIFY_INVARIANTS_CADDY_FETCH_FAILED: unable to read active Caddy projection"; return 1
  fi
  route_id="$(jq -er '[.servers[]?.routes[]? | select((."@id" // "") | startswith("ship/"))][0]."@id"' <<<"${active_http}")"
  route_identity="${route_id#ship/}"
  route_identity="${route_identity//\//|}"
  if [[ "${route_id}" != "ship/a_slice/${deployment_id_2}/${VERSION_ID_2}/web/web" ]]; then
    failure "VERIFY_INVARIANTS_CADDY_ROUTE_STALE: active route does not name d_2 and v_4"; return 1
  fi
  if ! inspect_json="$("${REPO_ROOT}/dist/ship" app inspect slice --json)" || ! jq -e '.result.current.deployment == "d_2" and .result.current.version == "v_4"' <<<"${inspect_json}" >/dev/null; then
    failure "VERIFY_INVARIANTS_INSPECT_STALE: app inspect does not name d_2 and v_4"; return 1
  fi
}

fixture_unhealthy_deploy() {
  local status
  if (cd -- "${FIXTURE_DIR}" && "${REPO_ROOT}/dist/ship" deploy --json); then
    status=0
  else
    status=$?
  fi
  printf '%s\n' "${status}" >"${RUN_DIR}/unhealthy-deploy-status"
  return 0
}

verify_unhealthy_candidate() {
  local active_http failed_version_id container_ids container_id container_json
  local deploy_status health_status
  export SHIP_TARGET SHIP_KNOWN_HOSTS="${KNOWN_HOSTS_FILE}" SHIP_IDENTITY="${PRODUCT_IDENTITY}"

  if ! ssh_proof cat /var/lib/ship/apps/a_slice/current >"${RUN_DIR}/unhealthy-current-before"; then
    failure "VERIFY_UNHEALTHY_CURRENT_CAPTURE_FAILED: unable to capture the pre-state current ref"
    return 1
  fi
  if ! printf '%s\n' d_2 | cmp -s - "${RUN_DIR}/unhealthy-current-before"; then
    failure "VERIFY_UNHEALTHY_CURRENT_PRESTATE_INVALID: expected pre-state current ref d_2"
    return 1
  fi
  if ! ssh_proof bash -s <<'EOF' >"${RUN_DIR}/unhealthy-caddy-before"
curl --fail --silent --show-error --unix-socket /run/caddy/admin.sock http://localhost/config/apps/http -H 'Host: localhost'
EOF
  then
    failure "VERIFY_UNHEALTHY_CADDY_CAPTURE_FAILED: unable to capture the pre-state Caddy projection"
    return 1
  fi
  if ! jq -S . "${RUN_DIR}/unhealthy-caddy-before" >"${RUN_DIR}/unhealthy-caddy-before-sorted"; then
    failure "VERIFY_UNHEALTHY_CADDY_PRESTATE_INVALID: pre-state Caddy projection is not valid JSON"
    return 1
  fi
  if ! production_curl "VERIFY_UNHEALTHY_PRESTATE_PRODUCTION"; then return 1; fi
  cp -- "${RUN_DIR}/VERIFY_UNHEALTHY_PRESTATE_PRODUCTION-body" "${RUN_DIR}/unhealthy-production-before"

  if ! (cd -- "${FIXTURE_DIR}" && sed -i.bak \
    -e 's/body = b"ship-slice-ok"/body = b"ship-slice-bad"/' \
    -e 's/            body = b"ok"/            body = b"unhealthy"\n            self.send_response(500)/' \
    -e 's/        self.send_response(200)/        if self.path != "\/up": self.send_response(200)/' \
    server.py && rm -f -- server.py.bak); then
    failure "VERIFY_UNHEALTHY_FIXTURE_EDIT_FAILED: unable to make only the fixture candidate unhealthy"
    return 1
  fi
  if ! (cd -- "${FIXTURE_DIR}" && grep -F -A2 'elif self.path == "/up":' server.py | grep -Fq 'self.send_response(500)'); then
    failure "VERIFY_UNHEALTHY_FIXTURE_MUTATION_INVALID: edited server.py did not make /up return HTTP 500"
    return 1
  fi

  if ! run_product_probe_with_timeout "VERIFY_UNHEALTHY_DEPLOY" "${RUN_DIR}/unhealthy-deploy-output" 600 fixture_unhealthy_deploy; then
    return 1
  fi
  deploy_status="$(<"${RUN_DIR}/unhealthy-deploy-status")"
  if [[ "${deploy_status}" == 0 ]]; then
    failure "VERIFY_UNHEALTHY_DEPLOY_SUCCEEDED: unhealthy candidate deploy unexpectedly succeeded"
    return 1
  fi
  if ! jq -e '.result.success == false and .result.stage == "candidate"' \
    < <(tail -n 1 "${RUN_DIR}/unhealthy-deploy-output") >/dev/null; then
    failure "VERIFY_UNHEALTHY_DEPLOY_RESULT_INVALID: failure was not a candidate-stage unsuccessful result"
    return 1
  fi

  failed_version_id=""
  if failed_version_id="$(jq -er '.result.version_id' < <(tail -n 1 "${RUN_DIR}/unhealthy-deploy-output") 2>/dev/null)"; then
    if [[ ! "${failed_version_id}" =~ ^v_[1-9][0-9]*$ ]]; then
      failure "VERIFY_UNHEALTHY_VERSION_ID_INVALID: failed result contained an invalid Version ID"
      return 1
    fi
    if [[ -n "$(ssh_proof podman ps -aq --filter "label=ship.version=${failed_version_id}")" ]]; then
      failure "VERIFY_UNHEALTHY_CANDIDATE_REMAINS: failed candidate container still exists"
      return 1
    fi
  else
    failure "VERIFY_UNHEALTHY_VERSION_ID_INVALID: failed result did not contain a Version ID"
    return 1
  fi
  if [[ -z "$(ssh_proof podman ps -q --filter label=ship.managed=true --filter "label=ship.version=${VERSION_ID_2}")" ]]; then
    failure "VERIFY_UNHEALTHY_FALLBACK_CONTAINER_INVALID: no running container carries the current production version"
    return 1
  fi

  if ! cmp -s "${RUN_DIR}/unhealthy-current-before" <(ssh_proof cat /var/lib/ship/apps/a_slice/current); then
    failure "VERIFY_UNHEALTHY_CURRENT_CHANGED: unhealthy candidate changed current"
    return 1
  fi
  if ssh_proof test -e /var/lib/ship/apps/a_slice/deployments/d_3.json; then
    failure "VERIFY_UNHEALTHY_DEPLOYMENT_RECORD_PUBLISHED: unhealthy candidate published d_3"
    return 1
  fi
  if ! active_http="$(ssh_proof bash -s <<'EOF'
curl --fail --silent --show-error --unix-socket /run/caddy/admin.sock http://localhost/config/apps/http -H 'Host: localhost'
EOF
)"; then
    failure "VERIFY_UNHEALTHY_CADDY_FETCH_FAILED: unable to read active Caddy projection after failure"
    return 1
  fi
  if ! jq -S . <<<"${active_http}" >"${RUN_DIR}/unhealthy-caddy-after-sorted" || \
    ! cmp -s "${RUN_DIR}/unhealthy-caddy-before-sorted" "${RUN_DIR}/unhealthy-caddy-after-sorted"; then
    failure "VERIFY_UNHEALTHY_CADDY_CHANGED: unhealthy candidate changed active Caddy configuration"
    return 1
  fi
  if ! production_curl "VERIFY_UNHEALTHY_POSTSTATE_PRODUCTION"; then return 1; fi
  if ! grep -Fq ship-slice-ok "${RUN_DIR}/VERIFY_UNHEALTHY_POSTSTATE_PRODUCTION-body" || \
    grep -Fq ship-slice-bad "${RUN_DIR}/VERIFY_UNHEALTHY_POSTSTATE_PRODUCTION-body"; then
    failure "VERIFY_UNHEALTHY_PRODUCTION_CHANGED: production did not continue serving ship-slice-ok"
    return 1
  fi
  health_status="$(curl --silent --show-error --max-time 10 -o /dev/null -w '%{http_code}' \
    "https://${PROOF_SERVER_HOST}/up" 2>"${RUN_DIR}/unhealthy-production-health.stderr" || true)"
  if [[ "${health_status}" != 200 ]]; then
    failure "VERIFY_UNHEALTHY_PRODUCTION_HEALTH_CHANGED: production /up did not remain HTTP 200"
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

run_real_phase() {
  CURRENT_PHASE="$1"
  shift
  if ! "$@"; then
    capture_diagnostics
    return 1
  fi
}

main() {
  refusal_gate

  run_real_phase "build" build_phase
  run_real_phase "pre-clean" pre_clean

  CURRENT_PHASE="install-box-artifacts"
  run_real_phase "install-box-artifacts" install_box_artifacts
  CURRENT_PHASE="configure-forced-key"
  run_real_phase "configure-forced-key" configure_forced_key
  CURRENT_PHASE="run-slice"
  run_real_phase "run-slice" run_slice
  CURRENT_PHASE="run-slice-deploy"
  run_real_phase "run-slice-deploy" run_slice_deploy
  CURRENT_PHASE="verify-invariants"
  run_real_phase "verify-invariants" verify_invariants
  CURRENT_PHASE="verify-unhealthy-candidate"
  run_real_phase "verify-unhealthy-candidate" verify_unhealthy_candidate
  printf '%s\n' 'VERTICAL SLICE PASS —'
}

main "$@"
