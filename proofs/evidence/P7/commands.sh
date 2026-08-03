#!/usr/bin/env bash
set -Eeuo pipefail
P7_KNOWN_HOSTS=/tmp/ship-proof-known_hosts \
  P7_REMOTE=root@128.140.3.159 \
  proofs/fixtures/P7/run.sh
