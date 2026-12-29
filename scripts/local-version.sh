#!/bin/sh
set -eu

# A source archive may be unpacked inside an unrelated Git checkout.
if [ ! -e .git ] || ! commit=$(git rev-parse --verify --short=12 HEAD 2>/dev/null); then
    echo dev
    exit 0
fi

# Releases accept both 1.2.3 and v1.2.3. Normalize before comparing versions.
tags=$(git tag --merged HEAD)
version=$(printf '%s\n' "$tags" |
    sed -En 's/^v?((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*))$/\1/p' |
    sort -t. -k1,1nr -k2,2nr -k3,3nr | head -n 1)
printf '%s+dev.%s\n' "${version:-0.0.0}" "$commit"
