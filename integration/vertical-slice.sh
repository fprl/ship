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

CURRENT_PHASE="refusal-gate"
DIAGNOSTICS_CAPTURED=0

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

  CURRENT_PHASE="install-box-artifacts"
  not_implemented "install-box-artifacts"
  CURRENT_PHASE="configure-forced-key"
  not_implemented "configure-forced-key"
  CURRENT_PHASE="run-slice"
  not_implemented "run-slice"
  CURRENT_PHASE="verify-invariants"
  not_implemented "verify-invariants"
  CURRENT_PHASE="verify-unhealthy-candidate"
  not_implemented "verify-unhealthy-candidate"
}

main "$@"
