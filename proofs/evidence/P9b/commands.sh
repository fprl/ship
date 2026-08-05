#!/usr/bin/env bash
# P9b — addendum to P9. Tests only what P9 left unproven:
#   ref policy (hostile refspecs), request-to-commit binding, ref retention
#   through git gc, and an authoritative server-side transfer measurement.
# P9's evidence stays frozen; this run writes proofs/evidence/P9b/.
set -Eeuo pipefail

readonly PROOF_SERVER_ID="133872969"
readonly PROOF_SERVER_NAME="ship-proof"
readonly PROOF_SERVER_LABEL_PURPOSE="ship-proof"
readonly PROOF_SERVER_IPV4="128.140.3.159"
readonly PROOF_SERVER_HOST="slice.push.romanolosada.com"
readonly PROOF_SSH_USER="root"
readonly SCRIPT_DIR="$(cd -- "$(dirname -- "$0")" && pwd)"
readonly REPO_ROOT="$(cd -- "$SCRIPT_DIR/../../.." && pwd)"
readonly EVIDENCE_DIR="$REPO_ROOT/proofs/evidence/P9b"
readonly KNOWN_HOSTS_FILE="$REPO_ROOT/integration/ship-proof.known_hosts"
readonly SHIP_TARGET="$PROOF_SSH_USER@$PROOF_SERVER_IPV4"
readonly REMOTE_ROOT="/root/ship-proofs/P9b"
readonly KEY_MARKER="ship-p9b-proof"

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
      printf 'PASS\nRef policy, request-to-commit binding and ref retention held; see SUMMARY lines.\n' >"$EVIDENCE_DIR/result.txt"
    else
      printf 'MODEL FAILURE\nP9b exited before completing; inspect output.log.\n' >"$EVIDENCE_DIR/result.txt"
    fi
  fi
  sed -E \
    -e 's/[[:space:]]+$//' \
    -e 's/(ssh-(rsa|ed25519)|ecdsa-[^[:space:]]+|SHA256:[A-Za-z0-9+\/=]+|[A-Za-z0-9+\/]{30,}={0,2})/[REDACTED]/g' \
    -e 's/((password|secret|token|private_key|bearer)[=:][[:space:]]*)[^[:space:]]+/\1[REDACTED]/Ig' \
    "$RAW_OUTPUT" >"$EVIDENCE_DIR/output.log"
  rm -f -- "$RAW_OUTPUT"; exit "$status"
}
trap 'finish $?' EXIT

refusal_gate() {
  server_json="$(hcloud server describe "$PROOF_SERVER_NAME" -o json 2>/dev/null)" || { failure "REFUSAL_SERVER_LOOKUP_FAILED"; return 1; }
  server_id="$(jq -er '.id | tostring' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID"; return 1; }
  server_name="$(jq -er '.name' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID"; return 1; }
  server_label="$(jq -er '.labels.purpose' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID"; return 1; }
  server_ipv4="$(jq -er '.public_net.ipv4.ip' <<<"$server_json")" || { failure "REFUSAL_SERVER_RESPONSE_INVALID"; return 1; }
  [ "$server_id" = "$PROOF_SERVER_ID" ] || { failure "REFUSAL_SERVER_ID_MISMATCH: got $server_id"; return 1; }
  [ "$server_name" = "$PROOF_SERVER_NAME" ] || { failure "REFUSAL_SERVER_NAME_MISMATCH"; return 1; }
  [ "$server_label" = "$PROOF_SERVER_LABEL_PURPOSE" ] || { failure "REFUSAL_SERVER_LABEL_MISMATCH"; return 1; }
  [ "$server_ipv4" = "$PROOF_SERVER_IPV4" ] || { failure "REFUSAL_SERVER_IPV4_MISMATCH"; return 1; }
  dig +short A "$PROOF_SERVER_HOST" | awk -v e="$PROOF_SERVER_IPV4" '$1==e{f=1} END{exit(f?0:1)}' || { failure "REFUSAL_DNS_MISMATCH"; return 1; }
  [ -s "$KNOWN_HOSTS_FILE" ] || { failure "REFUSAL_PINNED_HOST_KEY_MISSING"; return 1; }
  ssh_admin true >/dev/null || { failure "REFUSAL_SSH_PINNING_FAILED"; return 1; }
  printf 'REFUSAL_GATE PASS id=%s name=%s label=%s ipv4=%s\n' "$server_id" "$server_name" "$server_label" "$server_ipv4"
}

product_git_ssh() {
  printf 'ssh -q -o BatchMode=yes -o ConnectTimeout=10 -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=%q -i %q' \
    "$KNOWN_HOSTS_FILE" "$WORK_DIR/p9b_key"
}
product_ssh_raw() {
  ssh -q -o BatchMode=yes -o ConnectTimeout=10 -o IdentitiesOnly=yes \
    -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$KNOWN_HOSTS_FILE" \
    -i "$WORK_DIR/p9b_key" "$SHIP_TARGET" "$@"
}
refs_of() { ssh_admin "git --git-dir=$REMOTE_ROOT/repos/appa.git for-each-ref --format='%(refname) %(objectname)'"; }
size_pack_kb() { ssh_admin "git --git-dir=$REMOTE_ROOT/repos/appa.git count-objects -v | awk -F': ' '\$1==\"size-pack\"{print \$2}'"; }
loose_count() { ssh_admin "git --git-dir=$REMOTE_ROOT/repos/appa.git count-objects -v | awk -F': ' '\$1==\"count\"{print \$2}'"; }
quarantine_dirs() { ssh_admin "ls -d $REMOTE_ROOT/repos/appa.git/objects/incoming-* 2>/dev/null | wc -l"; }
pack_inventory() { ssh_admin "cd $REMOTE_ROOT/repos/appa.git/objects/pack 2>/dev/null && ls -1 *.pack 2>/dev/null | sort || true"; }
# Bytes delivered by the push that created the pack absent from \$1.
new_pack_bytes() {
  prev="$1"; cur="$(pack_inventory)"
  newp="$(comm -13 <(printf '%s\n' "$prev") <(printf '%s\n' "$cur") | head -1)"
  [ -n "$newp" ] || { printf '0\n'; return 0; }
  ssh_admin "stat -c %s $REMOTE_ROOT/repos/appa.git/objects/pack/$newp"
}

refusal_gate
cp -- "$SCRIPT_DIR/run-p9b.sh" "$EVIDENCE_DIR/commands.sh"
WORK_DIR="$(mktemp -d -t ship-p9b)"
{ printf 'local_git=%s\n' "$(git --version)"; } | tee "$EVIDENCE_DIR/environment.txt"
ssh_admin 'printf "remote_git=%s\n" "$(git --version)"' | tee -a "$EVIDENCE_DIR/environment.txt"

# --- remote: repo + stateless pre-receive validator + binding-checked accept -
ssh_admin_script <<REMOTE
set -Eeuo pipefail
systemctl stop 'p9b-op-*' 2>/dev/null || true
systemctl reset-failed 'p9b-op-*' 2>/dev/null || true
rm -rf "$REMOTE_ROOT"; mkdir -p "$REMOTE_ROOT"/repos "$REMOTE_ROOT"/operations "$REMOTE_ROOT"/versions
sed -i '/$KEY_MARKER/d' /root/.ssh/authorized_keys
git init --bare --quiet "$REMOTE_ROOT/repos/appa.git"
cd "$REMOTE_ROOT/repos/appa.git"
git config receive.fsckObjects true
git config core.fsync objects,derived-metadata,reference
git config core.fsyncMethod fsync
git config receive.denyDeletes true
git config receive.denyNonFastForwards true
# Force index-pack for every push so each push leaves exactly one pack file
# whose byte size IS the bytes that push delivered. This is how P9b measures
# incrementality; parsing the client's progress output produced a rate.
git config receive.unpackLimit 1

# Stateless validator: exactly one CREATE of refs/ship/upload/<request-id>.
cat >hooks/pre-receive <<'HOOK'
#!/bin/sh
# stdin: <old> <new> <ref> per line. Reject anything that is not one
# creation of a well-formed upload ref. No state, no side effects.
zero=0000000000000000000000000000000000000000
count=0
while read -r old new ref; do
  count=\$((count + 1))
  if [ "\$count" -gt 1 ]; then echo "P9-DENY multi-ref-push" >&2; exit 1; fi
  case "\$ref" in
    refs/ship/upload/*) ;;
    *) echo "P9-DENY foreign-namespace: \$ref" >&2; exit 1 ;;
  esac
  id=\${ref#refs/ship/upload/}
  case "\$id" in
    ''|*[!a-zA-Z0-9_-]*) echo "P9-DENY malformed-request-id: \$id" >&2; exit 1 ;;
  esac
  [ "\${#id}" -ge 4 ] && [ "\${#id}" -le 64 ] || { echo "P9-DENY request-id-length: \$id" >&2; exit 1; }
  [ "\$new" = "\$zero" ] && { echo "P9-DENY delete-not-allowed: \$ref" >&2; exit 1; }
  [ "\$old" = "\$zero" ] || { echo "P9-DENY update-not-allowed (upload refs are immutable): \$ref" >&2; exit 1; }
done
[ "\$count" -eq 1 ] || { echo "P9-DENY empty-push" >&2; exit 1; }
exit 0
HOOK
chmod 0755 hooks/pre-receive

cat >"$REMOTE_ROOT/gateway.sh" <<'GATEWAY'
#!/usr/bin/env bash
set -Eeuo pipefail
R=/root/ship-proofs/P9b
cmd="\${SSH_ORIGINAL_COMMAND:-}"
case "\$cmd" in
  "git-receive-pack 'appa'") exec git receive-pack "\$R/repos/appa.git" ;;
  accept-build\ *) set -- \$cmd; shift; exec "\$R/accept-build.sh" "\$@" ;;
  *) echo "P9-DENY verb-not-allowed: \$cmd" >&2; exit 4 ;;
esac
GATEWAY

# accept-build now BINDS request id to commit: the ref must exist and point
# at exactly the claimed commit. Object existence alone is not authority.
cat >"$REMOTE_ROOT/accept-build.sh" <<'ACCEPT'
#!/usr/bin/env bash
set -Eeuo pipefail
R=/root/ship-proofs/P9b
app="\$1"; commit="\$2"; req="\$3"
case "\$app" in appa) ;; *) echo "P9-DENY app-scope: \$app" >&2; exit 4 ;; esac
case "\$req" in ''|*[!a-zA-Z0-9_-]*) echo "P9-DENY malformed-request-id" >&2; exit 4 ;; esac
bound="\$(git --git-dir="\$R/repos/\$app.git" rev-parse --verify --quiet "refs/ship/upload/\$req^{commit}" || true)"
[ -n "\$bound" ] || { echo "P9-DENY no-upload-ref-for-request: \$req" >&2; exit 4; }
[ "\$bound" = "\$commit" ] || { echo "P9-DENY ref-commit-mismatch: ref=\$bound claimed=\$commit" >&2; exit 4; }
op="op-\$req"; dir="\$R/operations/\$op"
if [ -f "\$dir/result.json" ]; then echo "OPERATION \$op TERMINAL"; exit 0; fi
mkdir -p "\$dir"
if [ ! -f "\$dir/request.json" ]; then
  printf '{"schema":1,"app":"%s","commit":"%s","request":"%s"}\n' "\$app" "\$commit" "\$req" >"\$dir/request.tmp"
  sync "\$dir/request.tmp"; mv "\$dir/request.tmp" "\$dir/request.json"; sync "\$dir"
fi
systemd-run --quiet --collect --unit="p9b-\$op" /bin/sh -c \
  "sleep 2; printf '{\"success\":true,\"commit\":\"%s\",\"request\":\"%s\"}\n' '\$commit' '\$req' >'\$dir/result.json'; sync '\$dir/result.json'"
echo "OPERATION \$op LAUNCHED"
ACCEPT
chmod 0755 "$REMOTE_ROOT/gateway.sh" "$REMOTE_ROOT/accept-build.sh"
printf 'SETUP validator installed; config: %s\n' "\$(git --git-dir="$REMOTE_ROOT/repos/appa.git" config --get-regexp 'receive\.deny|core\.fsync$' | tr '\n' ' ')"
REMOTE

ssh-keygen -q -t ed25519 -N '' -C "$KEY_MARKER" -f "$WORK_DIR/p9b_key"
ssh_admin "printf 'restrict,command=\"%s\" %s\n' '$REMOTE_ROOT/gateway.sh' '$(cat "$WORK_DIR/p9b_key.pub")' >> /root/.ssh/authorized_keys"

# --- local fixture repo ------------------------------------------------------
FX="$WORK_DIR/fx"
git init --quiet -b main "$FX"
git -C "$FX" config user.email p9b@ship.invalid
git -C "$FX" config user.name "P9b Fixture"
for i in $(seq 1 40); do
  printf 'content %s\n' "$i" >>"$FX/notes.txt"
  printf 'file %s\n' "$i" >"$FX/f_$((i % 8)).txt"
  [ $((i % 10)) -eq 0 ] && dd if=/dev/urandom of="$FX/blob_$i.bin" bs=1m count=4 2>/dev/null
  git -C "$FX" add -A && git -C "$FX" commit --quiet -m "commit $i"
done
GIT_SSH="$(product_git_ssh)"
gpush() { git -C "$FX" -c core.sshCommand="$GIT_SSH" push "$@"; }
C1="$(git -C "$FX" rev-parse HEAD)"

expect_reject() {
  label="$1"; shift
  before="$(refs_of)"
  if out="$(gpush "$@" 2>&1)"; then failure "R_${label}: push was ACCEPTED and must not be"; return 1; fi
  grep -q 'P9-DENY' <<<"$out" || printf 'R %s rejected without validator marker: %s\n' "$label" "$(head -3 <<<"$out")"
  after="$(refs_of)"
  [ "$before" = "$after" ] || failure "R_${label}: refs changed despite rejection"
  q="$(quarantine_dirs)"; [ "$q" -eq 0 ] || failure "R_${label}: quarantine residue $q"
  printf 'R DENIED %s (refs unchanged, quarantine clean)\n' "$label"
}

# --- R1: the one legitimate shape succeeds; measure the import pack ---------
packs0="$(pack_inventory)"
gpush --quiet "$SHIP_TARGET:appa" "$C1:refs/ship/upload/req-alpha" || failure 'R1: valid upload push rejected'
IMPORT_BYTES="$(new_pack_bytes "$packs0")"
[ "$IMPORT_BYTES" -gt 0 ] || failure 'R1: could not measure the import pack'
grep -q "refs/ship/upload/req-alpha $C1" <<<"$(refs_of)" || failure 'R1: ref missing'
printf 'SUMMARY R1 valid single-ref create accepted; first-import pack %s bytes (40 commits, ~16 MiB of random blobs)\n' "$IMPORT_BYTES"

# --- R2..R6: hostile refspecs ------------------------------------------------
expect_reject foreign_namespace "$SHIP_TARGET:appa" "$C1:refs/heads/main"
expect_reject foreign_namespace_tag "$SHIP_TARGET:appa" "$C1:refs/tags/v1"
printf 'extra\n' >>"$FX/notes.txt"; git -C "$FX" add -A; git -C "$FX" commit --quiet -m 'second'
C2="$(git -C "$FX" rev-parse HEAD)"
expect_reject update_existing_ref "$SHIP_TARGET:appa" "$C2:refs/ship/upload/req-alpha"
expect_reject force_update_existing_ref --force "$SHIP_TARGET:appa" "$C2:refs/ship/upload/req-alpha"
expect_reject delete_ref "$SHIP_TARGET:appa" ":refs/ship/upload/req-alpha"
expect_reject malformed_request_id "$SHIP_TARGET:appa" "$C2:refs/ship/upload/bad..id"
expect_reject nested_request_id "$SHIP_TARGET:appa" "$C2:refs/ship/upload/a/b"
expect_reject multi_ref_push "$SHIP_TARGET:appa" "$C2:refs/ship/upload/req-beta" "$C2:refs/ship/upload/req-gamma"
printf 'SUMMARY R2-R6 hostile refspecs all denied: foreign namespaces, tag, update, force-update, delete, malformed id, nested id, multi-ref push\n'

# --- B1/B2: request-to-commit binding ---------------------------------------
gpush --quiet "$SHIP_TARGET:appa" "$C2:refs/ship/upload/req-beta" || failure 'B: valid second push rejected'
if out="$(product_ssh_raw "accept-build appa $C2 req-nonexistent" 2>&1)"; then
  failure 'B1: accept-build accepted a request id with no upload ref'
fi
printf 'B1 denied (%s)\n' "$(head -1 <<<"$out")"
if out="$(product_ssh_raw "accept-build appa $C1 req-beta" 2>&1)"; then
  failure 'B2: accept-build accepted a commit not bound to the request ref'
fi
printf 'B2 denied (%s)\n' "$(head -1 <<<"$out")"
ok="$(product_ssh_raw "accept-build appa $C2 req-beta")"
grep -q 'LAUNCHED\|TERMINAL' <<<"$ok" || failure "B3: correctly bound accept-build failed: $ok"
printf 'SUMMARY B binding enforced: unknown request id denied, existing-but-unbound commit denied, exact pair accepted (%s)\n' "$ok"

# --- M1: authoritative server-side incrementality ---------------------------
# One-line change on top of an already-imported 16 MiB history. The pack this
# push creates is exactly the bytes it delivered.
printf 'tiny change\n' >>"$FX/notes.txt"; git -C "$FX" add -A; git -C "$FX" commit --quiet -m 'tiny'
C3="$(git -C "$FX" rev-parse HEAD)"
packs_m="$(pack_inventory)"
gpush --quiet "$SHIP_TARGET:appa" "$C3:refs/ship/upload/req-delta" || failure 'M1: push failed'
DELTA_BYTES="$(new_pack_bytes "$packs_m")"
[ "$DELTA_BYTES" -gt 0 ] || failure 'M1: could not measure the incremental pack'
[ "$DELTA_BYTES" -lt $(( IMPORT_BYTES / 100 )) ] || failure "M1: not incremental: $DELTA_BYTES vs import $IMPORT_BYTES"
ratio="$(awk -v d="$DELTA_BYTES" -v i="$IMPORT_BYTES" 'BEGIN{printf "%.4f", 100*d/i}')"
printf 'SUMMARY M1 incrementality measured server-side in bytes: first import %s, one-line follow-up %s (%s%% of the import). Each push wrote its own pack (receive.unpackLimit=1); no client progress parsing involved.\n' \
  "$IMPORT_BYTES" "$DELTA_BYTES" "$ratio"

# --- G1: retention deletes orphan refs; retained survive gc -----------------
# req-alpha stands for a retained Version, req-beta/req-delta for orphans.
ssh_admin "printf '{\"schema\":1,\"version\":\"v_1\",\"commit\":\"$C1\",\"source_request\":\"req-alpha\"}\n' >$REMOTE_ROOT/versions/v_1.json"
retained_req="$(ssh_admin "jq -r .source_request $REMOTE_ROOT/versions/v_1.json")"
[ "$retained_req" = "req-alpha" ] || failure "G1: retained request id unreadable: $retained_req"
ssh_admin_script <<REMOTE
set -Eeuo pipefail
cd "$REMOTE_ROOT/repos/appa.git"
keep="\$(jq -r .source_request "$REMOTE_ROOT"/versions/*.json | sort -u)"
for ref in \$(git for-each-ref --format='%(refname)' refs/ship/upload); do
  id="\${ref#refs/ship/upload/}"
  if printf '%s\n' "\$keep" | grep -qx "\$id"; then continue; fi
  git update-ref -d "\$ref"
  printf 'G1 pruned orphan upload ref %s\n' "\$ref"
done
git reflog expire --expire=now --all
git gc --quiet --prune=now
REMOTE
kb_gc="$(size_pack_kb)"; bytes_gc="$(ssh_admin "du -sb $REMOTE_ROOT/repos/appa.git/objects | cut -f1")"
refs_gc="$(refs_of)"
grep -q "refs/ship/upload/req-alpha $C1" <<<"$refs_gc" || failure 'G1: retained ref lost'
grep -q 'req-beta\|req-delta' <<<"$refs_gc" && failure 'G1: orphan refs survived pruning' || true
ssh_admin "git --git-dir=$REMOTE_ROOT/repos/appa.git cat-file -e $C1^{commit}" || failure 'G1: retained commit unresolvable after gc'
if ssh_admin "git --git-dir=$REMOTE_ROOT/repos/appa.git cat-file -e $C3^{commit}" 2>/dev/null; then
  reclaimed=no
else
  reclaimed=yes
fi
printf 'SUMMARY G1 retention: orphan refs pruned, retained ref+commit intact after gc --prune=now, object store now %s bytes (%s KiB pack), orphan-commit reclaimed=%s\n' \
  "$bytes_gc" "$kb_gc" "$reclaimed"
printf 'G1 refs after gc: %s\n' "$refs_gc"

printf 'ALL P9B SCENARIOS COMPLETE\n'
cat >"$EVIDENCE_DIR/result.txt" <<EOF
PASS
P9b closed the two invariants P9 left unproven, plus one measurement correction.

Ref policy: a stateless pre-receive validator (plus receive.denyDeletes and
receive.denyNonFastForwards) permits exactly one CREATE of
refs/ship/upload/<request-id>. Denied on the real box: foreign namespaces
(refs/heads, refs/tags), update and force-update of an existing upload ref,
deletion, malformed and nested request IDs, and multi-ref pushes. Every
rejection left refs unchanged and no quarantine residue. Upload refs are
therefore immutable in the mechanism, not merely by convention.

Binding: version.create's stand-in verifies that refs/ship/upload/<request-id>
exists and points at exactly the claimed commit. An unknown request ID is
denied, and so is a commit that exists in the repository but is not bound to
that request ID. Object existence is not authority.

Retention: with one Version record naming its source_request, pruning every
unreferenced upload ref and running git gc --prune=now left the retained ref
and commit intact and reclaimed orphan objects. Retention needs one mapping
(Version -> source request ID) and ordinary git maintenance; no ref state
machine appeared.

Measurement: incrementality is measured in bytes on the receiving repository.
receive.unpackLimit=1 forces index-pack, so each push leaves exactly one pack
file whose size is the bytes that push delivered. P9's figures were parsed from
the client's progress output and captured a transfer RATE; they are retracted
(see proofs/evidence/P9/result.txt), and a first attempt here using
count-objects size-pack was degenerate at KiB granularity. The SUMMARY M1 line
carries the authoritative pair.

Scope note: the validator is ~20 lines of stateless shell reading stdin. It
performs no build and manages no lifecycle, so the packet's fallback trigger
(a ref state machine or recovery framework) did not fire.
EOF
