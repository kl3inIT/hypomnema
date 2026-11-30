#!/bin/sh
# Runs TLC on DispatchReport.tla with one configuration (issue #1464).
#   tla/dispatch/check.sh [NAME] [KEY=VALUE ...]
# NAME labels the run; each KEY=VALUE replaces a constant, such as Broken={"hold"} or NodeCode="old".
# Needs TLA2TOOLS (tla2tools.jar v1.7.4, sha256 936a2620...0e88) and JAVA (Java 11 or later; tried with Temurin
# 25.0.5.1+2). Every run is capped at TLC_MEM of heap (default 3g), TLC_TIME seconds (default 1800), and the
# process at twice the heap in virtual memory.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
name=${1:-main}
[ $# -gt 0 ] && shift
: "${TLA2TOOLS:?set TLA2TOOLS to tla2tools.jar}" "${JAVA:=java}"
echo "936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88  $TLA2TOOLS" | sha256sum -c --quiet
mem=${TLC_MEM:-3g}
out=${TLC_OUT:-${TMPDIR:?}/tlc-dispatch}/$name
rm -rf "$out" && mkdir -p "$out"
cp "$here/DispatchReport.tla" "$out/"
# The configuration: MC.cfg with the constants given replaced.
cp "$here/${TLC_CFG:-MC.cfg}" "$out/MC.cfg"
for kv in "$@"; do
  key=${kv%%=*}
  val=${kv#*=}
  sed -i "s|^    $key = .*|    $key = $val|" "$out/MC.cfg"
done
cd "$out"
heap_kb=$(( $(echo "$mem" | tr -d g) * 1024 * 1024 ))
start=$(date +%s)
set +e
( ulimit -v $(( heap_kb * 2 + 2097152 )); timeout "${TLC_TIME:-1800}" "$JAVA" -Xmx"$mem" -XX:+UseParallelGC \
    -Djava.io.tmpdir="$out" -cp "$TLA2TOOLS" tlc2.TLC -config MC.cfg -workers "${TLC_WORKERS:-2}" \
    -deadlock -coverage 60 -metadir "$out/states" DispatchReport.tla ) > tlc.out 2>&1
code=$?
set -e
echo "$name: exit $code in $(( $(date +%s) - start ))s; output $out/tlc.out"
exit $code
