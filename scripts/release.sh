#!/usr/bin/env bash
# Releases one module: ./scripts/release.sh extension/mcp [patch|minor|major]
#
# Modules require each other by version, so release in this order:
#   1. core/gest, core/repository, common/*
#   2. extension/* and technique/*
#   3. extension/msg/* (they require extension/msg)
#   4. cmd/gest, whose templates name the versions of new projects
# The replace directives may stay: Go ignores them for users of the modules.
set -euo pipefail
cd "$(dirname "$0")/.."

module="${1:-}"
dir="package/$module"
[[ "$module" == cmd/gest ]] && dir=cmd/gest
if [[ -z "$module" || ! -f "$dir/go.mod" ]]; then
  echo "Usage: $0 <module> [patch|minor|major]" >&2
  echo "Modules:" >&2
  find package cmd -name go.mod -exec dirname {} \; | sed 's|^package/|  |' | sort >&2
  exit 1
fi
shift

cd "$dir"
GOWORK=off go vet ./...
GOWORK=off go test ./...
npx release-it "$@"
