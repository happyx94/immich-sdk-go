#!/usr/bin/env bash
# Regenerates immich.gen.go from Immich's OpenAPI spec for one release tag.
# Usage: ./scripts/regenerate.sh <immich-tag>      e.g. ./scripts/regenerate.sh v4.0.1
# Needs: go and curl on PATH.
set -euo pipefail

TAG="${1:?usage: ./scripts/regenerate.sh <immich-tag>}"
cd "$(dirname "$0")/.."

curl -fsSL --retry 5 --retry-all-errors --retry-delay 5 -o spec/immich-openapi-specs.json \
  "https://raw.githubusercontent.com/immich-app/immich/${TAG}/open-api/immich-openapi-specs.json"
echo "$TAG" > spec/IMMICH_VERSION

go generate ./...
go mod tidy

echo "Generated from Immich $TAG."
