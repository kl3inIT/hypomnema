#!/usr/bin/env bash
# race_parts.sh <workflow> <group>-<part>of<parts> <package>
#
# Splits one package's tests between the Race jobs of the workflow's matrix (issue #3084): part i takes every
# parts-th name of `go test -list`, starting at the i-th, as Bazel's test sharding hands tests to shards in turn, so
# a new test is in a part without anyone naming it. Prints the -run pattern of the job's part, after failing unless
# the parts the matrix names run every test of the package exactly once.
set -euo pipefail

workflow=$1 job=$2 package=$3
group=${job%-*of*}

# The names `go test` runs: tests, fuzz tests and examples, not benchmarks.
all=$(make -s race-list RACE_PACKAGES="$package" | grep -E '^(Test|Fuzz|Example)')

# The -run pattern of one part, named <part>of<parts>.
pattern() {
  awk -v i="${1%of*}" -v n="${1#*of}" '(NR - 1) % n == i - 1' <<<"$all" | paste -sd '|' | sed 's/.*/^(&)$/'
}

parts=$(grep -oE "\"$group-[0-9]+of[0-9]+\"" "$workflow" | tr -d '"')
ran=""
for part in $parts; do
  run=$(pattern "${part#"$group"-}")
  ran+=$(grep -E "$run" <<<"$all" || true)$'\n'
done
if ! diff <(sort <<<"$all") <(sed '/^$/d' <<<"$ran" | sort) >&2; then
  echo "the $group jobs in $workflow do not run each test once: < is run by none, > is run twice" >&2
  exit 1
fi
echo "$(wc -l <<<"$all") tests of $package, each in one of: $(paste -sd ' ' <<<"$parts")" >&2

pattern "${job#"$group"-}"
