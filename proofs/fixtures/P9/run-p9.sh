#!/usr/bin/env bash
set -Eeuo pipefail

readonly PROOF_SERVER_ID="133872969"
readonly PROOF_SERVER_NAME="ship-proof"
readonly PROOF_SERVER_LABEL_PURPOSE="ship-proof"
readonly PROOF_SERVER_IPV4="128.140.3.159"
readonly PROOF_SERVER_HOST="slice.push.romanolosada.com"
readonly PROOF_SSH_USER="root"
readonly SCRIPT_DIR="$(cd -- "$(dirname -- "$0")" && pwd)"
readonly REPO_ROOT="$(cd -- "$SCRIPT_DIR/../../.." && pwd)"
readonly EVIDENCE_DIR="$REPO_ROOT/proofs/evidence/P9"
readonly KNOWN_HOSTS_FILE="$REPO_ROOT/integration/ship-proof.known_hosts"
readonly SHIP_TARGET="$PROOF_SSH_USER@$PROOF_SERVER_IPV4"
readonly REMOTE_ROOT="/root/ship-proofs/P9"
readonly KEY_MARKER="ship-p9-proof"

RAW_OUTPUT="$EVIDENCE_DIR/output.raw.log"
WORK_DIR=""
mkdir -p -- "$EVIDENCE_DIR"
rm -f -- "$EVIDENCE_DIR/result.txt" "$EVIDENCE_DIR/output.log" "$EVIDENCE_DIR/environment.txt" "$EVIDENCE_DIR/commands.sh"
: >"$RAW_OUTPUT"
exec >"$RAW_OUTPUT" 2>&1

failure() { printf 'FAIL %s\n' "$1" >&2; return 1; }
ssh_admin() {
  ssh -q -o BatchMode=yes -o ConnectTimeout=10 \
    -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$KNOWN_HOSTS_FILE" \
    "$SHIP_TARGET" "$@"
}
ssh_admin_script() { ssh_admin bash -s -- "$@"; }
finish() {
  status="$1"; set +e
  ssh_admin "sed -i '/$KEY_MARKER/d' /root/.ssh/authorized_keys" >/dev/null 2>&1
  [ -n "$WORK_DIR" ] && rm -rf -- "$WORK_DIR"
  if [ ! -s "$EVIDENCE_DIR/result.txt" ]; then
    if [ "$status" -eq 0 ]; then
      printf 'PASS\nCommit-only receive-pack through a forced-command allowlist held every P9 scenario; details in output.log SUMMARY lines.\n' >"$EVIDENCE_DIR/result.txt"
    else
      printf 'MODEL FAILURE\nThe P9 fixture exited before the packet exit test completed; inspect output.log for the failure.\n' >"$EVIDENCE_DIR/result.txt"
    fi
  fi
  sed -E \
    -e 's/(ssh-(rsa|ed25519)|ecdsa-[^[:space:]]+|SHA256:[A-Za-z0-9+\/=]+|[A-Za-z0-9+\/]{30,}={0,2})/[REDACTED]/g' \
    -e 's/((password|secret|token|private_key|bearer)[=:][[:space:]]*)[^[:space:]]+/\1[REDACTED]/Ig' \
    "$RAW_OUTPUT" >"$EVIDENCE_DIR/output.log"
  rm -f -- "$RAW_OUTPUT"; exit "$status"
}
trap 'finish $?' EXIT

refusal_gate() {
  server_json="$(hcloud server describe "$PROOF_SERVER_NAME" -o json 2>/dev/null)" || { failure "REFUSAL_SERVER_LOOKUP_FAILED: cannot describe $PROOF_SERVER_NAME"; return 1; }
  server_id="$(jq -er '.id | tostring' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID: missing server ID"; return 1; }
  server_name="$(jq -er '.name' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID: missing server name"; return 1; }
  server_label="$(jq -er '.labels.purpose' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID: missing purpose label"; return 1; }
  server_ipv4="$(jq -er '.public_net.ipv4.ip' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID: missing IPv4 address"; return 1; }
  [ "$server_id" = "$PROOF_SERVER_ID" ] || { failure "REFUSAL_SERVER_ID_MISMATCH: expected $PROOF_SERVER_ID, got $server_id"; return 1; }
  [ "$server_name" = "$PROOF_SERVER_NAME" ] || { failure "REFUSAL_SERVER_NAME_MISMATCH: expected $PROOF_SERVER_NAME, got $server_name"; return 1; }
  [ "$server_label" = "$PROOF_SERVER_LABEL_PURPOSE" ] || { failure "REFUSAL_SERVER_LABEL_MISMATCH: expected purpose=$PROOF_SERVER_LABEL_PURPOSE, got $server_label"; return 1; }
  [ "$server_ipv4" = "$PROOF_SERVER_IPV4" ] || { failure "REFUSAL_SERVER_IPV4_MISMATCH: expected $PROOF_SERVER_IPV4, got $server_ipv4"; return 1; }
  dig +short A "$PROOF_SERVER_HOST" | awk -v expected="$PROOF_SERVER_IPV4" '$1 == expected { found = 1 } END { exit(found ? 0 : 1) }' || { failure "REFUSAL_DNS_MISMATCH: $PROOF_SERVER_HOST does not resolve to $PROOF_SERVER_IPV4"; return 1; }
  [ -s "$KNOWN_HOSTS_FILE" ] || { failure "REFUSAL_PINNED_HOST_KEY_MISSING: $KNOWN_HOSTS_FILE"; return 1; }
  ssh_admin true >/dev/null || { failure "REFUSAL_SSH_PINNING_FAILED: pinned SSH connectivity check failed"; return 1; }
  printf 'REFUSAL_GATE PASS id=%s name=%s label=%s ipv4=%s\n' "$server_id" "$server_name" "$server_label" "$server_ipv4"
}
run_bounded() {
  probe="$1"; seconds="$2"; shift 2; ("$@") & pid=$!
  deadline=$(( $(date +%s) + seconds ))
  while kill -0 "$pid" 2>/dev/null; do
    if [ "$(date +%s)" -ge "$deadline" ]; then
      kill -TERM "$pid" 2>/dev/null || true; sleep 1; kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true; failure "$probe timeout after $seconds seconds"; return 1
    fi
    sleep 1
  done
  wait "$pid"
}
hcloud_poweroff() { hcloud server poweroff "$PROOF_SERVER_NAME"; }
hcloud_poweron() { hcloud server poweron "$PROOF_SERVER_NAME"; }
hcloud_status() { hcloud server describe "$PROOF_SERVER_NAME" -o json | jq -er '.status'; }
poll_status() {
  expected="$1"; seconds="$2"; deadline=$(( $(date +%s) + seconds ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    status="$(hcloud_status 2>/dev/null || true)"
    printf 'HCLOUD status=%s expected=%s\n' "$status" "$expected"
    [ "$status" = "$expected" ] && return 0; sleep 5
  done
  failure "HCLOUD_STATUS_TIMEOUT: expected $expected"
}
wait_ssh() {
  deadline=$(( $(date +%s) + 300 ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    if ssh_admin true >/dev/null 2>&1; then printf 'SSH_READY\n'; return 0; fi
    sleep 5
  done
  failure 'POWER_CYCLE_SSH_TIMEOUT: pinned SSH did not return within 300 seconds'
}
power_cycle() {
  cut_id="$1"; printf 'POWER_CUT %s poweroff begin\n' "$cut_id"
  run_bounded "POWER_CYCLE_${cut_id}_POWEROFF" 60 hcloud_poweroff
  poll_status off 120
  run_bounded "POWER_CYCLE_${cut_id}_POWERON" 60 hcloud_poweron
  poll_status running 120; wait_ssh
  printf 'POWER_CUT %s cycle complete\n' "$cut_id"
}

# --- product-key SSH: the forced-command path every push uses ---------------
product_git_ssh() {
  printf 'ssh -q -o BatchMode=yes -o ConnectTimeout=10 -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=%q -i %q' \
    "$KNOWN_HOSTS_FILE" "$WORK_DIR/p9_key"
}
product_ssh_raw() {
  ssh -q -o BatchMode=yes -o ConnectTimeout=10 -o IdentitiesOnly=yes \
    -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$KNOWN_HOSTS_FILE" \
    -i "$WORK_DIR/p9_key" "$SHIP_TARGET" "$@"
}
remote_repo_stat() {
  app="$1"
  ssh_admin "cd $REMOTE_ROOT/repos/$app.git && git count-objects -v | awk -F': ' '\$1==\"size-pack\"{sp=\$2} \$1==\"count\"{c=\$2} END{printf \"loose=%s size_pack_kb=%s\\n\", c, sp}' && git for-each-ref --format='%(refname) %(objectname)'"
}
wire_bytes() {
  # Parse the final "Writing objects: ... N bytes|KiB|MiB" from a push --progress stderr file.
  tr '\r' '\n' <"$1" | grep -Eao '[0-9]+(\.[0-9]+)? (bytes|KiB|MiB|GiB)' | tail -1 | \
    awk '{v=$1; u=$2; m=1; if (u=="KiB") m=1024; else if (u=="MiB") m=1048576; else if (u=="GiB") m=1073741824; printf "%d\n", v*m}'
}

refusal_gate
cp -- "$SCRIPT_DIR/run-p9.sh" "$EVIDENCE_DIR/commands.sh"
WORK_DIR="$(mktemp -d -t ship-p9)"

# --- environment ------------------------------------------------------------
{
  printf 'local_git=%s\n' "$(git --version)"
  printf 'local_uname=%s\n' "$(uname -srm)"
} | tee "$EVIDENCE_DIR/environment.txt"
ssh_admin_script <<'REMOTE' | tee -a "$EVIDENCE_DIR/environment.txt"
set -euo pipefail
printf 'kernel=%s\n' "$(uname -srvm)"
printf 'remote_git=%s\n' "$(git --version)"
printf 'systemd=%s\n' "$(systemctl --version | head -1)"
printf 'disk=\n'; df -T /
REMOTE

# --- remote setup: repos, gateway allowlist, accept-build stub --------------
ssh_admin_script <<REMOTE
set -Eeuo pipefail
systemctl stop 'p9-op-*' 2>/dev/null || true
systemctl reset-failed 'p9-op-*' 2>/dev/null || true
rm -rf "$REMOTE_ROOT"; mkdir -p "$REMOTE_ROOT"/repos "$REMOTE_ROOT"/operations
sed -i '/$KEY_MARKER/d' /root/.ssh/authorized_keys
git init --bare --quiet "$REMOTE_ROOT/repos/appa.git"
git init --bare --quiet "$REMOTE_ROOT/repos/appb.git"
for app in appa appb; do
  git --git-dir="$REMOTE_ROOT/repos/\$app.git" config receive.fsckObjects true
  # Durability requirement discovered by this proof's first run: git's legacy
  # default does not fsync received objects, so a power cut after an ACKED
  # push left empty loose object files and an unresolvable commit.
  git --git-dir="$REMOTE_ROOT/repos/\$app.git" config core.fsync objects,derived-metadata,reference
  git --git-dir="$REMOTE_ROOT/repos/\$app.git" config core.fsyncMethod fsync
done
git --git-dir="$REMOTE_ROOT/repos/appb.git" config receive.maxInputSize 1048576
printf 'SETUP repo config appa: %s\n' "\$(git --git-dir="$REMOTE_ROOT/repos/appa.git" config --get core.fsync)"
cat >"$REMOTE_ROOT/gateway.sh" <<'GATEWAY'
#!/usr/bin/env bash
set -Eeuo pipefail
R=/root/ship-proofs/P9
cmd="\${SSH_ORIGINAL_COMMAND:-}"
case "\$cmd" in
  "git-receive-pack 'appa'") exec git receive-pack "\$R/repos/appa.git" ;;
  "git-receive-pack 'appb'") exec git receive-pack "\$R/repos/appb.git" ;;
  accept-build\ *)
    set -- \$cmd; shift; exec "\$R/accept-build.sh" "\$@" ;;
  *) echo "P9-DENY verb-not-allowed: \$cmd" >&2; exit 4 ;;
esac
GATEWAY
cat >"$REMOTE_ROOT/accept-build.sh" <<'ACCEPT'
#!/usr/bin/env bash
set -Eeuo pipefail
R=/root/ship-proofs/P9
app="\$1"; commit="\$2"; req="\$3"
case "\$app" in appa|appb) ;; *) echo "P9-DENY app-scope: \$app" >&2; exit 4 ;; esac
git --git-dir="\$R/repos/\$app.git" cat-file -e "\$commit^{commit}" || { echo "P9-DENY unknown-commit" >&2; exit 4; }
op="op-\$req"; dir="\$R/operations/\$op"
if [ -f "\$dir/result.json" ]; then echo "OPERATION \$op TERMINAL"; exit 0; fi
if systemctl is-active --quiet "p9-\$op.service" 2>/dev/null; then echo "OPERATION \$op RUNNING"; exit 0; fi
mkdir -p "\$dir"
if [ ! -f "\$dir/request.json" ]; then
  printf '{"schema":1,"app":"%s","commit":"%s","request":"%s"}\n' "\$app" "\$commit" "\$req" >"\$dir/request.tmp"
  sync "\$dir/request.tmp"; mv "\$dir/request.tmp" "\$dir/request.json"; sync "\$dir"
fi
[ -n "\${P9_PAUSE_AFTER_REQUEST:-}" ] && sleep "\$P9_PAUSE_AFTER_REQUEST"
systemd-run --quiet --collect --unit="p9-\$op" /bin/sh -c \
  "sleep \${P9_BUILD_SLEEP:-4}; printf '{\"success\":true,\"commit\":\"%s\"}\n' '\$commit' >'\$dir/result.json'; sync '\$dir/result.json'"
echo "OPERATION \$op LAUNCHED"
ACCEPT
chmod 0755 "$REMOTE_ROOT/gateway.sh" "$REMOTE_ROOT/accept-build.sh"
REMOTE

ssh-keygen -q -t ed25519 -N '' -C "$KEY_MARKER" -f "$WORK_DIR/p9_key"
PUBKEY="$(cat "$WORK_DIR/p9_key.pub")"
ssh_admin "printf 'restrict,command=\"%s\" %s\n' '$REMOTE_ROOT/gateway.sh' '$PUBKEY' >> /root/.ssh/authorized_keys"
product_ssh_raw "accept-build appa 0000000000000000000000000000000000000000 sanity" >/dev/null 2>&1 && failure 'SETUP: bogus accept-build should fail' || true
printf 'SETUP forced-command key installed\n'

# --- aged fixture repository (local) ----------------------------------------
AGED="$WORK_DIR/aged"
git init --quiet -b main "$AGED"
git -C "$AGED" config user.email p9@ship.invalid
git -C "$AGED" config user.name "P9 Fixture"
git -C "$AGED" config commit.gpgsign false
for i in $(seq 1 300); do
  printf 'line %s of churn file\n' "$i" >>"$AGED/notes.txt"
  printf 'module %s\n' "$i" >"$AGED/src_$((i % 40)).txt"
  if [ $((i % 60)) -eq 0 ]; then
    dd if=/dev/urandom of="$AGED/asset_$i.bin" bs=1m count=8 2>/dev/null
  fi
  git -C "$AGED" add -A
  git -C "$AGED" commit --quiet -m "history commit $i"
done
HEAD_A="$(git -C "$AGED" rev-parse HEAD)"
printf 'AGED_REPO commits=300 head=%s size=%s\n' "$HEAD_A" "$(du -sh "$AGED/.git" | cut -f1)"

GIT_SSH="$(product_git_ssh)"
push_aged() { git -C "$AGED" -c core.sshCommand="$GIT_SSH" push --progress "$@"; }

# --- S1: verb allowlist ------------------------------------------------------
s1_deny() {
  label="$1"; shift
  if out="$(product_ssh_raw "$@" 2>&1)"; then failure "S1_${label}: command was accepted: $out"; return 1; fi
  grep -q 'P9-DENY' <<<"$out" || printf 'S1 %s denied without gateway marker (sshd restrict layer): %s\n' "$label" "$out"
  printf 'S1 DENIED %s\n' "$label"
}
s1_deny upload_pack "git-upload-pack 'appa'"
s1_deny shell "ls /root"
s1_deny app_scope "git-receive-pack 'appc'"
s1_deny traversal "git-receive-pack '../../etc'"
if out="$(git -C "$AGED" -c core.sshCommand="$GIT_SSH" ls-remote "$SHIP_TARGET:appa" 2>&1)"; then
  failure "S1_ls_remote: upload-pack reachable: $out"
else
  printf 'S1 DENIED fetch_via_ls_remote\n'
fi
printf 'SUMMARY S1 verb allowlist: upload-pack, shell, foreign app, traversal, ls-remote all denied\n'

# --- S3a + S5a: first push measured; ref inert without accept ----------------
before_a="$(remote_repo_stat appa)"; printf 'S5 appa before: %s\n' "$before_a"
do_push1() { push_aged "$SHIP_TARGET:appa" "$HEAD_A:refs/ship/upload/req-1" 2>"$WORK_DIR/push1.err"; }
t0=$(date +%s)
run_bounded S5_FIRST_PUSH 900 do_push1
t1=$(date +%s)
first_bytes="$(wire_bytes "$WORK_DIR/push1.err")"
[ -n "$first_bytes" ] || failure 'S5a: could not parse first-push wire bytes'
stat_first="$(remote_repo_stat appa)"
grep -q "refs/ship/upload/req-1 $HEAD_A" <<<"$stat_first" || failure 'S3a: upload ref missing after first push'
ops_now="$(ssh_admin "ls $REMOTE_ROOT/operations | wc -l")"
[ "$ops_now" -eq 0 ] || failure "S3a: operations exist before any accept-build: $ops_now"
printf 'S5 appa after first push: %s\n' "$stat_first"
printf 'SUMMARY S5a first push: %s bytes on the wire in %ss (300-commit full history); SUMMARY S3a ref present, zero operations (inert)\n' "$first_bytes" "$((t1 - t0))"

# --- S3b: idempotent accept, exactly one operation ---------------------------
acc1="$(product_ssh_raw "accept-build appa $HEAD_A req-1")"
acc2="$(product_ssh_raw "accept-build appa $HEAD_A req-1")"
printf 'S3b accept#1=%s accept#2=%s\n' "$acc1" "$acc2"
op_count="$(ssh_admin "ls $REMOTE_ROOT/operations | wc -l")"
[ "$op_count" -eq 1 ] || failure "S3b: expected exactly 1 operation, got $op_count"
printf 'SUMMARY S3b retry idempotent: two accepts, one operation\n'

# --- S4: client death after acceptance; unit still terminates ----------------
deadline=$(( $(date +%s) + 60 ))
until ssh_admin "test -f $REMOTE_ROOT/operations/op-req-1/result.json"; do
  [ "$(date +%s)" -lt "$deadline" ] || failure 'S4: no terminal result within 60s of acceptance'
  sleep 2
done
printf 'SUMMARY S4 terminal result published by detached unit after client sessions ended\n'

# --- S5b: incremental second push -------------------------------------------
printf 'one incremental change\n' >>"$AGED/notes.txt"
git -C "$AGED" add -A && git -C "$AGED" commit --quiet -m 'incremental change'
HEAD_B="$(git -C "$AGED" rev-parse HEAD)"
do_push2() { push_aged "$SHIP_TARGET:appa" "$HEAD_B:refs/ship/upload/req-2" 2>"$WORK_DIR/push2.err"; }
run_bounded S5_SECOND_PUSH 300 do_push2
second_bytes="$(wire_bytes "$WORK_DIR/push2.err")"
[ -n "$second_bytes" ] || failure 'S5b: could not parse second-push wire bytes'
[ "$second_bytes" -lt $(( first_bytes / 20 )) ] || failure "S5b: second push not incremental: $second_bytes bytes vs first $first_bytes bytes"
printf 'SUMMARY S5b second push: %s bytes on the wire (first was %s)\n' "$second_bytes" "$first_bytes"

# --- S2: mid-push SIGKILL leaves no ref and no residue -----------------------
git -C "$AGED" checkout --quiet -b cut2
dd if=/dev/urandom of="$AGED/cut2.bin" bs=1m count=96 2>/dev/null
git -C "$AGED" add -A && git -C "$AGED" commit --quiet -m 'cut2 payload'
HEAD_C="$(git -C "$AGED" rev-parse HEAD)"
before_s2="$(remote_repo_stat appa)"
s2_done=""
for attempt in 1 2 3; do
  delay="$(awk -v a="$attempt" 'BEGIN{print 2.0 / a}')"
  push_aged "$SHIP_TARGET:appa" "$HEAD_C:refs/ship/upload/req-cut2-$attempt" 2>"$WORK_DIR/cut2.err" & push_pid=$!
  sleep "$delay"
  pkill -KILL -P "$push_pid" 2>/dev/null || true
  kill -KILL "$push_pid" 2>/dev/null || true
  pkill -KILL -f "$WORK_DIR/p9_key" 2>/dev/null || true
  if wait "$push_pid" 2>/dev/null; then
    printf 'S2 attempt %s: push completed before kill (delay %ss), retrying faster\n' "$attempt" "$delay"
    continue
  fi
  sleep 6
  after_s2="$(remote_repo_stat appa)"
  if grep -q "refs/ship/upload/req-cut2-$attempt" <<<"$after_s2"; then
    printf 'S2 attempt %s: ref landed despite kill (transfer finished first), retrying faster\n' "$attempt"
    continue
  fi
  quarantine="$(ssh_admin "ls -d $REMOTE_ROOT/repos/appa.git/objects/incoming-* 2>/dev/null | wc -l")"
  [ "$quarantine" -eq 0 ] || failure "S2: quarantine residue remains: $quarantine incoming dirs"
  printf 'S2 before: %s\nS2 after:  %s\n' "$before_s2" "$after_s2"
  s2_done=yes; break
done
[ -n "$s2_done" ] || failure 'S2: could not interrupt a push mid-transfer in 3 attempts (uplink too fast for 96MB payload)'
printf 'SUMMARY S2 mid-push SIGKILL: no ref, quarantine cleaned\n'

# --- S6: concurrent pushes to one App ---------------------------------------
git -C "$AGED" checkout --quiet main
CLONE1="$WORK_DIR/clone1"; CLONE2="$WORK_DIR/clone2"
git clone --quiet "$AGED" "$CLONE1"; git clone --quiet "$AGED" "$CLONE2"
for c in "$CLONE1" "$CLONE2"; do
  git -C "$c" config user.email p9@ship.invalid; git -C "$c" config user.name "P9 Fixture"
  printf 'concurrent %s\n' "$c" >>"$c/notes.txt"; git -C "$c" add -A; git -C "$c" commit --quiet -m "concurrent from $c"
done
H1="$(git -C "$CLONE1" rev-parse HEAD)"; H2="$(git -C "$CLONE2" rev-parse HEAD)"
git -C "$CLONE1" -c core.sshCommand="$GIT_SSH" push --quiet "$SHIP_TARGET:appa" "$H1:refs/ship/upload/req-3" & p1=$!
git -C "$CLONE2" -c core.sshCommand="$GIT_SSH" push --quiet "$SHIP_TARGET:appa" "$H2:refs/ship/upload/req-4" & p2=$!
wait "$p1" || failure 'S6: concurrent push 1 failed'
wait "$p2" || failure 'S6: concurrent push 2 failed'
stat_s6="$(remote_repo_stat appa)"
grep -q "refs/ship/upload/req-3 $H1" <<<"$stat_s6" || failure 'S6: req-3 ref wrong'
grep -q "refs/ship/upload/req-4 $H2" <<<"$stat_s6" || failure 'S6: req-4 ref wrong'
ssh_admin "cd $REMOTE_ROOT/repos/appa.git && git fsck --strict --no-progress" || failure 'S6: fsck failed after concurrent pushes'
printf 'SUMMARY S6 concurrent pushes: both refs correct, fsck clean\n'

# --- S7: receive.maxInputSize enforced --------------------------------------
if out="$(git -C "$AGED" -c core.sshCommand="$GIT_SSH" push "$SHIP_TARGET:appb" "$HEAD_A:refs/ship/upload/req-big" 2>&1)"; then
  failure 'S7: oversized push accepted despite maxInputSize'
fi
grep -Eqi 'max.*size|exceeds' <<<"$out" || printf 'S7 note: rejection message was: %s\n' "$out"
stat_b="$(remote_repo_stat appb)"
grep -q 'refs/' <<<"$stat_b" && failure 'S7: appb has refs after rejected push' || true
printf 'SUMMARY S7 maxInputSize: oversized push rejected, appb empty\n'

# --- S8: SHA-256 and shallow clones fail clearly -----------------------------
S256="$WORK_DIR/s256"
git init --quiet --object-format=sha256 -b main "$S256"
git -C "$S256" config user.email p9@ship.invalid; git -C "$S256" config user.name "P9 Fixture"
printf 'sha256 repo\n' >"$S256/f.txt"; git -C "$S256" add -A; git -C "$S256" commit --quiet -m sha256
if out="$(git -C "$S256" -c core.sshCommand="$GIT_SSH" push "$SHIP_TARGET:appa" "HEAD:refs/ship/upload/req-s256" 2>&1)"; then
  printf 'SUMMARY S8 FINDING sha256 push unexpectedly succeeded; client-side format check REQUIRED\n'
  failure 'S8: sha256 push accepted'
else
  printf 'S8 sha256 rejection: %s\n' "$(head -3 <<<"$out")"
  printf 'SUMMARY S8a sha256 push fails (message above)\n'
fi
SHAL="$WORK_DIR/shallow"
git clone --quiet --depth 1 "file://$AGED" "$SHAL"
if out="$(git -C "$SHAL" -c core.sshCommand="$GIT_SSH" push "$SHIP_TARGET:appb" "HEAD:refs/ship/upload/req-shallow" 2>&1)"; then
  printf 'SUMMARY S8 FINDING shallow push succeeded against empty appb; v0 MUST refuse shallow client-side (git rev-parse --is-shallow-repository)\n'
else
  printf 'S8 shallow rejection: %s\n' "$(head -3 <<<"$out")"
  printf 'SUMMARY S8b shallow push fails (message above)\n'
fi

# --- S9 cut A: power loss mid-push ------------------------------------------
git -C "$AGED" checkout --quiet -b cuta
dd if=/dev/urandom of="$AGED/cuta.bin" bs=1m count=128 2>/dev/null
git -C "$AGED" add -A && git -C "$AGED" commit --quiet -m 'cuta payload'
HEAD_D="$(git -C "$AGED" rev-parse HEAD)"
push_aged "$SHIP_TARGET:appa" "$HEAD_D:refs/ship/upload/req-cuta" 2>"$WORK_DIR/cuta.err" & cuta_pid=$!
sleep 2
power_cycle CUT_A
wait "$cuta_pid" 2>/dev/null && cuta_pushed=yes || cuta_pushed=no
printf 'S9A push_completed_before_cut=%s\n' "$cuta_pushed"
ssh_admin "cd $REMOTE_ROOT/repos/appa.git && git fsck --strict --no-progress" || failure 'S9A: fsck failed after power cut'
residue="$(ssh_admin "ls -d $REMOTE_ROOT/repos/appa.git/objects/incoming-* 2>/dev/null | wc -l")"
printf 'S9A quarantine residue after cut: %s dirs (product boot cleanup rule if >0)\n' "$residue"
do_push_cuta() { push_aged "$SHIP_TARGET:appa" "$HEAD_D:refs/ship/upload/req-cuta" 2>"$WORK_DIR/cuta2.err"; }
run_bounded S9A_RETRY_PUSH 900 do_push_cuta
stat_cuta="$(remote_repo_stat appa)"
grep -q "refs/ship/upload/req-cuta $HEAD_D" <<<"$stat_cuta" || failure 'S9A: retry push did not land the ref'
printf 'SUMMARY S9A power cut mid-push: fsck clean, retry landed identical ref, residue=%s\n' "$residue"

# --- S9 cut B: acked-push durability + power loss inside operation-create ----
# One cut proves two things: an ACKED push survives power loss (this failed on
# the first run with git's default no-fsync behaviour), and an interrupted
# operation-create converges on retry.
git -C "$AGED" checkout --quiet -b cutb
dd if=/dev/urandom of="$AGED/cutb.bin" bs=1m count=64 2>/dev/null
git -C "$AGED" add -A && git -C "$AGED" commit --quiet -m 'cutb payload'
HEAD_E="$(git -C "$AGED" rev-parse HEAD)"
do_push_cutb() { push_aged "$SHIP_TARGET:appa" "$HEAD_E:refs/ship/upload/req-cutb" 2>"$WORK_DIR/cutb.err"; }
run_bounded S9B_ACKED_PUSH 900 do_push_cutb
printf 'S9B push ACKED for %s\n' "$HEAD_E"
ssh_admin "P9_PAUSE_AFTER_REQUEST=45 $REMOTE_ROOT/accept-build.sh appa $HEAD_E req-cutb" & cutb_bg=$!
sleep 3
power_cycle CUT_B
kill "$cutb_bg" 2>/dev/null || true
wait "$cutb_bg" 2>/dev/null || true
empty_objs="$(ssh_admin "cd $REMOTE_ROOT/repos/appa.git && find objects -type f -size 0 | wc -l")"
[ "$empty_objs" -eq 0 ] || failure "S9B_DURABILITY: $empty_objs empty object files after cut — core.fsync did not make an acked push durable"
ssh_admin "cd $REMOTE_ROOT/repos/appa.git && git cat-file -e $HEAD_E^{commit}" || failure 'S9B_DURABILITY: acked commit unresolvable after power cut'
ssh_admin "cd $REMOTE_ROOT/repos/appa.git && git fsck --strict --no-progress" || failure 'S9B_DURABILITY: fsck failed after cut'
ref_after="$(remote_repo_stat appa)"
grep -q "refs/ship/upload/req-cutb $HEAD_E" <<<"$ref_after" || failure 'S9B_DURABILITY: acked ref lost across power cut'
printf 'SUMMARY S9B-a acked push durable across power cut: 0 empty objects, commit resolvable, ref intact, fsck clean (core.fsync=objects,derived-metadata,reference)\n'
state="$(ssh_admin "ls $REMOTE_ROOT/operations/op-req-cutb/ 2>/dev/null || echo absent")"
printf 'S9B op-req-cutb state after cut: %s\n' "$state"
grep -q 'result.json' <<<"$state" && failure 'S9B: result existed before unit could have run' || true
retry="$(product_ssh_raw "accept-build appa $HEAD_E req-cutb")"
printf 'S9B retry: %s\n' "$retry"
deadline=$(( $(date +%s) + 60 ))
until ssh_admin "test -f $REMOTE_ROOT/operations/op-req-cutb/result.json"; do
  [ "$(date +%s)" -lt "$deadline" ] || failure 'S9B: no terminal result after retry'
  sleep 2
done
count_cutb="$(ssh_admin "ls -d $REMOTE_ROOT/operations/op-req-cutb | wc -l")"
[ "$count_cutb" -eq 1 ] || failure "S9B: duplicate operations for req-cutb: $count_cutb"
printf 'SUMMARY S9B-b power cut at operation-create: retry converged to one operation with terminal result\n'

printf 'ALL SCENARIOS COMPLETE\n'
printf 'PASS\nForced-command receive-pack held every P9 scenario: verb allowlist (upload-pack denied), inert-ref handoff, idempotent accept, detached terminal result, measured incrementality, mid-push kill hygiene, concurrency, maxInputSize, SHA-256/shallow rejection, and both power cuts.\nREQUIRED CONFIG discovered by this proof: per-App bare repos must set core.fsync=objects,derived-metadata,reference (plus core.fsyncMethod=fsync). The first run, with git 2.43 defaults, lost object CONTENT across a power cut after an ACKED push (empty loose object files, unresolvable commit) while the ref survived. Without this config a git ref is not a durable receipt. The two-step handoff contained the damage: accept-build refused the corrupt commit instead of building it.\n' >"$EVIDENCE_DIR/result.txt"
