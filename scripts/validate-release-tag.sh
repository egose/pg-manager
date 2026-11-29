#!/usr/bin/env bash

set -euo pipefail

tag=${1:-}
pattern='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'

if [[ ! "$tag" =~ $pattern ]]; then
  printf 'release tag must use stable SemVer (vMAJOR.MINOR.PATCH): %s\n' "$tag" >&2
  exit 1
fi
