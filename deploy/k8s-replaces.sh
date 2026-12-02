#!/usr/bin/env bash
# k8s-replaces.sh VERSION: the replace lines k8s.io/kubernetes@vVERSION needs
# (its staging modules are required at v0.0.0), printed for go.mod.
set -euo pipefail
v=${1:?usage: k8s-replaces.sh 1.36.7}
mod=$(go mod download -json "k8s.io/kubernetes@v$v" | sed -n 's/.*"GoMod": "\(.*\)".*/\1/p')
grep -E '^\s+k8s.io/[a-z0-9-]+ v0\.0\.0$' "$mod" | awk -v v="$v" '{sub(/^1\./,"0.",v); printf "\t%s => %s v%s\n", $1, $1, v}'
