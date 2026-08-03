#!/usr/bin/env bash
set -Eeuo pipefail

REMOTE=${P7_REMOTE:-root@128.140.3.159}
KNOWN_HOSTS=${P7_KNOWN_HOSTS:-/tmp/ship-proof-known_hosts}
REMOTE_DIR=/root/ship-proofs/P7
ROOT=$(mktemp -d /tmp/ship-p7.XXXXXX)
REPO=$ROOT/repo
ORACLE=$ROOT/oracle
RECON=$ROOT/reconstructed
INDEX=$ROOT/index
mkdir -p "$REPO" "$ORACLE" "$RECON"
exec > >(tee "$ROOT/output.log") 2>&1
trap 'rm -rf "$ROOT"' EXIT

ssh_opts=(-o StrictHostKeyChecking=yes -o UserKnownHostsFile="$KNOWN_HOSTS")
ssh_cmd() { ssh "${ssh_opts[@]}" "$REMOTE" "$@"; }

printf 'P7 fixture root: %s\n' "$ROOT"
git -C "$REPO" init -q
git -C "$REPO" config user.email p7@example.invalid
git -C "$REPO" config user.name P7
mkdir -p "$REPO/app" "$REPO/bin" "$REPO/nested/deep"
printf 'keep-v1\n' > "$REPO/app/keep.txt"
printf 'delete-me\n' > "$REPO/app/deleted.txt"
printf '#!/bin/sh\nprintf worker\\n\n' > "$REPO/bin/run.sh"
chmod 755 "$REPO/bin/run.sh"
printf '#!/bin/sh\nprintf retained-executable\\n\n' > "$REPO/bin/keep-exec.sh"
chmod 755 "$REPO/bin/keep-exec.sh"
printf 'nested-visible\n' > "$REPO/nested/keep.txt"
printf 'nested-ignore\n' > "$REPO/nested/ignored.tmp"
printf 'deep-ignore\n' > "$REPO/nested/deep/ignored.txt"
printf '*.tmp\ndeep/ignored.txt\n' > "$REPO/nested/.dockerignore"
printf 'top-secret\n' > "$REPO/app/private.secret"
printf 'spaces-work\n' > "$REPO/app/name with space.txt"
printf 'root-ignore\n' > "$REPO/ignored-root.txt"
ln -s ../app/keep.txt "$REPO/app/current"
cat > "$REPO/.dockerignore" <<'EOF'
*.secret
**/*.secret
app/*.secret
.git
.dockerignore
Dockerfile
ignored-root.txt
nested/*.tmp
nested/deep/*
!nested/deep/keep.txt
EOF
printf 'deep-visible\n' > "$REPO/nested/deep/keep.txt"
cat > "$REPO/Dockerfile" <<'EOF'
FROM scratch
COPY . /ctx
EOF
GIT_INDEX_FILE=$ROOT/initial-index git -C "$REPO" read-tree --empty
while IFS= read -r src; do
  rel=${src#"$REPO/"}; st=$(stat -c '%a' "$src" 2>/dev/null || stat -f '%Lp' "$src")
  [ "$st" = 755 ] && mode=100755 || mode=100644
  oid=$(git -C "$REPO" hash-object -w "$src")
  GIT_INDEX_FILE=$ROOT/initial-index git -C "$REPO" update-index --add --cacheinfo "$mode,$oid,$rel"
done < <(find "$REPO" -type f ! -path '*/.git/*' | sort)
initial_tree=$(GIT_INDEX_FILE=$ROOT/initial-index git -C "$REPO" write-tree)
initial_commit=$(printf 'initial\n' | GIT_INDEX_FILE=$ROOT/initial-index git -C "$REPO" commit-tree "$initial_tree")
git -C "$REPO" update-ref refs/heads/main "$initial_commit"
printf 'INITIAL_TRACKED\n'
GIT_INDEX_FILE=$ROOT/initial-index git -C "$REPO" ls-files --stage --full-name --cached

# Dirty tracked changes, deletion, mode change, symlink, untracked and ignored inputs.
printf 'keep-v2\n' > "$REPO/app/keep.txt"
rm "$REPO/app/deleted.txt"
chmod 644 "$REPO/bin/run.sh"
printf 'untracked-visible\n' > "$REPO/app/untracked.txt"
printf 'untracked-secret\n' > "$REPO/app/untracked.secret"
printf 'root-visible\n' > "$REPO/root-visible.txt"

# Derive the explicit context list before asking Docker to build. This small
# evaluator intentionally handles the documented root .dockerignore grammar
# used by this fixture; nested .dockerignore files are ordinary context files,
# not additional ignore rule sources.
python3 - "$REPO" "$ROOT/derived-list" <<'PY'
import fnmatch, pathlib, sys
root, out = map(pathlib.Path, sys.argv[1:])
rules=[]
for raw in (root/'.dockerignore').read_text().splitlines():
    raw=raw.strip()
    if not raw or raw.startswith('#'): continue
    neg=raw.startswith('!'); pat=raw[1:] if neg else raw
    pat=pat.lstrip('./').rstrip('/')
    rules.append((neg,pat))
def ignored(rel):
    state=False
    for neg, pat in rules:
        if '/' in pat: hit=fnmatch.fnmatch(rel,pat)
        else: hit=fnmatch.fnmatch(pathlib.PurePosixPath(rel).name,pat)
        if hit: state=not neg
    return state
paths=[]
for p in sorted(root.rglob('*')):
    rel=p.relative_to(root).as_posix()
    if rel.startswith('.git/') or p.is_dir(): continue
    if rel in ('.dockerignore', 'Dockerfile'): continue
    if not ignored(rel): paths.append(rel)
pathlib.Path(out).write_text('\n'.join(paths)+'\n')
print('DERIVED_FILES')
print('\n'.join(paths))
PY

# Docker always sends the Dockerfile and root .dockerignore as build-control
# files even when ignore rules exclude them from COPY. Ship must transfer that
# control plane as well as the COPY-visible context.
{ cat "$ROOT/derived-list"; printf '.dockerignore\nDockerfile\n'; } | sort -u > "$ROOT/transfer-list"
printf 'TRANSFER_FILES\n'
cat "$ROOT/transfer-list"

docker build --no-cache -q -f "$REPO/Dockerfile" -t ship-p7-oracle:local "$REPO"
cid=$(docker create ship-p7-oracle:local /bin/false)
docker export "$cid" -o "$ROOT/oracle.tar"
docker rm "$cid" >/dev/null
tar -xf "$ROOT/oracle.tar" -C "$ORACLE"

python3 - "$ORACLE/ctx" "$ROOT/derived-list" <<'PY'
import os, pathlib, stat, sys
oracle, derived_path = map(pathlib.Path, sys.argv[1:])
def entries(root):
    out={}
    for p in sorted(root.rglob('*')):
        rel=p.relative_to(root).as_posix()
        st=p.lstat()
        if p.is_symlink(): out[rel]=('symlink', os.readlink(p), stat.S_IMODE(st.st_mode))
        elif p.is_file(): out[rel]=('file', p.read_bytes(), stat.S_IMODE(st.st_mode))
    return out
e=entries(oracle); print('ORACLE_RAW', sorted(e))
assert '.dockerignore' not in e and 'Dockerfile' not in e
assert 'app/private.secret' not in e and 'app/untracked.secret' not in e and 'ignored-root.txt' not in e
assert 'nested/ignored.tmp' not in e and 'nested/deep/ignored.txt' not in e
assert 'app/keep.txt' in e and 'app/untracked.txt' in e and 'nested/deep/keep.txt' in e
derived=set(derived_path.read_text().splitlines())
assert set(e)==derived, (sorted(derived), sorted(e))
print('DERIVED_LIST_EQUALS_BUILDER_ORACLE')
print('ORACLE_FILES')
for k,v in e.items(): print(k, v[0], v[2])
PY

GIT_INDEX_FILE=$INDEX git -C "$REPO" read-tree --empty
while IFS= read -r path; do
  [ -n "$path" ] || continue
  src="$ORACLE/ctx/$path"
  if [ -L "$src" ]; then mode=120000; oid=$(printf '%s' "$(readlink "$src")" | git -C "$REPO" hash-object -w --stdin)
  else mode=$(stat -c '%a' "$src" 2>/dev/null || stat -f '%Lp' "$src"); [ "$mode" = 755 ] && mode=100755 || mode=100644; oid=$(git -C "$REPO" hash-object -w "$src"); fi
  printf '%s %s\t%s\n' "$mode" "$oid" "$path"
done < "$ROOT/derived-list" > "$ROOT/index-info"
for path in .dockerignore Dockerfile; do
  src="$REPO/$path"
  oid=$(git -C "$REPO" hash-object -w "$src")
  printf '100644 %s\t%s\n' "$oid" "$path" >> "$ROOT/index-info"
done
GIT_INDEX_FILE=$INDEX git -C "$REPO" update-index --index-info < "$ROOT/index-info"
tree1=$(GIT_INDEX_FILE=$INDEX git -C "$REPO" write-tree)
GIT_INDEX_FILE=$INDEX git -C "$REPO" checkout-index --all --prefix="$RECON/"

python3 - "$ORACLE/ctx" "$RECON" "$REPO" "$ROOT/transfer-list" <<'PY'
import os, pathlib, stat, sys
def entries(root):
 out={}; root=pathlib.Path(root)
 for p in sorted(root.rglob('*')):
  st=p.lstat(); rel=p.relative_to(root).as_posix()
  if p.is_symlink(): out[rel]=('symlink',os.readlink(p),stat.S_IMODE(st.st_mode))
  elif p.is_file(): out[rel]=('file',p.read_bytes(),stat.S_IMODE(st.st_mode))
 return out
oracle,recon,repo=map(entries,sys.argv[1:4])
wanted=set(pathlib.Path(sys.argv[4]).read_text().splitlines())
assert set(recon)==wanted,(sorted(recon),sorted(wanted))
for path in oracle: assert recon[path]==oracle[path],path
for path in ('.dockerignore','Dockerfile'): assert recon[path]==repo[path],path
print('LOCAL_RECONSTRUCTION_IDENTICAL_AND_BUILDABLE')
PY

python3 - "$ORACLE/ctx" "$ROOT/oracle-manifest.json" <<'PY'
import hashlib,json,os,pathlib,stat,sys
root,out=map(pathlib.Path,sys.argv[1:])
manifest={}
for p in sorted(root.rglob('*')):
    rel=p.relative_to(root).as_posix(); mode=stat.S_IMODE(p.lstat().st_mode)
    if p.is_symlink(): manifest[rel]={'type':'symlink','target':os.readlink(p)}
    elif p.is_file(): manifest[rel]={'type':'file','sha256':hashlib.sha256(p.read_bytes()).hexdigest(),'mode':mode}
out.write_text(json.dumps(manifest,sort_keys=True))
PY

ssh_cmd "rm -rf '$REMOTE_DIR' && git init --bare -q '$REMOTE_DIR'"
pack1=$ROOT/pack1
printf '%s\n' "$tree1" | git -C "$REPO" pack-objects --stdout --revs > "$pack1"
bytes1=$(wc -c < "$pack1" | tr -d ' ')
cat "$pack1" | ssh "${ssh_opts[@]}" "$REMOTE" "git --git-dir='$REMOTE_DIR' index-pack --stdin --fix-thin --keep=p7-first"
ssh_cmd "git --git-dir='$REMOTE_DIR' cat-file -e '$tree1^{tree}'"
ssh_cmd "rm -rf '$REMOTE_DIR/tree1' '$REMOTE_DIR/tree1.index'; mkdir -p '$REMOTE_DIR/tree1'; GIT_INDEX_FILE='$REMOTE_DIR/tree1.index' git --git-dir='$REMOTE_DIR' read-tree '$tree1'; GIT_INDEX_FILE='$REMOTE_DIR/tree1.index' git --git-dir='$REMOTE_DIR' --work-tree='$REMOTE_DIR/tree1' checkout-index --all"
scp "${ssh_opts[@]}" "$ROOT/oracle-manifest.json" "$REMOTE:$REMOTE_DIR/oracle-manifest.json" >/dev/null
ssh_cmd "podman build --no-cache -q -t ship-p7-remote-proof '$REMOTE_DIR/tree1' >/dev/null; podman rm -f ship-p7-export >/dev/null 2>&1 || true; cid=\$(podman create --name ship-p7-export ship-p7-remote-proof /bin/false); podman export \"\$cid\" -o '$REMOTE_DIR/remote-image.tar'; podman rm \"\$cid\" >/dev/null; rm -rf '$REMOTE_DIR/remote-image'; mkdir '$REMOTE_DIR/remote-image'; tar -xf '$REMOTE_DIR/remote-image.tar' -C '$REMOTE_DIR/remote-image'"
ssh "${ssh_opts[@]}" "$REMOTE" "python3 - '$REMOTE_DIR/remote-image/ctx' '$REMOTE_DIR/oracle-manifest.json'" <<'PY'
import hashlib,json,os,pathlib,stat,sys
root=pathlib.Path(sys.argv[1]); expected=json.loads(pathlib.Path(sys.argv[2]).read_text()); actual={}
for p in sorted(root.rglob('*')):
    rel=p.relative_to(root).as_posix(); mode=stat.S_IMODE(p.lstat().st_mode)
    if p.is_symlink(): actual[rel]={'type':'symlink','target':os.readlink(p)}
    elif p.is_file(): actual[rel]={'type':'file','sha256':hashlib.sha256(p.read_bytes()).hexdigest(),'mode':mode}
assert actual==expected,(actual,expected)
print('REMOTE_REBUILD_EQUALS_LOCAL_DOCKER_ORACLE')
PY

printf 'keep-v3\n' > "$REPO/app/keep.txt"
GIT_INDEX_FILE=$INDEX git -C "$REPO" read-tree --empty
GIT_INDEX_FILE=$INDEX git -C "$REPO" update-index --index-info < "$ROOT/index-info"
oid=$(git -C "$REPO" hash-object -w "$REPO/app/keep.txt"); printf '100644 %s\tapp/keep.txt\n' "$oid" | GIT_INDEX_FILE=$INDEX git -C "$REPO" update-index --index-info
tree2=$(GIT_INDEX_FILE=$INDEX git -C "$REPO" write-tree)
printf '%s\n^%s\n' "$tree2" "$tree1" | git -C "$REPO" pack-objects --stdout --revs > "$ROOT/pack2"
bytes2=$(wc -c < "$ROOT/pack2" | tr -d ' ')
cat "$ROOT/pack2" | ssh "${ssh_opts[@]}" "$REMOTE" "git --git-dir='$REMOTE_DIR' index-pack --stdin --fix-thin --keep=p7-second"
ssh_cmd "git --git-dir='$REMOTE_DIR' cat-file -e '$tree2^{tree}'"
ssh_cmd "rm -rf '$REMOTE_DIR/tree2' '$REMOTE_DIR/tree2.index'; mkdir -p '$REMOTE_DIR/tree2'; GIT_INDEX_FILE='$REMOTE_DIR/tree2.index' git --git-dir='$REMOTE_DIR' read-tree '$tree2'; GIT_INDEX_FILE='$REMOTE_DIR/tree2.index' git --git-dir='$REMOTE_DIR' --work-tree='$REMOTE_DIR/tree2' checkout-index --all"
ssh_cmd "podman rmi -f ship-p7-remote-proof >/dev/null 2>&1 || true; rm -rf '$REMOTE_DIR'"
printf 'TRANSFER_1_BYTES=%s\nTRANSFER_2_BYTES=%s\nTREE1=%s\nTREE2=%s\nPASS\n' "$bytes1" "$bytes2" "$tree1" "$tree2"
