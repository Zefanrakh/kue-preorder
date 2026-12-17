#!/usr/bin/env bash
# `make check`: the steps of the full gate in order, stopping at the first that
# fails. It always ends with one line that says how far it got and what the
# tests did. Quote that line in the PR: counting lines of the log by hand got
# it wrong twice, and a gate that stopped early ran none of the later steps (#55).
set -uo pipefail
cd "$(git rev-parse --show-toplevel)" || exit 1
make=${MAKE:-make}
steps=(versions lint codegen test ts)

log=$(mktemp)
trap 'rm -f "$log"' EXIT
commit=$(git rev-parse --short HEAD)
[[ -n "$(git status --porcelain)" ]] && commit+=" + uncommitted changes"

ran=() failed="" code=0
for step in "${steps[@]}"; do
  if [[ "$step" == test ]]; then
    "$make" --no-print-directory "$step" 2>&1 | tee "$log"
    code=${PIPESTATUS[0]}
  else
    "$make" --no-print-directory "$step"
    code=$?
  fi
  ((code != 0)) && { failed=$step; break; }
  ran+=("$step")
done

tests="tests not run"
if [[ -s "$log" ]]; then
  # Package lines only: "ok<tab>path" and "FAIL<tab>path", not "ok buf 1.73.0".
  ok=$(grep -cE $'^ok +\t' "$log")
  bad=$(grep -E $'^FAIL\t' "$log" | cut -f2 | sed 's#^github.com/Zefanrakh/kue-preorder/##' | sort -u | tr '\n' ' ')
  tests="test packages: $ok ok, $(wc -w <<< "$bad" | tr -d ' ') failed${bad:+ (${bad% })}"
  # A test step that passed without running a package proves nothing.
  ((ok == 0 && code == 0)) && { failed=test code=1; }
fi
if [[ -z "$failed" ]]; then
  result="GREEN (${ran[*]})"
else
  skipped=""
  for step in "${steps[@]}"; do
    [[ "$step" == "$failed" || " ${ran[*]:-} " == *" $step "* ]] || skipped+=" $step"
  done
  result="RED at $failed, exit $code (passed: ${ran[*]:-none}; not run:${skipped:- none})"
fi
printf '\ncheck: %s · %s · %s · %s · %dm%02ds\n' "$result" "$tests" "$(go env GOVERSION)" "$commit" $((SECONDS / 60)) $((SECONDS % 60))
exit "$code"
