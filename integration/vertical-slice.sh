#!/usr/bin/env bash
set -euo pipefail

source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/lib.sh"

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

run_slice() {
  local inspect_json box_json
  export_client_env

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
  create_fixture_repository "${FIXTURE_DIR}" "ship-slice-ok"
  (cd -- "${FIXTURE_DIR}" && git branch -M main && git add -A && git commit -qm fixture)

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
  if [[ "${image_projection}" != "${digest_1}" ]] || ! jq -e --arg d "${digest_1}" '.image_digest == $d and .processes[0].name == "web" and .processes[0].port == 8000 and .processes[0].healthcheck_http == "/up" and .vars == {} and .routes[0].host == "slice.push.romanolosada.com" and .routes[0].path == "/" and .routes[0].process == "web"' "${version_record_1}" >/dev/null; then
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

  local source_commit_1
  source_commit_1="$(jq -er '.source_commit' "${version_record_1}")"
  if ! ssh_proof cat /var/lib/ship/apps/a_slice/versions/v_2/version.json >"${RUN_DIR}/version-2.json" || ! jq -e --arg c "${source_commit_1}" --arg d "${digest_1}" '.source_commit == $c and .image_digest == $d' "${RUN_DIR}/version-2.json" >/dev/null; then failure "RUN_SLICE_VERSION_REPLAY_MISMATCH: unchanged source did not replay the same commit and image"; return 1; fi

  if ! run_product_probe_with_timeout "RUN_SLICE_OPERATION_NOT_FOUND" "${RUN_DIR}/missing-operation-output" 30 fixture_missing_operation; then return 1; fi
  missing_status="$(<"${RUN_DIR}/missing-operation-status")"
  if (( missing_status == 0 )) || ! jq -e '.ok == false and .error.code == "not_found"' < <(tail -n 1 "${RUN_DIR}/missing-operation-output") >/dev/null; then failure "RUN_SLICE_OPERATION_NOT_FOUND_NOT_REPORTED: missing operation did not return named not_found envelope"; return 1; fi

  run_slice_box_content_refusal_gitlink_bypass
}

run_slice_box_content_refusal_gitlink_bypass() {
  local bypass_dir base_commit commit source_request request_json response_1 response_2
  local message_1 message_2 operations_before operations_after versions_before versions_after ssh_command
  bypass_dir="${RUN_DIR}/gitlink-bypass-fixture"
  mkdir -p -- "${bypass_dir}"
  if ! (cd -- "${bypass_dir}" &&
    git init -q &&
    git config user.name "Ship proof" &&
    git config user.email "ship-proof@example.invalid" &&
    printf '%s\n' 'FROM docker.io/library/python:3-alpine' >Dockerfile &&
    printf '%s\n' 'app = "slice"' >app.toml &&
    git add Dockerfile app.toml &&
    git commit -qm gitlink-base); then
    failure "RUN_SLICE_BOX_CONTENT_REFUSAL_GITLINK_BYPASS_FIXTURE_FAILED: unable to create the clean base commit"
    return 1
  fi
  base_commit="$(cd -- "${bypass_dir}" && git rev-parse HEAD)"
  if ! (cd -- "${bypass_dir}" &&
    git update-index --add --cacheinfo "160000,${base_commit},vendor/dep" &&
    git commit -qm gitlink-content); then
    failure "RUN_SLICE_BOX_CONTENT_REFUSAL_GITLINK_BYPASS_COMMIT_FAILED: unable to create the gitlink commit"
    return 1
  fi
  commit="$(cd -- "${bypass_dir}" && git rev-parse HEAD)"
  source_request="bbbbbbbbbbbbbbbbbbbbbbbbbb"
  ssh_command="ssh -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile='${SHIP_KNOWN_HOSTS}' -i '${PRODUCT_IDENTITY}'"
  if ! (cd -- "${bypass_dir}" && git -c "core.sshCommand=${ssh_command}" push --quiet "${SHIP_TARGET}:slice" "${commit}:refs/ship/upload/${source_request}"); then
    failure "RUN_SLICE_BOX_CONTENT_REFUSAL_GITLINK_BYPASS_PUSH_FAILED: direct push to the upload ref was refused"
    return 1
  fi

  operations_before="$(ssh_proof_script <<'EOF'
find /var/lib/ship/operations -mindepth 1 -maxdepth 1 -type d -printf '%f\n' 2>/dev/null | sort
EOF
)"
  versions_before="$(ssh_proof_script <<'EOF'
find /var/lib/ship/apps/a_slice/versions -mindepth 1 -maxdepth 1 -type d -printf '%f\n' 2>/dev/null | sort
EOF
)"
  request_json="$(jq -cn --arg request_id "${source_request}" --arg commit "${commit}" '{protocol:1,request_id:$request_id,action:"version.create",app:"slice",args:{commit:$commit,source_request:$request_id},body_kind:"none",body_bytes:0,body_sha256:"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",client_version:"integration-bypass"}')"
  if ! response_1="$(printf '%s\n' "${request_json}" | ssh_product)" || ! response_2="$(printf '%s\n' "${request_json}" | ssh_product)"; then
    failure "RUN_SLICE_BOX_CONTENT_REFUSAL_GITLINK_BYPASS_REQUEST_FAILED: direct version.create request did not return a response"
    return 1
  fi
  if ! jq -e '.ok == false and .error.code == "unsupported" and (.error.message | contains("v0 does not deploy submodule content")) and (.error.message | contains("vendor/dep"))' <<<"${response_1}" >/dev/null; then
    failure "RUN_SLICE_BOX_CONTENT_REFUSAL_GITLINK_BYPASS_NOT_REFUSED: version.create did not name the gitlink refusal"
    return 1
  fi
  message_1="$(jq -er '.error.message' <<<"${response_1}")"
  message_2="$(jq -er '.error.message' <<<"${response_2}")"
  if [[ "${message_1}" != "${message_2}" ]]; then
    failure "RUN_SLICE_BOX_CONTENT_REFUSAL_GITLINK_BYPASS_RETRY_CHANGED: retry returned a different refusal"
    return 1
  fi
  operations_after="$(ssh_proof_script <<'EOF'
find /var/lib/ship/operations -mindepth 1 -maxdepth 1 -type d -printf '%f\n' 2>/dev/null | sort
EOF
)"
  versions_after="$(ssh_proof_script <<'EOF'
find /var/lib/ship/apps/a_slice/versions -mindepth 1 -maxdepth 1 -type d -printf '%f\n' 2>/dev/null | sort
EOF
)"
  if [[ "${operations_before}" != "${operations_after}" || "${versions_before}" != "${versions_after}" ]]; then
    failure "RUN_SLICE_BOX_CONTENT_REFUSAL_GITLINK_BYPASS_STATE_CREATED: refusal created an operation or Version"
    return 1
  fi
}

run_slice_deploy() {
  local deploy_json active_http route_count route_id route_identity route_host route_dial
  local container_ids container_id container_json version_record spec_digest inspect_json
  export_client_env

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

  container_ids="$(ssh_proof_script <<'EOF'
podman ps --filter label=ship.managed=true --filter label=ship.app=a_slice --format '{{.ID}}'
EOF
)"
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

  if ! active_http="$(ssh_proof_script <<'EOF'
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
  if ! jq -e --arg d "${DEPLOYMENT_ID}" --arg v "${VERSION_ID}" --arg h "${PROOF_SERVER_HOST}" --arg p "$(<"${RUN_DIR}/route-port")" '.result.current.deployment == $d and .result.current.version == $v and .result.processes[0].running == true and .result.processes[0].port == ($p | tonumber) and .result.route.host == $h' <<<"${inspect_json}" >/dev/null; then
    failure "RUN_SLICE_INSPECT_DEPLOYED_INVALID: inspect disagrees with current, runtime, or Caddy route"; return 1
  fi
}

verify_invariants() {
  local deploy_json active_http route_id route_identity inspect_json
  local deployment_id_2 operation_2
  export_client_env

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
  if ! active_http="$(ssh_proof_script <<'EOF'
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
  export_client_env

  if ! ssh_proof cat /var/lib/ship/apps/a_slice/current >"${RUN_DIR}/unhealthy-current-before"; then
    failure "VERIFY_UNHEALTHY_CURRENT_CAPTURE_FAILED: unable to capture the pre-state current ref"
    return 1
  fi
  if ! printf '%s\n' d_2 | cmp -s - "${RUN_DIR}/unhealthy-current-before"; then
    failure "VERIFY_UNHEALTHY_CURRENT_PRESTATE_INVALID: expected pre-state current ref d_2"
    return 1
  fi
  if ! ssh_proof_script <<'EOF' >"${RUN_DIR}/unhealthy-caddy-before"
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
  if ! (cd -- "${FIXTURE_DIR}" && git add -A && git commit -qm fixture-unhealthy); then
    failure "VERIFY_UNHEALTHY_FIXTURE_COMMIT_FAILED: unable to commit the unhealthy fixture candidate"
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
    if [[ -n "$(ssh_proof_script "${failed_version_id}" <<'EOF'
podman ps -aq --filter "label=ship.version=$1"
EOF
)" ]]; then
      failure "VERIFY_UNHEALTHY_CANDIDATE_REMAINS: failed candidate container still exists"
      return 1
    fi
  else
    failure "VERIFY_UNHEALTHY_VERSION_ID_INVALID: failed result did not contain a Version ID"
    return 1
  fi
  if [[ -z "$(ssh_proof_script "${VERSION_ID_2}" <<'EOF'
podman ps -q --filter label=ship.managed=true --filter "label=ship.version=$1"
EOF
)" ]]; then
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
  if ! active_http="$(ssh_proof_script <<'EOF'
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
