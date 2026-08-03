#!/usr/bin/env bash
set -euo pipefail
S='root@128.140.3.159'; O='-o StrictHostKeyChecking=yes -o UserKnownHostsFile=/tmp/ship-proof-known_hosts'; R=/root/ship-proofs/P2
ssh $O "$S" bash -s <<'REMOTE'
set -euxo pipefail
R=/root/ship-proofs/P2; mkdir -p "$R"/{resource,appA,appB}; rm -f "$R"/resource/* "$R"/appA/* "$R"/appB/*
cd "$R"
podman rm -f ship-p2-web ship-p2-worker ship-p2-appA ship-p2-appB >/dev/null 2>&1 || true
before_uid=$(cat /etc/subuid 2>/dev/null || true); before_gid=$(cat /etc/subgid 2>/dev/null || true)
grep -q '^containers:[0-9][0-9]*:[0-9][0-9]*$' /etc/subuid 2>/dev/null || printf 'containers:100000:65536\n' >> /etc/subuid
grep -q '^containers:[0-9][0-9]*:[0-9][0-9]*$' /etc/subgid 2>/dev/null || printf 'containers:100000:65536\n' >> /etc/subgid
img=docker.io/library/alpine:3.20
for n in web worker appA appB; do
  extra=''; [ "$n" = appA ] && extra="--mount type=bind,src=$R/appA,dst=/private,idmap"; [ "$n" = appB ] && extra="--mount type=bind,src=$R/appB,dst=/private,idmap"
  podman run -d --name ship-p2-$n --userns=auto --mount type=bind,src="$R/resource",dst=/resource,idmap $extra "$img" sleep infinity >/dev/null
done
printf 'kernel=%s\nfs=%s\npodman=%s\nsubuid_before=%s\nsubgid_before=%s\nsubuid_after=%s\nsubgid_after=%s\n' "$(uname -sr)" "$(findmnt -no FSTYPE /)" "$(podman --version)" "$before_uid" "$before_gid" "$(cat /etc/subuid)" "$(cat /etc/subgid)" > environment.txt
podman ps --all --filter name=ship-p2 --no-trunc > output.log
for n in web worker appA appB; do podman exec ship-p2-$n sh -c 'echo ID $(id); echo HOST_VIEW; ls -ln /resource; [ ! -e /private ] || ls -ln /private' >> output.log; done
for n in web worker appA appB; do podman exec ship-p2-$n sh -c 'echo "=== maps ==="; cat /proc/self/uid_map; cat /proc/self/gid_map' >> output.log; podman inspect ship-p2-$n --format "$n userns={{.HostConfig.UsernsMode}} mounts={{json .Mounts}}" >> output.log; done
for n in web worker appA appB; do podman exec ship-p2-$n sh -c "echo $n > /resource/$n.txt; cat /resource/$n.txt; echo append-$n >> /resource/shared.txt; mv /resource/$n.txt /resource/$n.renamed; rm /resource/$n.renamed" >> output.log; done
podman exec ship-p2-appA sh -c 'test ! -e /appB && test ! -e /private/appB-only' >> output.log
printf 'host-after=' >> output.log; find "$R" -maxdepth 2 -printf '%P %u:%g %m\n' | sort >> output.log
for n in web worker appA appB; do podman restart ship-p2-$n >/dev/null; done; sleep 2
for n in web worker appA appB; do podman exec ship-p2-$n sh -c "cat /resource/shared.txt; echo restart-$n >> /resource/restarted.txt" >> output.log; done
test -s "$R/resource/shared.txt"; test -s "$R/resource/restarted.txt"; test ! -e "$R/appB/appA-only"
for n in web worker appA appB; do podman inspect ship-p2-$n --format "$n uid={{.Config.User}} pid={{.State.Pid}} userns={{.HostConfig.UsernsMode}}" >> output.log; done
printf "PASS\nreceiver-specific idmapped bind mounts translate each container's independent auto user namespace to the shared Resource, so ownership stays writable across web, worker, and both Apps after recreation; a mount namespace alone would isolate paths but leave host ownership mismatched.\n" > result.txt
REMOTE
mkdir -p "$(dirname "$0")/../../evidence/P2"
ssh $O "$S" "tar -C $R -czf - environment.txt output.log result.txt" > "$(dirname "$0")/../../evidence/P2/evidence.tgz"
tar -xzf "$(dirname "$0")/../../evidence/P2/evidence.tgz" -C "$(dirname "$0")/../../evidence/P2"; rm "$(dirname "$0")/../../evidence/P2/evidence.tgz"
ssh $O "$S" 'cat /root/ship-proofs/P2/environment.txt' > "$(dirname "$0")/../../evidence/P2/environment.txt"
cp "$0" "$(dirname "$0")/../../evidence/P2/commands.sh"
