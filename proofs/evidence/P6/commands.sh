#!/usr/bin/env bash
# Replays P6 against the disposable Ship proof server.
set -euo pipefail
repo=$(cd "$(dirname "$0")/../../.." && pwd)
exec "$repo/proofs/fixtures/P6/run.sh"
