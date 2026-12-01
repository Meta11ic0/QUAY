#!/bin/sh
set -eu

runner=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)/run_all.py
exec systemd-run --user --scope --quiet \
    --property=OOMPolicy=continue \
    --property=MemoryMax=2G \
    --property=MemorySwapMax=0 \
    --property=TasksMax=128 \
    python3 -B "$runner" "$@"
