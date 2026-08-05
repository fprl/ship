#!/usr/bin/env bash
set -euo pipefail

source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/lib.sh"

VERSION_ID_1=""
VERSION_ID_2=""
VERSION_ID_3=""
DEPLOYMENT_ID_1=""
DEPLOYMENT_ID_2=""
DEPLOYMENT_ID_3=""
WORKER_V1_CONTAINER=""
WORKER_V2_CONTAINER=""
WORKER_ROLLBACK_CONTAINER=""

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

create_multi_fixture() {
  FIXTURE_DIR="${RUN_DIR}/multi-fixture"
  mkdir -p -- "${FIXTURE_DIR}"
  (
    cd -- "${FIXTURE_DIR}"
    git init -q -b main
    git config user.name "Ship proof"
    git config user.email "ship-proof@example.invalid"
    cat >Dockerfile <<'DOCKERFILE'
FROM docker.io/library/python:3-alpine
COPY server.py /server.py
COPY worker.py /worker.py
EXPOSE 8000
CMD python /server.py 8000
DOCKERFILE
    cat >server.py <<'PYTHON'
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import sys

MARKER = "1"
API_HEALTH_STATUS = 200
PORT = int(sys.argv[1]) if len(sys.argv) > 1 else 8000


class Handler(BaseHTTPRequestHandler):
    def _reply(self, status, body):
        body = body.encode()
        self.send_response(status)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/up":
            self._reply(200, "up")
        elif self.path == "/apihealth":
            self._reply(API_HEALTH_STATUS, "apihealth")
        elif PORT == 8000 and self.path == "/":
            self._reply(200, "mp-web-" + MARKER)
        elif PORT == 8001 and self.path == "/api":
            self._reply(200, "mp-api-" + MARKER)
        else:
            self._reply(404, "not found")

    def log_message(self, *_args):
        return


ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
PYTHON
    cat >worker.py <<'PYTHON'
import time

print("mp-worker-start", flush=True)
while True:
    print("mp-worker-tick", flush=True)
    time.sleep(2)
PYTHON
    cat >app.toml <<'TOML'
app = "slice"
box = "ship-proof"

[processes]
web = { healthcheck = { http = "/up" } }
api = { command = "python /server.py 8001", port = 8001, limits = { memory = "256m" }, healthcheck = { http = "/apihealth" } }
worker = { command = "python -u /worker.py", healthcheck = { command = "true" } }

[routes.web]
process = "web"
hosts = ["slice.push.romanolosada.com"]
paths = ["/"]

[routes.api]
process = "api"
hosts = ["slice.push.romanolosada.com"]
paths = ["/api"]
TOML
    git add Dockerfile server.py worker.py app.toml
    git commit -q -m 'multi-process fixture baseline'
  )
}

mutate_marker() {
  local marker="$1"
  if ! (cd -- "${FIXTURE_DIR}" && sed -i.bak "s/MARKER = \"[1-3]\"/MARKER = \"${marker}\"/" server.py && rm -f -- server.py.bak); then
    failure "FIXTURE_MARKER_MUTATION_FAILED: unable to change fixture marker to ${marker}"
    return 1
  fi
  if ! grep -Fq "MARKER = \"${marker}\"" "${FIXTURE_DIR}/server.py"; then
    failure "FIXTURE_MARKER_MUTATION_INVALID: fixture does not contain marker ${marker}"
    return 1
  fi
  if ! (cd -- "${FIXTURE_DIR}" && git add -A && git commit -qm "fixture marker ${marker}"); then
    failure "FIXTURE_MARKER_COMMIT_FAILED: unable to commit fixture marker ${marker}"
    return 1
  fi
}

mutate_unhealthy_api() {
  if ! (cd -- "${FIXTURE_DIR}" && sed -i.bak 's/API_HEALTH_STATUS = 200/API_HEALTH_STATUS = 500/' server.py && rm -f -- server.py.bak); then
    failure "FIXTURE_UNHEALTHY_MUTATION_FAILED: unable to make /apihealth return HTTP 500"
    return 1
  fi
  if ! grep -Fq 'API_HEALTH_STATUS = 500' "${FIXTURE_DIR}/server.py"; then
    failure "FIXTURE_UNHEALTHY_MUTATION_INVALID: fixture does not contain the unhealthy API healthcheck"
    return 1
  fi
  if ! (cd -- "${FIXTURE_DIR}" && git add -A && git commit -qm fixture-unhealthy); then
    failure "FIXTURE_UNHEALTHY_COMMIT_FAILED: unable to commit the unhealthy API fixture"
    return 1
  fi
}

fixture_app_create() {
  "${REPO_ROOT}/dist/ship" app create slice
}

fixture_app_inspect() {
  "${REPO_ROOT}/dist/ship" app inspect slice --json
}

fixture_deploy() {
  (cd -- "${FIXTURE_DIR}" && "${REPO_ROOT}/dist/ship" deploy --json)
}

fixture_rollback() {
  (cd -- "${FIXTURE_DIR}" && "${REPO_ROOT}/dist/ship" rollback --json)
}

capture_managed_snapshot() {
  ssh_proof_script <<'EOF'
set -euo pipefail
ids="$(podman ps -a --filter label=ship.managed=true --filter label=ship.app=a_slice --format '{{.ID}}')"
if [[ -z "${ids}" ]]; then
  printf '[]\n'
  exit 0
fi
for id in ${ids}; do
  podman inspect "${id}"
done | jq -s '[.[] | .[0] | {
  id: .Id,
  running: (.State.Running // false),
  status: (.State.Status // ""),
  started_at: (.State.StartedAt // ""),
  finished_at: (.State.FinishedAt // ""),
  memory: (.HostConfig.Memory // .HostConfig.Resources.Memory // 0),
  labels: (.Config.Labels // {})
}]'
EOF
}

capture_worker_logs() {
  local diagnostics_dir
  diagnostics_dir="${RUN_DIR}/worker-logs.txt"
  ssh_proof_script <<'EOF' >"${diagnostics_dir}" 2>&1 || true
set +e
ids="$(podman ps -a --filter label=ship.managed=true --filter label=ship.app=a_slice --format '{{.ID}}')"
for id in ${ids}; do
  labels="$(podman inspect --format '{{ index .Config.Labels "ship.version" }} {{ index .Config.Labels "ship.process" }}' "${id}" 2>/dev/null)"
  case "${labels}" in
    *worker) printf '%s\n' "=== ${labels} ${id} ==="; podman logs --tail 200 "${id}" ;;
  esac
done
EOF
}

capture_multi_diagnostics() {
  capture_worker_logs
  capture_diagnostics
}

run_multi_phase() {
  local phase="$1"
  shift
  CURRENT_PHASE="${phase}"
  if ! "$@"; then
    capture_multi_diagnostics
    return 1
  fi
}

managed_snapshot() {
  local name="$1"
  if ! run_product_probe_with_timeout "${name}_CONTAINER_PROBE" "${RUN_DIR}/${name}.json" 30 capture_managed_snapshot; then
    failure "${name}_CONTAINER_PROBE_FAILED: unable to inspect managed containers"
    return 1
  fi
  if ! jq -e . "${RUN_DIR}/${name}.json" >/dev/null; then
    failure "${name}_CONTAINER_PROBE_INVALID: managed container inspection was not JSON"
    return 1
  fi
}

assert_running_processes() {
  local snapshot="$1"
  local version="$2"
  if ! jq -e --arg version "${version}" '
    [.[] | select(.labels["ship.version"] == $version and .running)]
    | map(.labels["ship.process"]) | sort == ["api", "web", "worker"]
  ' "${RUN_DIR}/${snapshot}.json" >/dev/null; then
    failure "${snapshot}_PROCESS_SET_INVALID: expected running web, api, and worker containers for ${version}"
    return 1
  fi
}

assert_api_memory() {
  local snapshot="$1"
  local version="$2"
  if ! jq -e --arg version "${version}" '
    [.[] | select(.labels["ship.version"] == $version and .labels["ship.process"] == "api")]
    | length == 1 and (.[0].memory == 268435456)
  ' "${RUN_DIR}/${snapshot}.json" >/dev/null; then
    failure "${snapshot}_API_MEMORY_INVALID: api container does not expose a 256m memory limit"
    return 1
  fi
}

worker_container_for() {
  local snapshot="$1"
  local version="$2"
  jq -er --arg version "${version}" '[.[] | select(.labels["ship.version"] == $version and .labels["ship.process"] == "worker")][0].id' "${RUN_DIR}/${snapshot}.json"
}

worker_log_contains_start() {
  local container="$1"
  local deadline=$(( $(date +%s) + 30 ))
  while (( $(date +%s) < deadline )); do
    if ssh_proof_script "${container}" <<'EOF'
set -euo pipefail
podman logs --tail 100 "$1" | grep -Fq mp-worker-start
EOF
    then
      return 0
    fi
    sleep 3
  done
  return 1
}

assert_worker_log() {
  local name="$1"
  local container="$2"
  if ! run_product_probe_with_timeout "${name}_WORKER_LOG" "${RUN_DIR}/${name}-worker-log.output" 30 worker_log_contains_start "${container}"; then
    failure "${name}_WORKER_LOG_TIMEOUT: worker logs did not contain mp-worker-start within 30 seconds"
    return 1
  fi
}

routes_once() {
  local web_marker="$1"
  local api_marker="$2"
  local web_body="${RUN_DIR}/route-web-${web_marker}.body"
  local api_body="${RUN_DIR}/route-api-${api_marker}.body"
  local web_status api_status

  web_status="$(curl --silent --show-error --max-time 10 -o "${web_body}" -w '%{http_code}' "https://${PROOF_SERVER_HOST}/" 2>"${web_body}.stderr" || true)"
  api_status="$(curl --silent --show-error --max-time 10 -o "${api_body}" -w '%{http_code}' "https://${PROOF_SERVER_HOST}/api" 2>"${api_body}.stderr" || true)"
  [[ "${web_status}" == 200 ]] && grep -Fqx "${web_marker}" "${web_body}" &&
    [[ "${api_status}" == 200 ]] && grep -Fqx "${api_marker}" "${api_body}"
}

wait_for_routes() {
  local web_marker="$1"
  local api_marker="$2"
  local deadline=$(( $(date +%s) + 180 ))
  while (( $(date +%s) < deadline )); do
    if routes_once "${web_marker}" "${api_marker}"; then
      return 0
    fi
    sleep 2
  done
  return 1
}

assert_routes_once() {
  local name="$1"
  local web_marker="$2"
  local api_marker="$3"
  if ! run_product_probe_with_timeout "${name}_ROUTES" "${RUN_DIR}/${name}-routes.output" 30 routes_once "${web_marker}" "${api_marker}"; then
    failure "${name}_ROUTES_INVALID: HTTPS did not serve ${web_marker} at / and ${api_marker} at /api"
    return 1
  fi
}

assert_routes_eventually() {
  local name="$1"
  local web_marker="$2"
  local api_marker="$3"
  if ! run_product_probe_with_timeout "${name}_ROUTES" "${RUN_DIR}/${name}-routes.output" 190 wait_for_routes "${web_marker}" "${api_marker}"; then
    failure "${name}_ROUTES_TIMEOUT: HTTPS did not serve both route markers"
    return 1
  fi
}

deploy_success() {
  local name="$1"
  local expected_version="$2"
  local output_file="${RUN_DIR}/${name}.output"
  local deploy_json

  if ! run_product_probe_with_timeout "${name}" "${output_file}" 600 fixture_deploy; then
    failure "${name}_COMMAND_FAILED: deploy did not complete"
    return 1
  fi
  deploy_json="$(tail -n 1 "${output_file}")"
  if ! jq -e --arg version "${expected_version}" '.ok == true and .result.success == true and .result.version_id == $version and (.result.deployment_id | test("^d_[1-9][0-9]*$"))' <<<"${deploy_json}" >/dev/null; then
    failure "${name}_RESULT_INVALID: final operation line was not a successful deploy result"
    return 1
  fi

  case "${expected_version}" in
    v_1) VERSION_ID_1="${expected_version}"; DEPLOYMENT_ID_1="$(jq -er '.result.deployment_id' <<<"${deploy_json}")" ;;
    v_2) VERSION_ID_2="${expected_version}"; DEPLOYMENT_ID_2="$(jq -er '.result.deployment_id' <<<"${deploy_json}")" ;;
    *) failure "${name}_VERSION_INVALID: unexpected successful Version ${expected_version}"; return 1 ;;
  esac
}

deploy_unhealthy_expect_failure() {
  local name="$1"
  local output_file="${RUN_DIR}/${name}.output"
  local status
  if fixture_deploy >"${output_file}" 2>"${output_file}.stderr"; then
    status=0
  else
    status=$?
  fi
  printf '%s\n' "${status}" >"${RUN_DIR}/${name}.status"
}

assert_unhealthy_candidate() {
  local name="UNHEALTHY_CANDIDATE"
  local output_file="${RUN_DIR}/${name}.output"
  local deploy_status failed_version

  deploy_status="$(<"${RUN_DIR}/${name}.status")"
  if [[ "${deploy_status}" == 0 ]]; then
    failure "${name}_DEPLOY_SUCCEEDED: unhealthy api candidate unexpectedly deployed"
    return 1
  fi
  if ! jq -e '.ok == true and .result.success == false and .result.stage == "candidate"' < <(tail -n 1 "${output_file}") >/dev/null; then
    failure "${name}_RESULT_INVALID: failed deploy was not reported at candidate stage"
    return 1
  fi
  if ! failed_version="$(jq -er '.result.version_id' < <(tail -n 1 "${output_file}"))" || [[ "${failed_version}" != "v_3" ]]; then
    failure "${name}_VERSION_INVALID: failed operation did not identify v_3"
    return 1
  fi
}

assert_no_version_containers() {
  local snapshot="$1"
  local version="$2"
  local count
  count="$(jq -er --arg version "${version}" '[.[] | select(.labels["ship.version"] == $version)] | length' "${RUN_DIR}/${snapshot}.json")"
  if [[ "${count}" != 0 ]]; then
    failure "${snapshot}_CANDIDATE_REMAINS: ${version}-labeled containers remain in some state"
    return 1
  fi
}

assert_current_version() {
  local name="$1"
  local version="$2"
  local current
  if ! run_product_probe_with_timeout "${name}_CURRENT" "${RUN_DIR}/${name}-current.output" 30 ssh_proof cat /var/lib/ship/apps/a_slice/current; then
    failure "${name}_CURRENT_READ_FAILED: unable to read current deployment"
    return 1
  fi
  current="$(tail -n 1 "${RUN_DIR}/${name}-current.output")"
  if [[ "${version}" == v_1 && "${current}" != "${DEPLOYMENT_ID_1}" ]] ||
    [[ "${version}" == v_2 && "${current}" != "${DEPLOYMENT_ID_2}" ]]; then
    failure "${name}_CURRENT_INVALID: current does not select ${version}"
    return 1
  fi
}

assert_worker_cutover() {
  local snapshot="$1"
  local old_id="$2"
  local new_id="$3"
  if ! jq -e --arg old "${old_id}" --arg new "${new_id}" '
    ([.[] | select(.id == $old)][0]) as $old_container |
    ([.[] | select(.id == $new)][0]) as $new_container |
    ($old_container != null and $new_container != null and
      ($old_container.running == false) and ($new_container.running == true) and
      ($old_container.finished_at != "") and ($new_container.started_at != "") and
      ($old_container.finished_at < $new_container.started_at))
  ' "${RUN_DIR}/${snapshot}.json" >/dev/null; then
    failure "WORKER_CUTOVER_ORDER_INVALID: v1 worker FinishedAt does not precede v2 worker StartedAt with no overlap"
    return 1
  fi
}

assert_v2_worker_untouched() {
  local snapshot="$1"
  if ! jq -e --arg id "${WORKER_V2_CONTAINER}" '[.[] | select(.id == $id and .labels["ship.version"] == "v_2" and .labels["ship.process"] == "worker" and .running)] | length == 1' "${RUN_DIR}/${snapshot}.json" >/dev/null; then
    failure "UNHEALTHY_V2_WORKER_CHANGED: v2 worker is not the same running container after candidate failure"
    return 1
  fi
}

assert_rollback_workers() {
  local snapshot="$1"
  if ! jq -e --arg old "${WORKER_V2_CONTAINER}" --arg version "${VERSION_ID_1}" '
    ([.[] | select(.labels["ship.version"] == $version and .labels["ship.process"] == "worker" and .running)] | length) == 1 and
    ([.[] | select(.id == $old and .running)] | length) == 0
  ' "${RUN_DIR}/${snapshot}.json" >/dev/null; then
    failure "ROLLBACK_WORKER_SET_INVALID: v1 worker is not running or v2 worker is still running"
    return 1
  fi
}

assert_app_inspect_processes() {
  local inspect_file="${RUN_DIR}/rollback-app-inspect.json"
  if ! run_product_probe_with_timeout "ROLLBACK_APP_INSPECT" "${inspect_file}" 30 fixture_app_inspect; then
    failure "ROLLBACK_APP_INSPECT_FAILED: app inspect --json did not complete"
    return 1
  fi
  if ! jq -e '
    .ok == true and .result.current.version == "v_1" and
    ([.result.processes[] | select(.running == true)] | length) == 3 and
    ([.result.processes[] | select(.name == "web" and .port > 0)] | length) == 1 and
    ([.result.processes[] | select(.name == "api" and .port > 0)] | length) == 1 and
    ([.result.processes[] | select(.name == "worker" and .port == 0)] | length) == 1
  ' "${inspect_file}" >/dev/null; then
    failure "ROLLBACK_APP_INSPECT_INVALID: processes list does not show running web, api, and worker with routed ports"
    return 1
  fi
}

run_multi_fixture() {
  local inspect_file
  export_client_env

  if ! run_product_probe_with_timeout "APP_CREATE" "${RUN_DIR}/app-create.output" 30 fixture_app_create; then
    failure "APP_CREATE_FAILED: app create slice did not complete"
    return 1
  fi
  if ! create_multi_fixture; then
    return 1
  fi
  if ! run_product_probe_with_timeout "APP_INSPECT_INITIAL" "${RUN_DIR}/app-inspect-initial.json" 30 fixture_app_inspect; then
    failure "APP_INSPECT_INITIAL_FAILED: app inspect slice did not complete"
    return 1
  fi
  inspect_file="${RUN_DIR}/app-inspect-initial.json"
  if ! jq -e '.ok == true and .result.id == "a_slice"' "${inspect_file}" >/dev/null; then
    failure "APP_INSPECT_INITIAL_INVALID: app inspect did not return a_slice"
    return 1
  fi

  if ! deploy_success "DEPLOY_V1" "v_1"; then return 1; fi
  if ! assert_routes_eventually "DEPLOY_V1" "mp-web-1" "mp-api-1"; then return 1; fi
  if ! managed_snapshot "DEPLOY_V1"; then return 1; fi
  if ! assert_running_processes "DEPLOY_V1" "v_1"; then return 1; fi
  if ! assert_api_memory "DEPLOY_V1" "v_1"; then return 1; fi
  if ! WORKER_V1_CONTAINER="$(worker_container_for DEPLOY_V1 v_1)"; then
    failure "DEPLOY_V1_WORKER_MISSING: unable to identify the v1 worker container"
    return 1
  fi
  if ! assert_worker_log "DEPLOY_V1" "${WORKER_V1_CONTAINER}"; then return 1; fi

  if ! mutate_marker 2; then return 1; fi
  if ! deploy_success "DEPLOY_V2" "v_2"; then return 1; fi
  if ! assert_routes_once "DEPLOY_V2" "mp-web-2" "mp-api-2"; then return 1; fi
  if ! managed_snapshot "DEPLOY_V2"; then return 1; fi
  if ! assert_running_processes "DEPLOY_V2" "v_2"; then return 1; fi
  if ! WORKER_V2_CONTAINER="$(worker_container_for DEPLOY_V2 v_2)"; then
    failure "DEPLOY_V2_WORKER_MISSING: unable to identify the v2 worker container"
    return 1
  fi
  if ! assert_worker_cutover DEPLOY_V2 "${WORKER_V1_CONTAINER}" "${WORKER_V2_CONTAINER}"; then return 1; fi
  if ! assert_worker_log "DEPLOY_V2" "${WORKER_V2_CONTAINER}"; then return 1; fi

  if ! mutate_unhealthy_api; then return 1; fi
  if ! run_product_probe_with_timeout "UNHEALTHY_CANDIDATE" "${RUN_DIR}/UNHEALTHY_CANDIDATE.wrapper-output" 600 deploy_unhealthy_expect_failure UNHEALTHY_CANDIDATE; then
    failure "UNHEALTHY_CANDIDATE_COMMAND_FAILED: unhealthy deploy probe did not complete"
    return 1
  fi
  if ! assert_unhealthy_candidate; then return 1; fi
  if ! managed_snapshot "UNHEALTHY_AFTER"; then return 1; fi
  if ! assert_no_version_containers "UNHEALTHY_AFTER" "v_3"; then return 1; fi
  if ! assert_current_version "UNHEALTHY_AFTER" "v_2"; then return 1; fi
  if ! assert_routes_once "UNHEALTHY_AFTER" "mp-web-2" "mp-api-2"; then return 1; fi
  if ! assert_v2_worker_untouched "UNHEALTHY_AFTER"; then return 1; fi

  if ! run_product_probe_with_timeout "ROLLBACK" "${RUN_DIR}/ROLLBACK.output" 600 fixture_rollback; then
    failure "ROLLBACK_COMMAND_FAILED: rollback did not complete"
    return 1
  fi
  local rollback_json
  rollback_json="$(tail -n 1 "${RUN_DIR}/ROLLBACK.output")"
  if ! jq -e '.ok == true and .result.success == true and .result.version_id == "v_1" and (.result.deployment_id | test("^d_[1-9][0-9]*$"))' <<<"${rollback_json}" >/dev/null; then
    failure "ROLLBACK_RESULT_INVALID: final operation line was not a successful rollback to v_1"
    return 1
  fi
  DEPLOYMENT_ID_3="$(jq -er '.result.deployment_id' <<<"${rollback_json}")"
  if ! assert_routes_eventually "ROLLBACK" "mp-web-1" "mp-api-1"; then return 1; fi
  if ! managed_snapshot "ROLLBACK"; then return 1; fi
  if ! assert_rollback_workers ROLLBACK; then return 1; fi
  if ! WORKER_ROLLBACK_CONTAINER="$(worker_container_for ROLLBACK v_1)"; then
    failure "ROLLBACK_WORKER_MISSING: unable to identify the rollback worker container"
    return 1
  fi
  if ! assert_worker_log "ROLLBACK" "${WORKER_ROLLBACK_CONTAINER}"; then return 1; fi
  if ! assert_app_inspect_processes; then return 1; fi
}

main() {
  refusal_gate
  run_multi_phase build build_phase
  run_multi_phase pre-clean pre_clean
  run_multi_phase install-box-artifacts install_box_artifacts
  run_multi_phase configure-forced-key configure_forced_key >/dev/null
  run_multi_phase multi-process run_multi_fixture
  printf '%s\n' 'MULTI PROCESS PASS'
}

main "$@"
