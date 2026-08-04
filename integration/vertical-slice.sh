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

CURRENT_PHASE="refusal-gate"
DIAGNOSTICS_CAPTURED=0
RUN_DIR=""
PRODUCT_IDENTITY=""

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
    -o RequestTTY=no \
    -o StrictHostKeyChecking=yes \
    -o UserKnownHostsFile="${KNOWN_HOSTS_FILE}" \
    -i "${PRODUCT_IDENTITY}" \
    "${SHIP_TARGET}" "$@"
}

capture_diagnostics() {
  local artifact_dir="${SCRIPT_DIR}/.artifacts"
  local stamp

  (( DIAGNOSTICS_CAPTURED == 0 )) || return 0
  DIAGNOSTICS_CAPTURED=1
  stamp="$(date -u +%Y%m%dT%H%M%SZ)"
  artifact_dir="${artifact_dir}/${stamp}"
  mkdir -p -- "${artifact_dir}"

  ssh_proof journalctl --no-pager -n 200 -u ship.service -u caddy.service \
    >"${artifact_dir}/journals.txt" 2>&1 || true
  ssh_proof podman ps --all --no-trunc \
    >"${artifact_dir}/podman-ps.txt" 2>&1 || true
  ssh_proof ls -laR /var/lib/ship \
    | sed -E 's/(ssh-(rsa|ed25519)|ecdsa-[^[:space:]]+|SHA256:[A-Za-z0-9+/=]+|[A-Za-z0-9+/]{30,}={0,2})/[REDACTED]/g' \
    >"${artifact_dir}/ship-state.txt" 2>&1 || true
  ssh_proof journalctl --no-pager -n 100 -u sshd -u ssh -t sshd \
    | sed -E 's/(ssh-(rsa|ed25519)|ecdsa-[^[:space:]]+|SHA256:[A-Za-z0-9+/=]+|[A-Za-z0-9+/]{30,}={0,2})/[REDACTED]/g' \
    >"${artifact_dir}/sshd-auth-journal.txt" 2>&1 || true
  ssh_proof curl --fail --silent --show-error --unix-socket /run/caddy/admin.sock http://localhost/config/apps/http \
    | sed -E 's/("(password|secret|token|private_key|bearer)"[[:space:]]*:[[:space:]]*")[^"]*/\1[REDACTED]/Ig' \
    >"${artifact_dir}/caddy-http-config.json" 2>&1 || true
}

on_failure() {
  local status=$?
  if [[ "${CURRENT_PHASE}" != "refusal-gate" && "${CURRENT_PHASE}" != install-box-artifacts && \
    "${CURRENT_PHASE}" != configure-forced-key && "${CURRENT_PHASE}" != run-slice && \
    "${CURRENT_PHASE}" != verify-invariants && "${CURRENT_PHASE}" != verify-unhealthy-candidate ]]; then
    capture_diagnostics
  fi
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
  if ! ssh_proof rm -f -- /usr/local/bin/ship /etc/ship/authorized_keys; then
    failure "PRE_CLEAN_FAILED: unable to remove Ship-owned proof state"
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
  if ! gateway_output="$(ssh_product </dev/null 2>/dev/null)"; then
    failure "CONFIGURE_GATEWAY_FAILED: disposable product key did not reach the gateway"
    return 1
  fi
  if [[ -z "${gateway_output}" ]]; then
    failure "CONFIGURE_GATEWAY_EMPTY: gateway returned no protocol response"
    return 1
  fi

  if ssh \
    -q -tt -o BatchMode=yes -o ConnectTimeout=10 \
    -o StrictHostKeyChecking=yes -o UserKnownHostsFile="${KNOWN_HOSTS_FILE}" \
    -o RequestTTY=force -i "${PRODUCT_IDENTITY}" "${SHIP_TARGET}" </dev/null >/dev/null 2>&1; then
    failure "CONFIGURE_RESTRICT_PTY_ACCEPTED: product key obtained an interactive shell"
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
  if ! jq -S -e . <<<"${inspect_json}" >"${RUN_DIR}/inspect.json" || \
    ! jq -S -e . <<<"${box_json}" >"${RUN_DIR}/box-app.json" || \
    ! cmp -s "${RUN_DIR}/inspect.json" "${RUN_DIR}/box-app.json"; then
    failure "RUN_SLICE_APP_RECORD_MISMATCH: inspect output disagrees with strict App record"
    return 1
  fi

  not_implemented "run-slice-version"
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
  CURRENT_PHASE="verify-invariants"
  not_implemented "verify-invariants"
  CURRENT_PHASE="verify-unhealthy-candidate"
  not_implemented "verify-unhealthy-candidate"
}

main "$@"
