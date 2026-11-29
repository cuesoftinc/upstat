#!/usr/bin/env bash
# Fails when a workflow's gcloud run deploy or update does not set DD_VERSION; exit 3 on violations, 1 when broken.
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1
shopt -s nullglob
files=(.github/workflows/*.yml .github/workflows/*.yaml)
[ "${#files[@]}" -gt 0 ] || { echo "no workflow files read" >&2; exit 1; }
checked=0
bad=0
for f in "${files[@]}"; do
  out=$(awk '
    { line = $0 }
    /\\[[:space:]]*$/ { sub(/\\[[:space:]]*$/, "", line); buf = buf line " "; next }
    { print FNR "\t" buf line; buf = "" }
  ' "$f") || { echo "cannot read $f" >&2; exit 1; }
  while IFS=$'\t' read -r n stmt; do
    [[ "$stmt" =~ gcloud[[:space:]]+run[[:space:]]+(deploy|services[[:space:]]+update|jobs[[:space:]]+update|jobs[[:space:]]+deploy) ]] || continue
    checked=$((checked + 1))
    if [[ "$stmt" != *DD_VERSION=* ]]; then
      echo "$f:$n: gcloud run statement does not set DD_VERSION"
      bad=$((bad + 1))
    fi
  done <<<"$out"
done
echo "checked $checked statements"
[ "$checked" -gt 0 ] || { echo "no gcloud run statements read" >&2; exit 1; }
[ "$bad" -eq 0 ] || exit 3
