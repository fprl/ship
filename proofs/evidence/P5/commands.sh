#!/usr/bin/env bash
# Replays P5 against the disposable Ship proof server.
set -euo pipefail
repo=$(cd "$(dirname "$0")/../../.." && pwd)
exec "$repo/proofs/fixtures/P5/run.sh"
