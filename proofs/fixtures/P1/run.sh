#!/usr/bin/env bash
set -euo pipefail
S='root@128.140.3.159'; O='-o StrictHostKeyChecking=yes -o UserKnownHostsFile=/tmp/ship-proof-known_hosts'; R=/root/ship-proofs/P1
ssh $O "$S" "rm -rf $R; mkdir -p $R"
scp $O "$(dirname "$0")/Containerfile" "$(dirname "$0")/worker.sh" "$S:$R/"
ssh $O "$S" bash -s <<'REMOTE'
set -euxo pipefail
cd /root/ship-proofs/P1
podman rm -f ship-p1-web ship-p1-worker >/dev/null 2>&1 || true
podman build --pull=always -t ship-p1-fixture:latest .
d=$(podman image inspect ship-p1-fixture:latest --format '{{.Digest}}')
podman run -d --name ship-p1-web --restart=on-failure:3 -p 127.0.0.1::8080 ship-p1-fixture:latest >/dev/null
podman run -d --name ship-p1-worker --restart=on-failure:3 ship-p1-fixture:latest /worker.sh >/dev/null
sleep 3; p=$(podman port ship-p1-web 8080/tcp|sed 's/.*://')
printf 'digest=%s\nweb_id=%s\nworker_id=%s\nweb_port=%s\n' "$d" "$(podman inspect ship-p1-web --format '{{.Id}}')" "$(podman inspect ship-p1-worker --format '{{.Id}}')" "$p" > environment.txt
podman ps --all --filter name=ship-p1 --no-trunc > output.log
podman inspect ship-p1-web --format 'web image={{.Image}} pid1={{.State.Pid}} restart={{.RestartCount}} cgroup={{.State.CgroupPath}}' >> output.log
podman inspect ship-p1-worker --format 'worker image={{.Image}} pid1={{.State.Pid}} restart={{.RestartCount}} cgroup={{.State.CgroupPath}}' >> output.log
curl --fail --silent "http://127.0.0.1:$p/" | tee -a output.log
sleep 8
podman inspect ship-p1-web --format 'web image={{.Image}} pid1={{.State.Pid}} restart={{.RestartCount}} status={{.State.Status}}' >> output.log
podman inspect ship-p1-worker --format 'worker image={{.Image}} pid1={{.State.Pid}} restart={{.RestartCount}} status={{.State.Status}} exit={{.State.ExitCode}}' >> output.log
curl --fail --silent "http://127.0.0.1:$p/" | tee -a output.log
podman logs ship-p1-web > web.log 2>&1; podman logs ship-p1-worker > worker.log 2>&1 || true
test "$(podman inspect ship-p1-web --format '{{.Image}}')" = "$(podman inspect ship-p1-worker --format '{{.Image}}')"
test "$(podman inspect ship-p1-worker --format '{{.RestartCount}}')" -ge 1
test "$(podman inspect ship-p1-web --format '{{.RestartCount}}')" = 0
echo PASS > result.txt
REMOTE
mkdir -p "$(dirname "$0")/../../evidence/P1"
ssh $O "$S" "tar -C $R -czf - environment.txt output.log web.log worker.log result.txt" > "$(dirname "$0")/../../evidence/P1/evidence.tgz"
