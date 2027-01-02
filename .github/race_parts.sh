#!/usr/bin/env bash
# race_parts.sh <workflow> <group>-<part>of<parts> <package>...
#
# Splits a group of the Race matrix between jobs (issues #3084, #3095): part i takes every parts-th item, starting at
# the i-th, as Bazel's test sharding hands tests to shards in turn, so a new one is in a part without anyone naming
# it. The items of a group of one package are its tests (`go test -list`), and the script prints the -run pattern of
# the job's part. The items of a group of several are its packages, and it prints the part's packages: a package's
# tests share what its test binary makes once, such as the migrated database, so splitting them would make it twice.
# It first fails unless, in each matrix list that names the group, the parts run every item exactly once.
set -euo pipefail

workflow=$1 job=$2
shift 2
group=${job%-*of*}

if [ $# -eq 1 ]; then
  what="tests of $1"
  # The names `go test` runs: tests, fuzz tests and examples, not benchmarks.
  all=$(make -s race-list RACE_PACKAGES="$1" | grep -E '^(Test|Fuzz|Example)')
else
  what="packages of $group"
  all=$(printf '%s\n' "$@")
fi

# The items of one part, named <part>of<parts>.
items() {
  awk -v i="${1%of*}" -v n="${1#*of}" '(NR - 1) % n == i - 1' <<<"$all"
}

# The -run pattern of one part's tests.
pattern() {
  items "$1" | paste -sd '|' | sed 's/.*/^(&)$/'
}

lists=$(grep -oE '\[("[a-z0-9-]+",?)+\]' "$workflow" | grep -E "\"$group-[0-9]+of[0-9]+\"" || true)
if [ -z "$lists" ]; then
  echo "no matrix list in $workflow names a part of $group" >&2
  exit 1
fi
while IFS= read -r list; do
  parts=$(grep -oE "\"$group-[0-9]+of[0-9]+\"" <<<"$list" | tr -d '"')
  ran=""
  for part in $parts; do
    if [ $# -eq 1 ]; then
      run=$(pattern "${part#"$group"-}")
      ran+=$(grep -E "$run" <<<"$all" || true)$'\n'
    else
      ran+=$(items "${part#"$group"-}")$'\n'
    fi
  done
  if grep -qF "\"$group\"" <<<"$list"; then
    echo "$list in $workflow names $group whole beside its parts, which runs each twice" >&2
    exit 1
  fi
  if ! diff <(sort <<<"$all") <(sed '/^$/d' <<<"$ran" | sort) >&2; then
    echo "the $group jobs of $list in $workflow do not run each once: < is run by none, > is run twice" >&2
    exit 1
  fi
  echo "$(wc -l <<<"$all") $what, each in one of: $(paste -sd ' ' <<<"$parts")" >&2
done <<<"$lists"

if [ $# -eq 1 ]; then
  pattern "${job#"$group"-}"
else
  items "${job#"$group"-}"
fi
