#!/usr/bin/env bash
set -euo pipefail

source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/lib.sh"

readonly RESOURCE_APP="slice"
readonly RESOURCE_APP_ID="a_slice"
readonly RESOURCE_DENIED_APP="resource-denied"
readonly RESOURCE_DENIED_APP_ID="a_resource-denied"
readonly RESOURCE_NAME="slice-sqlite"
readonly RESOURCE_BINDING="DB"
readonly RESOURCE_URL="https://${PROOF_SERVER_HOST}"

RESOURCE_FIXTURE_DIR=""
RESOURCE_CONTROL_DIR=""
RESOURCE_DENIED_FIXTURE_DIR=""
RESOURCE_SOURCE_REQUEST=""
RESOURCE_SOURCE_COMMIT=""
RESOURCE_VERSION_OPERATION=""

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

create_resource_fixture() {
  local fixture_dir="$1"
  local app_name="$2"
  local marker="$3"

  mkdir -p -- "${fixture_dir}"
  cat >"${fixture_dir}/Dockerfile" <<'DOCKERFILE'
FROM docker.io/library/python:3-alpine
COPY server.py /server.py
EXPOSE 8000
CMD ["python", "/server.py"]
DOCKERFILE
  cat >"${fixture_dir}/server.py" <<PYTHON
import os
import sqlite3
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import unquote, urlparse

DB_PATH = os.environ["${RESOURCE_BINDING}"]
MARKER = b"${marker}"


def database():
    connection = sqlite3.connect(DB_PATH, timeout=5)
    connection.execute("PRAGMA busy_timeout=5000")
    connection.execute(
        "CREATE TABLE IF NOT EXISTS rows (key TEXT PRIMARY KEY, value TEXT NOT NULL)"
    )
    connection.commit()
    return connection


class Handler(BaseHTTPRequestHandler):
    def log_message(self, _format, *_args):
        return

    def reply(self, status, body):
        self.send_response(status)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def row_key(self):
        path = urlparse(self.path).path
        prefix = "/rows/"
        if not path.startswith(prefix) or path[len(prefix):] == "":
            return None
        return unquote(path[len(prefix):])

    def do_GET(self):
        if self.path == "/":
            self.reply(200, MARKER)
            return
        if self.path == "/up":
            self.reply(200, b"ok")
            return
        key = self.row_key()
        if key is None:
            self.reply(404, b"not found")
            return
        with database() as connection:
            row = connection.execute("SELECT value FROM rows WHERE key = ?", (key,)).fetchone()
        self.reply(200 if row is not None else 404, row[0].encode() if row else b"not found")

    def do_POST(self):
        key = self.row_key()
        if key is None:
            self.reply(404, b"not found")
            return
        length = int(self.headers.get("Content-Length", "0"))
        value = self.rfile.read(length)
        with database() as connection:
            connection.execute(
                "INSERT INTO rows(key, value) VALUES(?, ?) "
                "ON CONFLICT(key) DO UPDATE SET value=excluded.value",
                (key, value.decode()),
            )
            connection.commit()
        self.reply(200, value)


ThreadingHTTPServer(("0.0.0.0", 8000), Handler).serve_forever()
PYTHON
  cat >"${fixture_dir}/app.toml" <<TOML
app = "${app_name}"
box = "ship-proof"

[processes]
web = { healthcheck = { http = "/up" } }

[bindings]
${RESOURCE_BINDING} = "${RESOURCE_NAME}"
TOML

  (cd -- "${fixture_dir}" &&
    git init -q &&
    git config user.name "Ship proof" &&
    git config user.email "ship-proof@example.invalid" &&
    git add Dockerfile server.py app.toml &&
    git commit -qm 'resource fixture')
}

wait_for_resource_marker() {
  local probe_name="$1"
  local marker="$2"
  local deadline=$(( $(date +%s) + 180 ))
  local body="${RUN_DIR}/${probe_name}-body"
  local status

  while (( $(date +%s) < deadline )); do
    status="$(curl --silent --show-error --max-time 10 -o "${body}" -w '%{http_code}' "${RESOURCE_URL}/" 2>"${body}.stderr" || true)"
    if [[ "${status}" == 200 ]] && grep -Fqx "${marker}" "${body}"; then
      return 0
    fi
    sleep 3
  done
  failure "${probe_name}_SERVING_FAILED: production HTTPS did not return ${marker} within 180 seconds"
  return 1
}

assert_resource_row() {
  local probe_name="$1"
  local key="$2"
  local expected="$3"
  local actual

  if ! actual="$(curl --fail --silent --show-error --max-time 10 "${RESOURCE_URL}/rows/${key}")"; then
    failure "${probe_name}_READ_FAILED: production HTTPS could not read row ${key}"
    return 1
  fi
  if [[ "${actual}" != "${expected}" ]]; then
    failure "${probe_name}_VALUE_INVALID: row ${key} was ${actual@Q}, expected ${expected@Q}"
    return 1
  fi
}

write_resource_row() {
  local probe_name="$1"
  local key="$2"
  local value="$3"
  local actual

  if ! actual="$(curl --fail --silent --show-error --max-time 10 \
    -X POST --data-binary "${value}" "${RESOURCE_URL}/rows/${key}")"; then
    failure "${probe_name}_WRITE_FAILED: production HTTPS could not write row ${key}"
    return 1
  fi
  if [[ "${actual}" != "${value}" ]]; then
    failure "${probe_name}_WRITE_ACK_INVALID: write response was ${actual@Q}, expected ${value@Q}"
    return 1
  fi
}

fixture_deploy() {
  local version="$1"
  (cd -- "${RESOURCE_CONTROL_DIR}" && "${REPO_ROOT}/dist/ship" deploy "${version}" --json)
}

fixture_rollback() {
  (cd -- "${RESOURCE_CONTROL_DIR}" && "${REPO_ROOT}/dist/ship" rollback --json)
}

commit_only_version_create() {
  local source_request="$1"
  local app_name="${2:-${RESOURCE_APP}}"
  local commit request_json ssh_command

  commit="$(git -C "${RESOURCE_FIXTURE_DIR}" rev-parse HEAD)"
  ssh_command="ssh -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile='${KNOWN_HOSTS_FILE}' -i '${PRODUCT_IDENTITY}'"
  if ! (cd -- "${RESOURCE_FIXTURE_DIR}" &&
    git -c "core.sshCommand=${ssh_command}" push --quiet "${SHIP_TARGET}:${app_name}" \
      "${commit}:refs/ship/upload/${source_request}"); then
    failure "RESOURCE_COMMIT_PUSH_FAILED: commit-only source push failed for ${source_request}"
    return 1
  fi
  request_json="$(jq -cn \
    --arg request_id "${source_request}" \
    --arg commit "${commit}" \
    --arg app "${app_name}" \
    '{protocol:1,request_id:$request_id,action:"version.create",app:$app,args:{commit:$commit,source_request:$request_id},body_kind:"none",body_bytes:0,body_sha256:"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",client_version:"integration-resources"}')"
  printf '%s\n' "${request_json}" | ssh_product
}

wait_version_create() {
  local probe_name="$1"
  local operation="$2"
  local deadline=$(( $(date +%s) + 900 ))
  local response

  while (( $(date +%s) < deadline )); do
    if ! response="$(cd -- "${RESOURCE_CONTROL_DIR}" && "${REPO_ROOT}/dist/ship" operation inspect "${operation}" --json)"; then
      failure "${probe_name}_INSPECT_FAILED: Version operation inspect failed"
      return 1
    fi
    if jq -e '.ok == true and .result.active == false' <<<"${response}" >/dev/null; then
      if ! jq -e '.result.success == true and (.result.version_id | test("^v_[1-9][0-9]*$"))' <<<"${response}" >/dev/null; then
        failure "${probe_name}_FAILED: Version operation completed unsuccessfully"
        return 1
      fi
      return 0
    fi
    sleep 2
  done
  failure "${probe_name}_TIMEOUT: Version operation did not complete within 900 seconds"
  return 1
}

fixture_denied_version_create() {
  local status response
  if response="$(commit_only_version_create "${RESOURCE_SOURCE_REQUEST}" "${RESOURCE_DENIED_APP}")" && \
    jq -e '.ok == false and .error.code == "unauthorized"' <<<"${response}" >/dev/null; then
    status=1
  else
    status=2
  fi
  printf '%s\n' "${response:-}"
  printf '%s\n' "${status}" >"${RUN_DIR}/denied-version-create-status"
  return 0
}

resource_remove_while_granted() {
  local status
  if "${REPO_ROOT}/dist/ship" resource remove "${RESOURCE_NAME}" --json; then
    status=0
  else
    status=$?
  fi
  printf '%s\n' "${status}" >"${RUN_DIR}/resource-remove-status"
  return 0
}

run_resource_surface() {
  local surface_name="resource-surface"
  local response refusal_status

  if ! response="$("${REPO_ROOT}/dist/ship" resource create sqlite "${surface_name}")" || \
    [[ -z "${response}" ]] || ! grep -Fq "name: ${surface_name}" <<<"${response}" || \
    ! grep -Fq "kind: sqlite" <<<"${response}"; then
    failure "RESOURCE_SURFACE_CREATE_NORMAL_INVALID: normal Resource create rendering was empty or incorrect"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource list)" || \
    [[ -z "${response}" ]] || ! grep -Fq "${surface_name}" <<<"${response}"; then
    failure "RESOURCE_SURFACE_LIST_NORMAL_INVALID: normal Resource list rendering was empty or omitted the created Resource"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource inspect "${surface_name}")" || \
    [[ -z "${response}" ]] || ! grep -Fq "name: ${surface_name}" <<<"${response}" || \
    ! grep -Fq "kind: sqlite" <<<"${response}"; then
    failure "RESOURCE_SURFACE_INSPECT_NORMAL_INVALID: normal Resource inspect rendering was empty or omitted the name/kind"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource grant "${surface_name}" --app "${RESOURCE_APP}")" || \
    [[ -z "${response}" ]] || ! grep -Fq "grant: ${RESOURCE_APP_ID}" <<<"${response}"; then
    failure "RESOURCE_SURFACE_GRANT_NORMAL_INVALID: normal Resource grant rendering was empty or omitted the granted App"
    return 1
  fi

  if response="$("${REPO_ROOT}/dist/ship" resource grant "${surface_name}" --app "${RESOURCE_APP_ID}")"; then
    refusal_status=0
  else
    refusal_status=$?
  fi
  if [[ "${refusal_status}" == 0 ]] || \
    ! grep -Fq 'resource grant/revoke requires public App name "slice", not App ID "a_slice"' <<<"${response}"; then
    failure "RESOURCE_SURFACE_INTERNAL_APP_ACCEPTED: a_-prefixed --app was not refused with its named cause"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource revoke "${surface_name}" --app "${RESOURCE_APP}")" || \
    [[ -z "${response}" ]] || ! grep -Fq "name: ${surface_name}" <<<"${response}"; then
    failure "RESOURCE_SURFACE_REVOKE_NORMAL_INVALID: normal Resource revoke rendering was empty or incorrect"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource remove "${surface_name}")" || \
    [[ -z "${response}" ]] || ! grep -Fq "removed: ${surface_name}" <<<"${response}"; then
    failure "RESOURCE_SURFACE_REMOVE_NORMAL_INVALID: normal Resource remove rendering was empty or incorrect"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource create sqlite "${surface_name}" --json)" || \
    ! jq -e --arg name "${surface_name}" \
      '.ok == true and .result.id == ("r_" + $name) and .result.name == $name and .result.kind == "sqlite" and (.result.grants | length) == 0' \
      <<<"${response}" >/dev/null; then
    failure "RESOURCE_SURFACE_CREATE_JSON_INVALID: JSON Resource create did not return the direct Resource record"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource list --json)" || \
    ! jq -e --arg name "${surface_name}" \
      '.ok == true and ([.result.resources[] | select(.name == $name and .kind == "sqlite")] | length) == 1' \
      <<<"${response}" >/dev/null; then
    failure "RESOURCE_SURFACE_LIST_JSON_INVALID: JSON Resource list did not wrap the created Resource"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource inspect "${surface_name}" --json)" || \
    ! jq -e --arg name "${surface_name}" \
      '.ok == true and .result.name == $name and .result.kind == "sqlite"' <<<"${response}" >/dev/null; then
    failure "RESOURCE_SURFACE_INSPECT_JSON_INVALID: JSON Resource inspect did not return the direct Resource record"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource grant "${surface_name}" --app "${RESOURCE_APP}" --json)" || \
    ! jq -e --arg app "${RESOURCE_APP_ID}" \
      '.ok == true and (.result.grants | index($app)) != null' <<<"${response}" >/dev/null; then
    failure "RESOURCE_SURFACE_GRANT_JSON_INVALID: JSON Resource grant did not return the direct granted Resource record"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource revoke "${surface_name}" --app "${RESOURCE_APP}" --json)" || \
    ! jq -e '.ok == true and (.result.grants | length) == 0' <<<"${response}" >/dev/null; then
    failure "RESOURCE_SURFACE_REVOKE_JSON_INVALID: JSON Resource revoke did not return the direct ungranted Resource record"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource remove "${surface_name}" --json)" || \
    ! jq -e --arg name "${surface_name}" '.ok == true and .result.name == $name' <<<"${response}" >/dev/null; then
    failure "RESOURCE_SURFACE_REMOVE_JSON_INVALID: JSON Resource remove did not return its canonical result shape"
    return 1
  fi
}

stop_resource_fixture() {
  if ! ssh_proof_script <<'EOF'; then
podman ps --filter label=ship.managed=true --filter label=ship.app=a_slice -q | xargs -r podman stop
EOF
    failure "RESOURCE_STOP_RUNNING_FAILED: unable to stop the fixture App's running execution"
    return 1
  fi
}

run_real_phase() {
  local phase="$1"
  shift
  CURRENT_PHASE="${phase}"
  if ! "$@"; then
    capture_diagnostics
    return 1
  fi
}

run_resource() {
  local response version_json rollback_json
  export_client_env

  RESOURCE_FIXTURE_DIR="${RUN_DIR}/resource-fixture"
  RESOURCE_CONTROL_DIR="${RUN_DIR}/resource-control"
  RESOURCE_DENIED_FIXTURE_DIR="${RUN_DIR}/resource-denied-fixture"

  if ! "${REPO_ROOT}/dist/ship" app create "${RESOURCE_APP}" >/dev/null; then
    failure "RESOURCE_APP_CREATE_FAILED: fixture App ${RESOURCE_APP} could not be created"
    return 1
  fi
  if ! "${REPO_ROOT}/dist/ship" app create "${RESOURCE_DENIED_APP}" >/dev/null; then
    failure "RESOURCE_DENIED_APP_CREATE_FAILED: ungranted fixture App could not be created"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource create sqlite "${RESOURCE_NAME}" --json)" || \
    ! jq -e --arg name "${RESOURCE_NAME}" \
      '.ok == true and .result.id == ("r_" + $name) and .result.name == $name and .result.kind == "sqlite" and (.result.grants | length) == 0' \
      <<<"${response}" >/dev/null; then
    failure "RESOURCE_CREATE_INVALID: sqlite Resource creation did not return the expected record"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource grant "${RESOURCE_NAME}" --app "${RESOURCE_APP}" --json)" || \
    ! jq -e --arg app "${RESOURCE_APP_ID}" \
      '.ok == true and (.result.grants | index($app)) != null' <<<"${response}" >/dev/null; then
    failure "RESOURCE_GRANT_INVALID: Resource grant did not name the fixture App"
    return 1
  fi

  if ! run_resource_surface; then
    return 1
  fi

  create_resource_fixture "${RESOURCE_FIXTURE_DIR}" "${RESOURCE_APP}" "resource-v1"
  (cd -- "${RESOURCE_FIXTURE_DIR}" && git branch -M main)
  mkdir -p -- "${RESOURCE_CONTROL_DIR}"
  cp -- "${RESOURCE_FIXTURE_DIR}/Dockerfile" "${RESOURCE_CONTROL_DIR}/Dockerfile"
  cp -- "${RESOURCE_FIXTURE_DIR}/server.py" "${RESOURCE_CONTROL_DIR}/server.py"
  cat >"${RESOURCE_CONTROL_DIR}/app.toml" <<TOML
app = "${RESOURCE_APP}"
box = "ship-proof"

[processes]
web = { healthcheck = { http = "/up" } }
TOML

  RESOURCE_SOURCE_REQUEST="aaaaaaaaaaaaaaaaaaaa"
  if ! run_product_probe_with_timeout "RESOURCE_VERSION_CREATE_1" "${RUN_DIR}/version-create-1.output" 600 \
    commit_only_version_create "${RESOURCE_SOURCE_REQUEST}"; then
    return 1
  fi
  if ! jq -e '.ok == true and (.result.operation | startswith("op_"))' \
    < <(tail -n 1 "${RUN_DIR}/version-create-1.output") >/dev/null; then
    failure "RESOURCE_VERSION_CREATE_1_INVALID: commit-only Version creation did not return an operation"
    return 1
  fi
  RESOURCE_VERSION_OPERATION="$(jq -er '.result.operation' < <(tail -n 1 "${RUN_DIR}/version-create-1.output"))"
  if ! wait_version_create "RESOURCE_VERSION_CREATE_1" "${RESOURCE_VERSION_OPERATION}"; then return 1; fi

  if ! run_product_probe_with_timeout "RESOURCE_DEPLOY_1" "${RUN_DIR}/deploy-1.output" 600 fixture_deploy v_1; then
    return 1
  fi
  version_json="$(tail -n 1 "${RUN_DIR}/deploy-1.output")"
  if ! jq -e '.ok == true and .result.success == true and .result.version_id == "v_1" and .result.deployment_id == "d_1"' <<<"${version_json}" >/dev/null; then
    failure "RESOURCE_DEPLOY_1_INVALID: first commit-only deploy did not produce v_1 and d_1"
    return 1
  fi
  if ! wait_for_resource_marker "RESOURCE_DEPLOY_1" "resource-v1"; then return 1; fi
  if ! write_resource_row "RESOURCE_DEPLOY_1" "customer" "alice"; then return 1; fi
  if ! assert_resource_row "RESOURCE_DEPLOY_1" "customer" "alice"; then return 1; fi

  if ! (cd -- "${RESOURCE_FIXTURE_DIR}" &&
    sed -i.bak 's/resource-v1/resource-v2/' server.py &&
    rm -f -- server.py.bak &&
    git add server.py &&
    git commit -qm 'resource fixture second version'); then
    failure "RESOURCE_FIXTURE_V2_COMMIT_FAILED: unable to create the second fixture Version"
    return 1
  fi
  RESOURCE_SOURCE_REQUEST="bbbbbbbbbbbbbbbbbbbb"
  if ! run_product_probe_with_timeout "RESOURCE_VERSION_CREATE_2" "${RUN_DIR}/version-create-2.output" 600 \
    commit_only_version_create "${RESOURCE_SOURCE_REQUEST}"; then
    return 1
  fi
  if ! jq -e '.ok == true and (.result.operation | startswith("op_"))' \
    < <(tail -n 1 "${RUN_DIR}/version-create-2.output") >/dev/null; then
    failure "RESOURCE_VERSION_CREATE_2_INVALID: second commit-only Version creation did not return an operation"
    return 1
  fi
  RESOURCE_VERSION_OPERATION="$(jq -er '.result.operation' < <(tail -n 1 "${RUN_DIR}/version-create-2.output"))"
  if ! wait_version_create "RESOURCE_VERSION_CREATE_2" "${RESOURCE_VERSION_OPERATION}"; then return 1; fi

  if ! run_product_probe_with_timeout "RESOURCE_DEPLOY_2" "${RUN_DIR}/deploy-2.output" 600 fixture_deploy v_2; then
    return 1
  fi
  version_json="$(tail -n 1 "${RUN_DIR}/deploy-2.output")"
  if ! jq -e '.ok == true and .result.success == true and .result.version_id == "v_2" and .result.deployment_id == "d_2"' <<<"${version_json}" >/dev/null; then
    failure "RESOURCE_DEPLOY_2_INVALID: second commit-only deploy did not produce v_2 and d_2"
    return 1
  fi
  if ! wait_for_resource_marker "RESOURCE_DEPLOY_2" "resource-v2"; then return 1; fi
  if ! assert_resource_row "RESOURCE_DEPLOY_2" "customer" "alice"; then return 1; fi

  if ! run_product_probe_with_timeout "RESOURCE_ROLLBACK" "${RUN_DIR}/rollback.output" 600 fixture_rollback; then
    return 1
  fi
  rollback_json="$(tail -n 1 "${RUN_DIR}/rollback.output")"
  if ! jq -e '.ok == true and .result.success == true and .result.version_id == "v_1" and .result.deployment_id == "d_3"' <<<"${rollback_json}" >/dev/null; then
    failure "RESOURCE_ROLLBACK_INVALID: rollback did not return v_1 and d_3"
    return 1
  fi
  if ! wait_for_resource_marker "RESOURCE_ROLLBACK" "resource-v1"; then return 1; fi
  if ! assert_resource_row "RESOURCE_ROLLBACK" "customer" "alice"; then return 1; fi

  create_resource_fixture "${RESOURCE_DENIED_FIXTURE_DIR}" "${RESOURCE_DENIED_APP}" "resource-denied"
  (cd -- "${RESOURCE_DENIED_FIXTURE_DIR}" && git branch -M main)
  RESOURCE_FIXTURE_DIR="${RESOURCE_DENIED_FIXTURE_DIR}"
  RESOURCE_SOURCE_REQUEST="cccccccccccccccccccc"
  if ! run_product_probe_with_timeout "RESOURCE_UNGRANTED_VERSION_CREATE" "${RUN_DIR}/denied-version-create.output" 600 fixture_denied_version_create; then
    return 1
  fi
  if [[ "$(<"${RUN_DIR}/denied-version-create-status")" == 0 ]]; then
    failure "RESOURCE_UNGRANTED_VERSION_CREATE_ACCEPTED: ungranted binding was not refused with its named cause"
    return 1
  fi
  if ! jq -e --arg app "${RESOURCE_DENIED_APP_ID}" --arg name "${RESOURCE_NAME}" \
    '.ok == false and .error.code == "unauthorized" and (.error.message | contains(("binding DB requires Resource \"" + $name + "\" to grant App \"" + $app + "\"")))' \
    < <(tail -n 1 "${RUN_DIR}/denied-version-create.output") >/dev/null; then
    failure "RESOURCE_UNGRANTED_VERSION_CREATE_CAUSE_INVALID: refusal did not name the binding, Resource, and App"
    return 1
  fi

  if ! run_product_probe_with_timeout "RESOURCE_REMOVE_GRANTED" "${RUN_DIR}/resource-remove.output" 30 resource_remove_while_granted; then
    return 1
  fi
  if [[ "$(<"${RUN_DIR}/resource-remove-status")" == 0 ]] || \
    ! jq -e --arg app "${RESOURCE_APP_ID}" --arg name "${RESOURCE_NAME}" \
      '.ok == false and (.error.message | contains(("Resource \"" + $name + "\" still grants App(s) " + $app)))' \
      < <(tail -n 1 "${RUN_DIR}/resource-remove.output") >/dev/null; then
    failure "RESOURCE_REMOVE_GRANTED_ACCEPTED: granted Resource removal was not refused with its named cause"
    return 1
  fi

  if ! response="$("${REPO_ROOT}/dist/ship" resource revoke "${RESOURCE_NAME}" --app "${RESOURCE_APP}" --json)" || \
    ! jq -e ' .ok == true and (.result.grants | length) == 0' <<<"${response}" >/dev/null; then
    failure "RESOURCE_REVOKE_INVALID: Resource revoke did not remove the fixture grant"
    return 1
  fi

  local remove_status
  if response="$("${REPO_ROOT}/dist/ship" resource remove "${RESOURCE_NAME}" --json)"; then
    remove_status=0
  else
    remove_status=$?
  fi
  if [[ "${remove_status}" == 0 ]] || \
    ! jq -e '.ok == false and .error.code == "protocol_violation" and (.error.message | contains("is projected by running container(s) "))' <<<"${response}" >/dev/null; then
    failure "RESOURCE_REMOVE_WHILE_RUNNING_NOT_REFUSED: running Resource removal was not refused with its in-use cause"
    return 1
  fi

  if ! stop_resource_fixture; then
    return 1
  fi
  if ! response="$("${REPO_ROOT}/dist/ship" resource remove "${RESOURCE_NAME}" --json)" || \
    ! jq -e --arg name "${RESOURCE_NAME}" '.ok == true and .result.name == $name' <<<"${response}" >/dev/null; then
    failure "RESOURCE_REMOVE_AFTER_REVOKE_FAILED: Resource removal after revoke did not succeed"
    return 1
  fi
}

main() {
  refusal_gate

  run_real_phase "build" build_phase
  run_real_phase "pre-clean" pre_clean
  run_real_phase "install-box-artifacts" install_box_artifacts
  run_real_phase "configure-forced-key" configure_forced_key
  run_real_phase "resources" run_resource
  run_real_phase "post-clean" pre_clean
  printf '%s\n' 'RESOURCES PASS — sqlite bytes survived deploy and rollback'
}

main "$@"
