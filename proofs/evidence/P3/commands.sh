#!/usr/bin/env bash
set -euxo pipefail
HOST='root@128.140.3.159'
KNOWN='-o StrictHostKeyChecking=yes -o UserKnownHostsFile=/tmp/ship-proof-known_hosts'

ssh $KNOWN "$HOST" 'set -euo pipefail
  install -d -m 0700 /root/ship-proofs/P3/current-caddy
  cd /root/ship-proofs/P3/current-caddy
  curl -fsSLO https://github.com/caddyserver/caddy/releases/download/v2.11.3/caddy_2.11.3_linux_amd64.tar.gz
  curl -fsSLO https://github.com/caddyserver/caddy/releases/download/v2.11.3/caddy_2.11.3_checksums.txt
  grep " caddy_2.11.3_linux_amd64.tar.gz$" caddy_2.11.3_checksums.txt | sha512sum -c -
  tar -xzf caddy_2.11.3_linux_amd64.tar.gz caddy
  chmod 0755 caddy'
scp $KNOWN proofs/fixtures/P3/run-p3.sh "$HOST:/root/ship-proofs/P3/run-p3.sh"
ssh $KNOWN "$HOST" 'CADDY_BIN=/root/ship-proofs/P3/current-caddy/caddy bash /root/ship-proofs/P3/run-p3.sh'

# Wildcard issuance/renewal remains gated on a temporary Cloudflare token with
# DNS:Edit for romanolosada.com. Never write the token to this script or evidence.
