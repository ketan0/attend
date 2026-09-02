#!/usr/bin/env bash
# Build the AttendWatch macOS activation helper.
set -euo pipefail
DIR="$(cd "$(dirname "$0")" && pwd)"
swiftc -O \
    -framework AppKit \
    "${DIR}/main.swift" \
    -o "${DIR}/AttendWatch"
echo "built: ${DIR}/AttendWatch"
