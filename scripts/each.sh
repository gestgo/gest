#!/usr/bin/env bash
# Runs a command in every maintained Go module, several at a time.
#
#   ./scripts/each.sh go test -race ./...
#   MODULES="core/gest extension/echo" ./scripts/each.sh go vet ./...
set -euo pipefail
cd "$(dirname "$0")/.."

export GOWORK=off
if [[ -n "${MODULES:-}" ]]; then
  # shellcheck disable=SC2086
  dirs=$(printf 'package/%s\n' $MODULES)
else
  dirs=$( (echo cmd/gest; find package -name go.mod -exec dirname {} \; ; printf 'example/%s\n' shop grpc-greeter mcp-filesystem) | sort)
fi

run() {
  dir=$1; shift
  if out=$(cd "$dir" && "$@" 2>&1); then echo "ok    $dir"
  else printf 'FAIL  %s\n%s\n' "$dir" "$out"; return 1; fi
}
export -f run
xargs -P "${JOBS:-4}" -I{} bash -c 'run "$@"' _ {} "$@" <<<"$dirs"
