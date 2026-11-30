#!/bin/sh
# Every TLC run of the report in tla/dispatch/README.md, one after another, with what each is expected to print.
# Same environment as check.sh (TLA2TOOLS, JAVA; TLC_MEM, TLC_TIME). Prints one line per run; exits 1 if a run's
# result differs from the one expected.
set -u
here=$(cd "$(dirname "$0")" && pwd)
bad=0
run() { # run NAME CONFIG EXPECTED [KEY=VALUE ...]
  name=$1 cfg=$2 want=$3
  shift 3
  TLC_CFG=$cfg "$here/check.sh" "$name" "$@" > /dev/null
  out=${TLC_OUT:-$TMPDIR/tlc-dispatch}/$name/tlc.out
  got=$(grep -oE "Invariant [A-Za-z]+ is violated|Temporal properties were violated|No error has been found" "$out" | head -1)
  [ -n "$got" ] || got="no result: $(tail -1 "$out")"
  states=$(grep -oE "[0-9,]+ distinct states found" "$out" | tail -1)
  case $got in *"$want"*) mark=ok ;; *) mark=UNEXPECTED; bad=1 ;; esac
  printf '%-22s %-11s %-45s %s\n' "$name" "$mark" "$got" "$states"
}
NOSTOP="OwnerCancels=FALSE LoopStops=FALSE"
# Findings on the code at cfc3c083.
run finding1-loop      MC.cfg     NotStuck   MaxFaults=0 'Faults={}' OwnerCancels=FALSE
run finding1-cancel    MC.cfg     NotStuck   MaxFaults=0 'Faults={}' LoopStops=FALSE
run finding2           MC.cfg     NotStuck   $NOSTOP 'Faults={"lapse"}' MaxFaults=1
run finding3           Guards.cfg NotStuck   MaxFaults=2
run finding4-write     MC.cfg     NotStuck   $NOSTOP 'Faults={"write"}' MaxFaults=1
# The code before #1444's fix (ecff2502), and the self-update from it to cfc3c083.
run before1444         MC.cfg     NotStuck   $NOSTOP 'Faults={"restart"}' MaxFaults=2 'NodeCode="old"'
run upgrade            MC.cfg     "No error" $NOSTOP 'Faults={"restart"}' MaxFaults=2 'NodeCode="oldThenNew"'
# Passes: every fault but the lease's lapse, up to five; and the guard bound with every fault, once.
run pass-5faults       Guards.cfg "No error" MaxFaults=5 'Faults={"disconnect","restart","transient"}'
run pass-guards        Guards.cfg "No error"
# Each guard broken alone (breaks/*.patch is the same break in the Go code).
F2='Faults={"disconnect","restart","transient"}'
run break-atomicStart        Guards.cfg NotStuck 'Broken={"atomicStart"}'
run break-adoptStartQueued   Guards.cfg NotStuck 'Broken={"adoptStartQueued"}'
run break-hold               Guards.cfg NotStuck 'Broken={"hold"}'
run break-replaySkip         Guards.cfg NotStuck 'Broken={"replaySkip"}' "$F2" MaxFaults=2
run break-releaseOnReject    Guards.cfg NotStuck 'Broken={"releaseOnReject"}'
run break-unknownTakesResult Guards.cfg NotStuck 'Broken={"unknownTakesResult"}'
run break-endedStarts        Guards-write.cfg TrueReason 'Broken={"endedStarts"}'
run break-leaseReaper        Guards.cfg "No error" 'Broken={"leaseReaper"}'
run break-settleMissing      Guards.cfg "No error" 'Broken={"settleMissing"}'
exit $bad
