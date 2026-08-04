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

CURRENT_PHASE="refusal-gate"
DIAGNOSTICS_CAPTURED=0
RUN_DIR=""
PRODUCT_IDENTITY=""
FIXTURE_DIR=""
VERSION_OPERATION=""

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
  ssh_proof curl --fail --silent --show-error --unix-socket /run/caddy/admin.sock http://localhost/config/apps/http \
    | sed -E 's/("(password|secret|token|private_key|bearer)"[[:space:]]*:[[:space:]]*")[^"]*/\1[REDACTED]/Ig' \
    >"${artifact_dir}/caddy-http-config.json" 2>&1 || true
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
  if ! ssh_proof rm -f -- /usr/local/bin/ship /etc/ship/authorized_keys /etc/ship/box.toml "${SSHD_SHIP_FRAGMENT}"; then
    failure "PRE_CLEAN_FAILED: unable to remove Ship-owned proof state"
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
    printf '%s\n' 'from http.server import BaseHTTPRequestHandler, HTTPServer' '' 'class Handler(BaseHTTPRequestHandler):' '    def do_GET(self):' '        if self.path == "/":' '            body = b"placeholder"' '        elif self.path == "/up":' '            body = b"ok"' '        else:' '            self.send_response(404)' '            self.end_headers()' '            return' '        self.send_response(200)' '        self.send_header("Content-Length", str(len(body)))' '        self.end_headers()' '        self.wfile.write(body)' '' 'HTTPServer(("0.0.0.0", 8000), Handler).serve_forever()' >server.py &&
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
  not_implemented "run-slice-deploy"
}

not_implemented() {
  failure "not implemented: $1"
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
  run_slice_deploy
  CURRENT_PHASE="verify-invariants"
  not_implemented "verify-invariants"
  CURRENT_PHASE="verify-unhealthy-candidate"
  not_implemented "verify-unhealthy-candidate"
}

main "$@"
