#!/usr/bin/env bash
# Releases every module with one version, on one commit.
#
#   ./scripts/release-all.sh prepare v0.1.0-rc.1   # sets the version everywhere; commit the result
#   ./scripts/release-all.sh tag v0.1.0-rc.1       # creates the tags locally, pushes nothing
#   git push --atomic origin develop $(git tag --points-at HEAD)
#
# Pushed versions are permanent: the Go module proxy keeps them even when the
# tag is deleted. To change a module on its own later, use release.sh.
set -euo pipefail
cd "$(dirname "$0")/.."

step="${1:-}" version="${2:-}"
if [[ ! "$step" =~ ^(prepare|tag)$ || ! "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
  sed -n '2,9s/^# \{0,1\}//p' "$0" >&2
  exit 1
fi

mapfile -t modules < <(git ls-files 'cmd/**go.mod' 'package/**go.mod' | xargs -n1 dirname | sort)

# requires lists the versions of gest modules that go.mod files ask for.
requires() { git ls-files '*go.mod' '*go.mod.tmpl' | xargs grep -hE 'github.com/gestgo/gest/\S+ v' | grep -v '=>' | grep -oE 'v[0-9][^ ]*' | sort -u; }

case "$step" in
prepare)
  git ls-files '*go.mod' '*go.mod.tmpl' | xargs sed -i -E "/=>/! s#(github.com/gestgo/gest/[^ ]+) v[^ ]+#\1 $version#"
  echo "All modules now require $version. Run ./scripts/each.sh go test ./..., then commit."
  ;;
tag)
  [[ -z "$(git status --porcelain --ignore-submodules=dirty)" ]] || { echo "commit your changes first" >&2; exit 1; }
  [[ "$(requires)" == "$version" ]] || { echo "go.mod files require $(requires | xargs), not $version; run prepare first" >&2; exit 1; }
  for m in "${modules[@]}"; do git tag -a "$m/$version" -m "Release $m $version"; done
  echo "Created ${#modules[@]} tags. Nothing was pushed."
  ;;
esac
