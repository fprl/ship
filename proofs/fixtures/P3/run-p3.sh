#!/usr/bin/env bash
set -euo pipefail

ROOT=/root/ship-proofs/P3
IMAGE=docker.io/library/python:3.12-alpine
CADDY_BIN=${CADDY_BIN:-caddy}
mkdir -p "$ROOT"
SOCK=/run/ship-p3-admin.sock
HTTP_PORT=18080
cleanup() { kill "${CADDY_PID:-}" >/dev/null 2>&1 || true; rm -f "$SOCK"; podman rm -f ship-p3-a ship-p3-b >/dev/null 2>&1 || true; }
trap cleanup EXIT
echo "P3_START $(date -Is)"
echo "CADDY_VERSION=$("$CADDY_BIN" version)"
rm -f "$ROOT"/concurrent-a.txt "$ROOT"/concurrent-b.txt
podman pull "$IMAGE"
podman rm -f ship-p3-a ship-p3-b >/dev/null 2>&1 || true
mkdir -p "$ROOT/a" "$ROOT/b"
printf 'P3-A\n' > "$ROOT/a/index.html"
printf 'P3-B\n' > "$ROOT/b/index.html"
podman run -d --name ship-p3-a -v "$ROOT/a:/srv:ro" -p 127.0.0.1::8080 "$IMAGE" python -m http.server 8080 --directory /srv > "$ROOT/a.container"
podman run -d --name ship-p3-b -v "$ROOT/b:/srv:ro" -p 127.0.0.1::8080 "$IMAGE" python -m http.server 8080 --directory /srv > "$ROOT/b.container"
PA=$(podman port ship-p3-a 8080/tcp | sed -E 's/.*:([0-9]+)$/\1/')
PB=$(podman port ship-p3-b 8080/tcp | sed -E 's/.*:([0-9]+)$/\1/')
echo "PORT_A=$PA PORT_B=$PB"
for n in $(seq 1 20); do curl -sSf http://127.0.0.1:"$PA"/ >/dev/null 2>&1 && curl -sSf http://127.0.0.1:"$PB"/ >/dev/null 2>&1 && break; sleep 1; done
curl -sS --fail http://127.0.0.1:"$PA"/; curl -sS --fail http://127.0.0.1:"$PB"/

rm -f "$SOCK"
cat > "$ROOT/config-a.json" <<EOF
{"admin":{"listen":"unix//$SOCK"},"apps":{"http":{"servers":{"ship-p3":{"listen":["127.0.0.1:$HTTP_PORT"],"automatic_https":{"disable":true},"routes":[{"@id":"ship-p3/app-a","match":[{"host":["p3-a.localhost"]}],"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":"127.0.0.1:$PA"}]}]},{"@id":"ship-p3/app-b","match":[{"host":["p3-b.localhost"]}],"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":"127.0.0.1:$PB"}]}]}]}}}}}
EOF
cp "$ROOT/config-a.json" "$ROOT/config-b.json"
python3 - "$ROOT/config-b.json" <<'PY'
import json,sys
p=sys.argv[1]; d=json.load(open(p)); d['apps']['http']['servers']['ship-p3']['routes'][1]['@id']='ship-p3/app-b-concurrent'; json.dump(d,open(p,'w'))
PY
python3 - "$ROOT/config-a.json" "$ROOT/config-b.json" <<'PY'
import json,sys
for src in sys.argv[1:]:
 d=json.load(open(src)); json.dump(d['apps']['http'],open(src+'.load','w'))
PY
podman inspect ship-p3-a --format '{{.State.Status}}' >/dev/null
"$CADDY_BIN" run --config "$ROOT/config-a.json" > "$ROOT/caddy.log" 2>&1 & CADDY_PID=$!
for n in $(seq 1 20); do test -S "$SOCK" && curl --unix-socket "$SOCK" -sf http://localhost/config/ >/dev/null && break; sleep 1; done
chmod 660 "$SOCK"; chown root:root "$SOCK"
echo "SOCKET=$(stat -c '%n mode=%a owner=%U group=%G' "$SOCK")"
echo "UNPRIVILEGED_LOAD=$(runuser -u nobody -- curl --unix-socket "$SOCK" -sS -o "$ROOT/unprivileged.out" -w '%{http_code}' http://localhost/config/ || true)"
echo "BASE_LOAD=$(curl --unix-socket "$SOCK" -sS -o "$ROOT/load-base.out" -w '%{http_code}' -X POST http://localhost/config/apps/http -H 'Content-Type: application/json' --data-binary @"$ROOT/config-a.json.load")"
curl -sS --fail -H 'Host: p3-a.localhost' http://127.0.0.1:$HTTP_PORT/ | tee "$ROOT/route-a.txt"
curl -sS --fail -H 'Host: p3-b.localhost' http://127.0.0.1:$HTTP_PORT/ | tee "$ROOT/route-b.txt"
printf '{"apps":' > "$ROOT/invalid.json"
echo "INVALID_LOAD=$(curl --unix-socket "$SOCK" -sS -o "$ROOT/load-invalid.out" -w '%{http_code}' -X POST http://localhost/config/apps/http -H 'Content-Type: application/json' --data-binary @"$ROOT/invalid.json")"
curl -sS --fail -H 'Host: p3-a.localhost' http://127.0.0.1:$HTTP_PORT/ | tee "$ROOT/after-invalid-a.txt"
curl -sS --fail -H 'Host: p3-b.localhost' http://127.0.0.1:$HTTP_PORT/ | tee "$ROOT/after-invalid-b.txt"

exec 9>"$ROOT/edge.lock"
for i in $(seq 1 20); do
  flock 9
  curl --unix-socket "$SOCK" -sS --fail -X POST http://localhost/config/apps/http -H 'Content-Type: application/json' --data-binary @"$ROOT/config-a.json.load" >/dev/null
  flock -u 9
  curl -sS --fail -H 'Host: p3-a.localhost' http://127.0.0.1:$HTTP_PORT/ >> "$ROOT/concurrent-a.txt"
done & A=$!
for i in $(seq 1 20); do
  flock 9
  curl --unix-socket "$SOCK" -sS --fail -X POST http://localhost/config/apps/http -H 'Content-Type: application/json' --data-binary @"$ROOT/config-b.json.load" >/dev/null
  flock -u 9
  curl -sS --fail -H 'Host: p3-b.localhost' http://127.0.0.1:$HTTP_PORT/ >> "$ROOT/concurrent-b.txt"
done & B=$!
set +e
wait "$A"; A_RC=$?
wait "$B"; B_RC=$?
set -e
echo "CONCURRENT_RC_A=$A_RC CONCURRENT_RC_B=$B_RC"
test "$A_RC" -eq 0 && test "$B_RC" -eq 0
echo "CONCURRENT_LINES_A=$(wc -l < "$ROOT/concurrent-a.txt") CONCURRENT_LINES_B=$(wc -l < "$ROOT/concurrent-b.txt")"
echo "CONCURRENT_BAD_A=$(grep -vc '^P3-A$' "$ROOT/concurrent-a.txt" || true) CONCURRENT_BAD_B=$(grep -vc '^P3-B$' "$ROOT/concurrent-b.txt" || true)"
podman inspect ship-p3-a ship-p3-b --format '{{.Name}} {{.State.Status}} {{.Config.Image}} {{.NetworkSettings.Ports}}' > "$ROOT/inspect.txt"
echo "P3_CLEANUP_READY"
