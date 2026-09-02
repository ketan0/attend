#!/usr/bin/env bash
# Build the AttendMenu macOS menu bar helper.
set -euo pipefail
DIR="$(cd "$(dirname "$0")" && pwd)"
swiftc -O \
    -framework AppKit \
    "${DIR}/main.swift" \
    -o "${DIR}/AttendMenu"
echo "built: ${DIR}/AttendMenu"
