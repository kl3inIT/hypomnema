--------------------------- MODULE DispatchReport ---------------------------
(***************************************************************************)
(* One Dispatch between one node and the control plane, as the code on     *)
(* main is at cfc3c083 (after #1444's fix, PR #1467). Issue #1464.         *)
(*                                                                         *)
(* The rule (owner, issue #1464, word for word):                           *)
(*   "When the worker has reported finished, its result is saved, or the   *)
(*   Task runs again with a clear reason."                                 *)
(* The owner's reading (2026-11-30): a Task the owner canceled is fine; a  *)
(* result that waits for someone to abandon the Dispatch breaks the rule.  *)
(*                                                                         *)
(* Every action names the function it describes; README.md maps each to    *)
(* file:line at cfc3c083. Abbreviations: cp = control plane                *)
(* (internal/controlplane/orchestration), nd = the node's state.db         *)
(* (internal/node/statedb), nv = the daemon's and Supervisor's memory,     *)
(* lost on a restart (internal/node/daemon, internal/node/runner),         *)
(* wk = the worker's process (shim + CLI), which outlives the daemon.     *)
(***************************************************************************)
EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS
    NodeCode,     \* "new": cfc3c083; "old": before #1444 (ecff2502);
                  \* "oldThenNew": old until the node's first restart (the self-update of #1444)
    Broken,       \* the guards removed for an "able to fail" run (README.md, "Guards")
    MaxFaults,    \* how many faults (disconnects, restarts, lapses, transient answers) a behaviour has
    Faults,       \* the kinds of fault a run allows: "disconnect", "restart", "lapse", "transient", and
                  \* "write" (the node's db.Start fails: a disk or SQLite error; not in the issue's list)
    OwnerCancels, \* TRUE: the owner may cancel the Task once
    LoopStops     \* TRUE: the loop guard may stop the worker once (loopguard.go)

VARIABLES cp, nd, nv, wk, toCP, toNode, h

vars == <<cp, nd, nv, wk, toCP, toNode, h>>

-----------------------------------------------------------------------------
(* Which code runs. A guard named in Broken is removed, as in a scratch    *)
(* copy of the Go code (README.md lists each patch).                       *)
NewNode == nd.ver = "new"
NG(g) == NewNode /\ g \notin Broken      \* a node guard of #1444's fix
CG(g) == g \notin Broken                 \* a control plane guard

Live == {"starting", "running", "stopping"}
Settled(s) == s \in {"succeeded", "failed", "canceled", "expired"}

\* reportable (dispatch.go:557-564), restricted to the classes the model has:
\* "none" is the worker's own finish; "start_failed" the node's.
Reportable(s) ==
    CASE s = "starting"     -> {"start_failed"}
      [] s = "running"      -> {"none"}
      [] s = "unknown"      -> IF CG("unknownTakesResult") THEN {"none"} ELSE {}
      [] s = "stop_unknown" -> {"none"}
      [] OTHER              -> {}

\* waitsForStart (daemon.go:768-777), the kinds the model has.
WaitsForStart(k) == k \in {"finished", "exited", "stopped"}

Range(s) == {s[i] : i \in 1..Len(s)}
InOutbox(id) == \E i \in 1..Len(nd.outbox) : nd.outbox[i].id = id
Without(s, id) == SelectSeq(s, LAMBDA x : x.id # id)
StartPending(box) == \E i \in 1..Len(box) : box[i].k = "started"   \* StartPending, statedb.go:286

\* held (daemon.go:782-797): a report waits behind its Dispatch's unacknowledged start.
Held(r, box) == NG("hold") /\ WaitsForStart(r.k) /\ StartPending(box)

Rep(id, k, e, c) == [id |-> id, k |-> k, e |-> e, c |-> c]
Msg(r) == [t |-> "rep", r |-> r]
\* send (daemon.go:721): a message goes on the session's channel, or is dropped while none is open.
Send(q, r) == IF nv.conn = "open" THEN Append(q, Msg(r)) ELSE q
\* sendDurable (daemon.go:800) at the new code; sendReport at the old.
SendDurable(q, r, box) == IF Held(r, box) THEN q ELSE Send(q, r)

\* openOut (daemon.go:623-650): the outbox in order, skipping what waits for a start replayed before it.
RECURSIVE Replay(_, _)
Replay(s, seen) ==
    IF s = <<>> THEN <<>>
    ELSE LET r == Head(s) IN
         IF NG("replaySkip") /\ seen /\ WaitsForStart(r.k) THEN Replay(Tail(s), seen)
         ELSE <<Msg(r)>> \o Replay(Tail(s), seen \/ r.k = "started")

\* release (daemon.go:807-820): the reports that waited for the start, in order.
RECURSIVE Released(_, _)
Released(q, s) ==
    IF s = <<>> THEN q
    ELSE Released(IF WaitsForStart(Head(s).k) THEN SendDurable(q, Head(s), s) ELSE q, Tail(s))

Fault == h.faults < MaxFaults
May(kind) == kind \in Faults /\ Fault
Kill(w) == IF w.st \in {"launched", "cli"} THEN [w EXCEPT !.st = "stopped"] ELSE w

-----------------------------------------------------------------------------
(* The control plane's writes.                                             *)

\* settle (dispatch.go:728-836) and afterSettle (839-908): the Task follows its Dispatch; a cancel requested wins.
Settle(c, to, why) ==
    [c EXCEPT !.st = to, !.lease = FALSE, !.cause = "", !.outcome = why,
              !.task = IF c.cancelReq THEN "canceled"
                       ELSE CASE to = "succeeded" -> "succeeded"
                              [] to = "canceled"  -> "canceled"
                              [] OTHER            -> "retry"]

\* markUnknown (dispatch.go:999-1019): the Task is blocked (dispatch_unknown).
MarkUnknown(c, to, cause) == [c EXCEPT !.st = to, !.cause = cause, !.lease = FALSE, !.task = "blocked"]

\* settleStopped (dispatch.go:545-552)
SettleStopped(c) == IF c.stalled THEN Settle(c, "failed", "stalled") ELSE Settle(c, "canceled", "canceled")

SameFinish(c, cls) ==
    \/ cls = "none" /\ c.st = "succeeded" /\ c.outcome = "worker"
    \/ cls = "start_failed" /\ c.st = "failed" /\ c.outcome = "start_failed"

Ok(c, e) == [c |-> c, s |-> "ok", e |-> e]
Rej(c) == [c |-> c, s |-> "rej", e |-> 0]

\* What one report does in its transaction (nodeapi/reports.go:18-45 calls these):
Apply(c, r) ==
    IF r.k = "accept" THEN                          \* AcceptDispatch, dispatch.go:283-305; SQL dispatches.sql:87-94
        IF c.st = "queued" THEN Ok([c EXCEPT !.st = "starting", !.ep = c.ep + 1, !.lease = TRUE], c.ep + 1)
        ELSE Rej(c)
    ELSE IF r.k = "reattach" THEN                   \* ReattachDispatch, dispatch.go:679-722; SQL dispatches.sql:155-160
        IF c.st = "unknown" /\ c.cause = "lease_lost" /\ c.ep = r.e /\ c.pref
        THEN LET c1 == [c EXCEPT !.st = "running", !.ep = c.ep + 1, !.lease = TRUE, !.cause = "", !.task = "running"]
             IN Ok(IF c.cancelReq THEN [c1 EXCEPT !.st = "stopping", !.stopAcked = FALSE] ELSE c1, c.ep + 1)
        ELSE Rej(c)
    ELSE IF r.e # c.ep THEN Rej(c)                  \* checkEpoch, dispatch.go:1377-1384
    ELSE IF r.k = "started" THEN                    \* ReportStarted, dispatch.go:427-466; MarkStarted, dispatches.sql:111-114
        IF c.st = "starting" THEN Ok([c EXCEPT !.st = "running", !.pref = TRUE], 0) ELSE Rej(c)
    ELSE IF r.k = "finished" THEN                   \* ReportFinished, dispatch.go:570-632
        IF Settled(c.st) THEN (IF SameFinish(c, r.c) THEN Ok(c, 0) ELSE Rej(c))
        ELSE IF r.c \in Reportable(c.st)
             THEN Ok(IF r.c = "none" THEN Settle(c, "succeeded", "worker") ELSE Settle(c, "failed", "start_failed"), 0)
             ELSE Rej(c)
    ELSE IF r.k = "exited" THEN                     \* ReportExited, dispatch.go:524-539
        IF c.st = "stopping" THEN Ok(SettleStopped(c), 0)
        ELSE IF c.st \in {"starting", "running"} THEN Ok(MarkUnknown(c, "unknown", "exited"), 0)
        ELSE Rej(c)
    ELSE                                            \* "stopped": ReportStopped, dispatch.go:503-518
        IF c.st = "canceled" THEN Ok(c, 0)
        ELSE IF c.st \in {"stopping", "stop_unknown"} THEN Ok(SettleStopped(c), 0)
        ELSE Rej(c)

-----------------------------------------------------------------------------
Init ==
    /\ cp = [st |-> "queued", ep |-> 0, pref |-> FALSE, cause |-> "", lease |-> FALSE, stopAcked |-> FALSE,
             stalled |-> FALSE, cancelReq |-> FALSE, task |-> "running", outcome |-> "", rcpt |-> {},
             stopSent |-> FALSE]
    /\ nd = [row |-> "none", nep |-> 0, nref |-> FALSE, startQ |-> FALSE, outbox |-> <<>>, lineRead |-> FALSE,
             ver |-> IF NodeCode = "new" THEN "new" ELSE "old"]
    /\ nv = [conn |-> "open", disp |-> "none", known |-> FALSE, sup |-> "none", started |-> FALSE,
             adopted |-> FALSE, stopping |-> FALSE, startFailed |-> FALSE, retry |-> {}, hbOut |-> FALSE,
             startPhase |-> "", endTried |-> FALSE]
    /\ wk = [st |-> "none", cliRan |-> FALSE, sig |-> FALSE]
    /\ toCP = <<>>
    /\ toNode = <<[t |-> "offer"]>>   \* the session sends the queued Dispatch's offer (session.push, nodeapi.go:733-829)
    /\ h = [done |-> FALSE, faults |-> 0, nid |-> 1, cancel |-> FALSE, loop |-> FALSE]

-----------------------------------------------------------------------------
(* The control plane.                                                      *)

\* session.handle TypeReport (nodeapi.go:950-956) -> apply -> nodeCall's receipt (dispatch.go:1281-1346)
CPReport ==
    /\ toCP # <<>> /\ Head(toCP).t = "rep"
    /\ LET r == Head(toCP).r IN
       IF \E x \in cp.rcpt : x.id = r.id
       THEN LET x == CHOOSE x \in cp.rcpt : x.id = r.id IN
            /\ toNode' = Append(toNode, [t |-> "ack", id |-> r.id, s |-> "ok", e |-> x.e])
            /\ UNCHANGED cp
       ELSE LET res == Apply(cp, r) IN
            /\ cp' = IF res.s = "ok" THEN [res.c EXCEPT !.rcpt = @ \cup {[id |-> r.id, e |-> res.e]}] ELSE cp
            /\ toNode' = Append(toNode, [t |-> "ack", id |-> r.id, s |-> res.s, e |-> res.e])
    /\ toCP' = Tail(toCP)
    /\ UNCHANGED <<nd, nv, wk, h>>

\* A report the control plane could not apply for now (apply's default case, reports.go:36-37): a fault.
CPTransient ==
    /\ May("transient") /\ toCP # <<>> /\ Head(toCP).t = "rep"
    /\ ~\E x \in cp.rcpt : x.id = Head(toCP).r.id
    /\ toNode' = Append(toNode, [t |-> "ack", id |-> Head(toCP).r.id, s |-> "tr", e |-> 0])
    /\ toCP' = Tail(toCP)
    /\ h' = [h EXCEPT !.faults = @ + 1]
    /\ UNCHANGED <<cp, nd, nv, wk>>

\* Heartbeat (dispatch.go:385-422; RenewLease, dispatches.sql:96-102)
CPBeat ==
    /\ toCP # <<>> /\ Head(toCP).t = "hb"
    /\ LET ok == Head(toCP).e = cp.ep /\ cp.st \in Live /\ cp.lease IN
       /\ cp' = IF ok /\ cp.st = "stopping" THEN [cp EXCEPT !.stopAcked = TRUE] ELSE cp
       /\ toNode' = Append(toNode, [t |-> "hback", ok |-> ok, stop |-> ok /\ cp.st = "stopping"])
    /\ toCP' = Tail(toCP)
    /\ UNCHANGED <<nd, nv, wk, h>>

\* A stop the session pushes once per epoch (nodeapi.go:831-842)
CPPushStop ==
    /\ nv.conn = "open" /\ cp.st = "stopping" /\ ~cp.stopSent
    /\ cp' = [cp EXCEPT !.stopSent = TRUE]
    /\ toNode' = Append(toNode, [t |-> "stop"])
    /\ UNCHANGED <<nd, nv, wk, toCP, h>>

\* Hello (connect.go:63-89): settleMissing (105-134), then a disposition per claim (136-182), one transaction.
Hello ==
    /\ nv.conn = "down"
    /\ LET held  == nd.row # "none"
           claim == nd.row = "accepted" /\ nd.nep > 0
           to(d) == [nv EXCEPT !.conn = "hello", !.disp = d]
       IN
       IF ~held /\ cp.st \in {"starting", "running", "unknown", "stop_unknown"} /\ CG("settleMissing")
       THEN cp' = Settle(cp, "failed", "lost") /\ nv' = to("none")
       ELSE IF ~claim THEN cp' = cp /\ nv' = to("none")
       ELSE IF Settled(cp.st) \/ cp.st = "queued" THEN cp' = cp /\ nv' = to("release")
       ELSE IF cp.st \in {"unknown", "stop_unknown"} /\ ~cp.pref
       THEN cp' = Settle(cp, "failed", "not_started") /\ nv' = to("release")
       ELSE IF cp.st \in {"unknown", "stop_unknown"} THEN cp' = cp /\ nv' = to("reattach")
       ELSE IF cp.ep = nd.nep                        \* RetainLease, dispatches.sql:104-109
       THEN cp' = [cp EXCEPT !.lease = TRUE] /\ nv' = to("retain")
       ELSE cp' = cp /\ nv' = to("release")
    /\ UNCHANGED <<nd, wk, toCP, toNode, h>>

\* Reap (dispatch.go:1039-1163). A lease lasts LeaseDuration (minutes) and the node renews it every LeaseEvery for
\* each Dispatch it holds accepted (renewLeases, daemon.go:656-681). Without a fault it runs out only once the node
\* holds the Dispatch no more; any other lapse is the fault LeaseLapses.
LeaseRunsOut ==
    /\ cp.lease /\ cp.st \in Live /\ nd.row = "none"
    /\ cp' = [cp EXCEPT !.lease = FALSE]
    /\ UNCHANGED <<nd, nv, wk, toCP, toNode, h>>

\* Time passes without a renewal even though the node renews (a slow network, a control plane away): a fault.
LeaseLapses ==
    /\ May("lapse") /\ cp.lease /\ cp.st \in Live
    /\ cp' = [cp EXCEPT !.lease = FALSE]
    /\ h' = [h EXCEPT !.faults = @ + 1]
    /\ UNCHANGED <<nd, nv, wk, toCP, toNode>>

ReapLease ==                       \* reapLeases, dispatch.go:1115-1142
    /\ CG("leaseReaper")
    /\ ~cp.lease /\ cp.st \in Live
    /\ cp' = MarkUnknown(cp, IF cp.st = "stopping" THEN "stop_unknown" ELSE "unknown", "lease_lost")
    /\ UNCHANGED <<nd, nv, wk, toCP, toNode, h>>

ReapStop ==                        \* reapLeases' unconfirmed stops, dispatch.go:1144-1160
    /\ cp.st = "stopping" /\ cp.stopAcked
    /\ cp' = MarkUnknown(cp, "stop_unknown", "stop_timeout")
    /\ UNCHANGED <<nd, nv, wk, toCP, toNode, h>>

\* CancelTask (service.go:773-808), the owner's, at most once.
OwnerCancel ==
    /\ OwnerCancels /\ ~h.cancel /\ cp.task \in {"running", "blocked"}
    /\ cp' = CASE cp.st = "queued" -> Settle([cp EXCEPT !.cancelReq = TRUE], "canceled", "canceled")
               [] cp.st \in {"starting", "running"} ->
                    [cp EXCEPT !.cancelReq = TRUE, !.st = "stopping", !.stopAcked = FALSE, !.stopSent = FALSE]
               [] OTHER -> [cp EXCEPT !.cancelReq = TRUE]
    /\ h' = [h EXCEPT !.cancel = TRUE]
    /\ UNCHANGED <<nd, nv, wk, toCP, toNode>>

\* The loop guard stops a worker that repeats one failing call (loopguard.go:80-91), at most once.
LoopStop ==
    /\ LoopStops /\ ~h.loop /\ cp.st = "running"
    /\ cp' = [cp EXCEPT !.stalled = TRUE, !.st = "stopping", !.stopAcked = FALSE, !.stopSent = FALSE]
    /\ h' = [h EXCEPT !.loop = TRUE]
    /\ UNCHANGED <<nd, nv, wk, toCP, toNode>>

-----------------------------------------------------------------------------
(* The node's daemon.                                                      *)

\* offered (handle.go:115-132): AddOffer records the offer and queues the accept in one transaction.
NOffer ==
    /\ nv.conn = "open" /\ toNode # <<>> /\ Head(toNode).t = "offer"
    /\ LET r == Rep(h.nid, "accept", 0, "") IN
       /\ nd' = [nd EXCEPT !.row = "offered", !.outbox = Append(@, r)]
       /\ toCP' = Send(toCP, r)
    /\ toNode' = Tail(toNode)
    /\ h' = [h EXCEPT !.nid = @ + 1]
    /\ UNCHANGED <<cp, nv, wk>>

TheAck == Head(toNode)
TheReport == CHOOSE r \in Range(nd.outbox) : r.id = TheAck.id

\* acked (handle.go:134-191): an answer to a report already done is ignored.
NAckGone ==
    /\ nv.conn = "open" /\ toNode # <<>> /\ TheAck.t = "ack" /\ ~InOutbox(TheAck.id)
    /\ toNode' = Tail(toNode)
    /\ UNCHANGED <<cp, nd, nv, wk, toCP, h>>

\* acked, AckTransient: the report is sent again after retryTransient (handle.go:165-170).
NAckTransient ==
    /\ nv.conn = "open" /\ toNode # <<>> /\ TheAck.t = "ack" /\ InOutbox(TheAck.id) /\ TheAck.s = "tr"
    /\ nv' = [nv EXCEPT !.retry = @ \cup {TheReport}]
    /\ toNode' = Tail(toNode)
    /\ UNCHANGED <<cp, nd, wk, toCP, h>>

\* applied for an accept or a reattach (handle.go:201-249), then Done.
NAckAccept ==
    /\ nv.conn = "open" /\ toNode # <<>> /\ TheAck.t = "ack" /\ InOutbox(TheAck.id) /\ TheAck.s # "tr"
    /\ TheReport.k \in {"accept", "reattach"}
    /\ LET r == TheReport IN
       IF TheAck.s = "rej" THEN            \* Release, forget, Remove
          /\ wk' = Kill(wk)
          /\ nv' = [nv EXCEPT !.sup = "none", !.known = FALSE]
          /\ nd' = [nd EXCEPT !.row = "none", !.outbox = Without(@, r.id)]
          /\ toNode' = Tail(toNode) /\ UNCHANGED toCP
       ELSE IF nd.row = "none" THEN        \* db.Get fails: handle returns the error and the session ends
          /\ nv' = [nv EXCEPT !.conn = "down", !.hbOut = FALSE]
          /\ toCP' = <<>> /\ toNode' = <<>> /\ UNCHANGED <<nd, wk>>
       ELSE IF nd.row = "ended" THEN
          /\ nd' = [nd EXCEPT !.outbox = Without(@, r.id)]
          /\ toNode' = Tail(toNode) /\ UNCHANGED <<nv, wk, toCP>>
       ELSE
          /\ nd' = [nd EXCEPT !.row = "accepted", !.nep = TheAck.e, !.outbox = Without(@, r.id)]
          /\ IF r.k = "accept" /\ ~nv.known /\ wk.st = "none"
             THEN \* start (handle.go:266-328) launches the worker: its setup and launch are one step here.
                  /\ nv' = [nv EXCEPT !.known = TRUE, !.sup = "watch", !.started = FALSE, !.adopted = FALSE,
                                      !.stopping = FALSE, !.endTried = FALSE]
                  /\ wk' = [wk EXCEPT !.st = "launched"]
             ELSE UNCHANGED <<nv, wk>>
          /\ toNode' = Tail(toNode) /\ UNCHANGED toCP
    /\ UNCHANGED <<cp, h>>

\* applied for a final report (handle.go:250-253): forget and Remove; then Done.
NAckFinal ==
    /\ nv.conn = "open" /\ toNode # <<>> /\ TheAck.t = "ack" /\ InOutbox(TheAck.id) /\ TheAck.s # "tr"
    /\ TheReport.k \in {"finished", "exited", "stopped"}
    /\ nd' = [nd EXCEPT !.row = "none", !.outbox = Without(@, TheAck.id)]
    /\ nv' = [nv EXCEPT !.known = FALSE]
    /\ toNode' = Tail(toNode)
    /\ UNCHANGED <<cp, wk, toCP, h>>

\* acked for the start: Done, then release sends what waited for it (handle.go:182-188), committed or rejected.
NAckStarted ==
    /\ nv.conn = "open" /\ toNode # <<>> /\ TheAck.t = "ack" /\ InOutbox(TheAck.id) /\ TheAck.s # "tr"
    /\ TheReport.k = "started"
    /\ LET box == Without(nd.outbox, TheAck.id) IN
       /\ nd' = [nd EXCEPT !.outbox = box]
       /\ toCP' = IF NewNode /\ (CG("releaseOnReject") \/ TheAck.s = "ok") THEN Released(toCP, box) ELSE toCP
    /\ toNode' = Tail(toNode)
    /\ UNCHANGED <<cp, nv, wk, h>>

\* The heartbeat's answer (acked's ephemeral case, handle.go:141-157; beat, handle.go:341-355).
NAckBeat ==
    /\ nv.conn = "open" /\ toNode # <<>> /\ TheAck.t = "hback"
    /\ IF TheAck.ok
       THEN /\ toNode' = Tail(toNode) /\ UNCHANGED toCP
            /\ IF TheAck.stop /\ nv.sup = "watch"
               THEN nv' = [nv EXCEPT !.hbOut = FALSE, !.stopping = TRUE] /\ wk' = [wk EXCEPT !.sig = TRUE]
               ELSE nv' = [nv EXCEPT !.hbOut = FALSE] /\ UNCHANGED wk
       ELSE \* errLeaseRefused: the session ends and the node says hello again
            /\ nv' = [nv EXCEPT !.conn = "down", !.hbOut = FALSE]
            /\ toCP' = <<>> /\ toNode' = <<>> /\ UNCHANGED wk
    /\ UNCHANGED <<cp, nd, h>>

\* TypeStop (handle.go:32-39) -> stop (handle.go:330-338) -> Supervisor.Stop (supervisor.go:517-553)
NStopMsg ==
    /\ nv.conn = "open" /\ toNode # <<>> /\ TheAck.t = "stop"
    /\ IF nv.sup = "watch"
       THEN nv' = [nv EXCEPT !.stopping = TRUE] /\ wk' = [wk EXCEPT !.sig = TRUE]
       ELSE UNCHANGED <<nv, wk>>
    /\ toNode' = Tail(toNode)
    /\ UNCHANGED <<cp, nd, toCP, h>>

\* renewLeases (daemon.go:656-681): one lease heartbeat in flight is enough for the model.
NBeat ==
    /\ nv.conn = "open" /\ nd.row = "accepted" /\ ~nv.hbOut
    /\ ~\E r \in Range(nd.outbox) : r.k = "reattach"
    /\ toCP' = Append(toCP, [t |-> "hb", e |-> nd.nep])
    /\ nv' = [nv EXCEPT !.hbOut = TRUE]
    /\ UNCHANGED <<cp, nd, wk, toNode, h>>

\* The transient retry's timer fires (time.AfterFunc, handle.go:166-168): sendDurable of the copy it holds.
NRetry ==
    \E r \in nv.retry :
        /\ nv' = [nv EXCEPT !.retry = @ \ {r}]
        /\ toCP' = IF NewNode THEN SendDurable(toCP, r, nd.outbox) ELSE Send(toCP, r)
        /\ UNCHANGED <<cp, nd, wk, toNode, h>>

\* dispose (daemon.go:423-458) and adopt (460-471) -> Supervisor.Adopt (supervisor.go:472-498)
Adopt(n) ==
    IF nv.known THEN n
    ELSE [n EXCEPT !.known = TRUE, !.sup = "watch", !.adopted = TRUE, !.stopping = FALSE, !.endTried = FALSE,
                   !.started = IF NG("adoptStartQueued") THEN nd.startQ ELSE TRUE]

NDispose ==
    /\ nv.conn = "hello"
    /\ IF nv.disp = "release" THEN
              \* stop, runner.Release (kills the worker, supervisor.go:556-574), forget, Remove
              /\ wk' = Kill(wk)
              /\ nv' = [nv EXCEPT !.conn = "opening", !.sup = "none", !.known = FALSE]
              /\ nd' = [nd EXCEPT !.row = "none"]
              /\ UNCHANGED h
       ELSE IF nv.disp \in {"reattach", "retain"} /\ ~nv.known /\ wk.st = "none" THEN
              \* Adopt fails: nothing of the worker is left; connectOnce returns the error
              /\ nv' = [nv EXCEPT !.conn = "down"]
              /\ nd' = IF nv.disp = "reattach"
                       THEN [nd EXCEPT !.outbox = Append(@, Rep(h.nid, "reattach", nd.nep, ""))] ELSE nd
              /\ h' = IF nv.disp = "reattach" THEN [h EXCEPT !.nid = @ + 1] ELSE h
              /\ UNCHANGED wk
       ELSE IF nv.disp = "reattach" THEN        \* submit the reattach (no session yet: not sent), then adopt
              /\ nd' = [nd EXCEPT !.outbox = Append(@, Rep(h.nid, "reattach", nd.nep, ""))]
              /\ nv' = Adopt([nv EXCEPT !.conn = "opening"])
              /\ h' = [h EXCEPT !.nid = @ + 1]
              /\ UNCHANGED wk
       ELSE IF nv.disp = "retain" THEN
              /\ nv' = Adopt([nv EXCEPT !.conn = "opening"])
              /\ UNCHANGED <<nd, wk, h>>
       ELSE
              /\ nv' = [nv EXCEPT !.conn = "opening"]
              /\ UNCHANGED <<nd, wk, h>>
    /\ UNCHANGED <<cp, toCP, toNode>>

\* session -> openOut (daemon.go:514-520, 623-650): the outbox is replayed before any live send.
NOpen ==
    /\ nv.conn = "opening"
    /\ toCP' = Replay(nd.outbox, FALSE)
    /\ nv' = [nv EXCEPT !.conn = "open", !.hbOut = FALSE]
    /\ cp' = [cp EXCEPT !.stopSent = FALSE]
    /\ UNCHANGED <<nd, wk, toNode, h>>

-----------------------------------------------------------------------------
(* The Supervisor's journal reader (tail, supervisor.go:723-800).          *)

CanReadStart == nv.sup = "watch" /\ ~nv.started /\ ~nd.lineRead /\ wk.cliRan /\ nv.startPhase = ""

\* The CLI's first line -> Worker.Started (supervisor.go:193-215) -> daemon Worker.Started (handle.go:382-399):
\* db.Start records the process and queues the start in one transaction (statedb.go:130-145), then sendReport.
NStarted ==
    /\ CanReadStart /\ NG("atomicStart")
    /\ IF nd.row = "none"
       THEN nv' = [nv EXCEPT !.startFailed = TRUE] /\ nd' = [nd EXCEPT !.lineRead = TRUE]
            /\ UNCHANGED <<toCP, h>>
       ELSE LET r == Rep(h.nid, "started", nd.nep, "") IN
            /\ nd' = [nd EXCEPT !.nref = TRUE, !.startQ = TRUE, !.outbox = Append(@, r), !.lineRead = TRUE]
            /\ nv' = [nv EXCEPT !.started = TRUE]
            /\ toCP' = Send(toCP, r)
            /\ h' = [h EXCEPT !.nid = @ + 1]
    /\ UNCHANGED <<cp, wk, toNode>>

\* The same call when db.Start fails (a disk or SQLite error): startFailed (supervisor.go:217-220). A fault.
NStartFails ==
    /\ May("write") /\ CanReadStart /\ NewNode
    /\ nv' = [nv EXCEPT !.startFailed = TRUE]
    /\ nd' = [nd EXCEPT !.lineRead = TRUE]
    /\ h' = [h EXCEPT !.faults = @ + 1]
    /\ UNCHANGED <<cp, wk, toCP, toNode>>

\* Before #1444 (or with "atomicStart" broken): SetProcess first, the start report in a second write.
NStartRef ==
    /\ CanReadStart /\ ~NG("atomicStart") /\ nd.row # "none"
    /\ nd' = [nd EXCEPT !.nref = TRUE, !.startQ = NewNode]    \* the broken new code still sets start_queued
    /\ nv' = [nv EXCEPT !.started = TRUE, !.startPhase = "ref"]
    /\ UNCHANGED <<cp, wk, toCP, toNode, h>>

NStartReport ==
    /\ nv.startPhase = "ref" /\ nv.sup = "watch"
    /\ LET r == Rep(h.nid, "started", nd.nep, "") IN
       /\ nd' = [nd EXCEPT !.outbox = Append(@, r), !.lineRead = TRUE]
       /\ toCP' = Send(toCP, r)
    /\ nv' = [nv EXCEPT !.startPhase = ""]
    /\ h' = [h EXCEPT !.nid = @ + 1]
    /\ UNCHANGED <<cp, wk, toNode>>

\* ended's first part for an adopted worker not started (supervisor.go:906-909): report the start first.
NEndedStarts ==
    /\ nv.sup = "watch" /\ wk.st = "finished" /\ ~nv.stopping /\ nv.startPhase = ""
    /\ NG("endedStarts") /\ nv.adopted /\ ~nv.started /\ ~nv.endTried
    /\ (~wk.cliRan \/ nd.lineRead)
    /\ IF nd.row = "none"
       THEN nv' = [nv EXCEPT !.endTried = TRUE, !.startFailed = TRUE] /\ UNCHANGED <<nd, toCP, h>>
       ELSE LET r == Rep(h.nid, "started", nd.nep, "") IN
            /\ nd' = [nd EXCEPT !.nref = TRUE, !.startQ = TRUE, !.outbox = Append(@, r)]
            /\ nv' = [nv EXCEPT !.endTried = TRUE, !.started = TRUE]
            /\ toCP' = Send(toCP, r)
            /\ h' = [h EXCEPT !.nid = @ + 1]
    /\ UNCHANGED <<cp, wk, toNode>>

\* ended (supervisor.go:854-929) -> Finished/Exited/Stopped -> end (handle.go:433-450): db.End marks the
\* Dispatch ended and queues the final report in one transaction (statedb.go:148-160), then sendDurable.
FinalOf ==
    IF nv.stopping THEN [k |-> "stopped", c |-> ""]
    ELSE IF wk.st = "finished"
         THEN IF NewNode /\ ~nv.started /\ nv.adopted THEN [k |-> "finished", c |-> "start_failed"]
              ELSE [k |-> "finished", c |-> "none"]
         ELSE IF ~nv.started THEN [k |-> "finished", c |-> "start_failed"]
              ELSE [k |-> "exited", c |-> ""]

NEnded ==
    /\ nv.sup = "watch" /\ wk.st \in {"finished", "stopped"} /\ nv.startPhase = ""
    /\ (~wk.cliRan \/ nd.lineRead \/ nv.started)           \* the reader reads every line before the exit
    /\ ~(wk.st = "finished" /\ ~nv.stopping /\ NG("endedStarts") /\ nv.adopted /\ ~nv.started /\ ~nv.endTried)
    /\ nv' = [nv EXCEPT !.sup = "none"]
    /\ IF nd.row = "none"                                   \* End finds no Dispatch: nothing is queued
       THEN UNCHANGED <<nd, toCP, h>>
       ELSE LET r == Rep(h.nid, FinalOf.k, nd.nep, FinalOf.c)
                box == Append(nd.outbox, r) IN
            /\ nd' = [nd EXCEPT !.row = "ended", !.outbox = box]
            /\ toCP' = IF NewNode THEN SendDurable(toCP, r, box) ELSE Send(toCP, r)
            /\ h' = [h EXCEPT !.nid = @ + 1]
    /\ UNCHANGED <<cp, wk, toNode>>

-----------------------------------------------------------------------------
(* The worker's process.                                                   *)

WCli ==        \* the CLI prints its first line
    /\ wk.st = "launched"
    /\ wk' = [wk EXCEPT !.st = "cli", !.cliRan = TRUE]
    /\ UNCHANGED <<cp, nd, nv, toCP, toNode, h>>

WFinish ==     \* the worker calls finish (bridge.Finished) and exits: "the worker has reported finished"
    /\ wk.st = "cli"
    /\ wk' = [wk EXCEPT !.st = "finished"]
    /\ h' = [h EXCEPT !.done = TRUE]
    /\ UNCHANGED <<cp, nd, nv, toCP, toNode>>

WStops ==      \* the shim's interrupt or kill ends the worker
    /\ wk.sig /\ wk.st \in {"launched", "cli"}
    /\ wk' = [wk EXCEPT !.st = "stopped"]
    /\ UNCHANGED <<cp, nd, nv, toCP, toNode, h>>

-----------------------------------------------------------------------------
(* Faults.                                                                 *)

\* The connection drops, or the control plane restarts: what is in flight is gone (readLoop/writeLoop end).
Disconnect ==
    /\ May("disconnect") /\ nv.conn # "down"
    /\ nv' = [nv EXCEPT !.conn = "down", !.hbOut = FALSE]
    /\ toCP' = <<>> /\ toNode' = <<>>
    /\ h' = [h EXCEPT !.faults = @ + 1]
    /\ UNCHANGED <<cp, nd, wk>>

\* The daemon restarts (a crash or a self-update); the worker's shim runs on.
NodeRestart ==
    /\ May("restart")
    /\ nv' = [conn |-> "down", disp |-> "none", known |-> FALSE, sup |-> "none", started |-> FALSE,
              adopted |-> FALSE, stopping |-> FALSE, startFailed |-> FALSE, retry |-> {}, hbOut |-> FALSE,
              startPhase |-> "", endTried |-> FALSE]
    /\ nd' = IF NodeCode = "oldThenNew" THEN [nd EXCEPT !.ver = "new"] ELSE nd
    /\ toCP' = <<>> /\ toNode' = <<>>
    /\ h' = [h EXCEPT !.faults = @ + 1]
    /\ UNCHANGED <<cp, wk>>

-----------------------------------------------------------------------------
(* The rule.                                                               *)

Saved      == cp.outcome = "worker"                         \* the worker's result is recorded
RunsAgain  == cp.task = "retry"                             \* settled with its reason (cp.outcome) and retried
Canceled   == cp.task = "canceled"                          \* the owner's cancel (owner, 2026-11-30)
Kept       == Saved \/ RunsAgain \/ Canceled

\* The rule as a property: once the worker has reported finished, the result is saved, or the Task runs again
\* with its reason, or the owner's cancel ended it.
\* The system's own steps: each one that stays possible is taken (weak fairness).
SystemNext ==
    \/ CPReport \/ CPBeat \/ CPPushStop \/ Hello \/ LeaseRunsOut \/ ReapLease \/ ReapStop
    \/ NOffer \/ NAckGone \/ NAckTransient \/ NAckAccept \/ NAckFinal \/ NAckStarted \/ NAckBeat \/ NStopMsg
    \/ NRetry \/ NDispose \/ NOpen
    \/ NStarted \/ NStartRef \/ NStartReport \/ NEndedStarts \/ NEnded
    \/ WCli \/ WStops

\* What may or may not happen: the worker's progress, faults, the owner and the loop guard.
EnvNext ==
    \/ WFinish \/ CPTransient \/ LeaseLapses \/ Disconnect \/ NodeRestart \/ NStartFails
    \/ OwnerCancel \/ LoopStop

\* A lease heartbeat is sent all along; it is no progress, so it is apart. Done marks the ends where the rule
\* holds, so that /statechart reports as a deadlock only an end where it does not (pstack statechart SKILL.md).
Done == ~(h.done /\ ~Kept) /\ UNCHANGED vars
Next == SystemNext \/ EnvNext \/ NBeat \/ Done

Fairness ==
    /\ WF_vars(CPReport) /\ WF_vars(CPBeat) /\ WF_vars(CPPushStop) /\ WF_vars(Hello)
    /\ WF_vars(LeaseRunsOut) /\ WF_vars(ReapLease) /\ WF_vars(ReapStop)
    /\ WF_vars(NOffer) /\ WF_vars(NAckGone) /\ WF_vars(NAckTransient) /\ WF_vars(NAckAccept)
    /\ WF_vars(NAckFinal) /\ WF_vars(NAckStarted) /\ WF_vars(NAckBeat) /\ WF_vars(NStopMsg)
    /\ WF_vars(NRetry) /\ WF_vars(NDispose) /\ WF_vars(NOpen)
    /\ WF_vars(NStarted) /\ WF_vars(NStartRef) /\ WF_vars(NStartReport) /\ WF_vars(NEndedStarts)
    /\ WF_vars(NEnded) /\ WF_vars(WCli) /\ WF_vars(WStops)
    \* NBeat has no fairness: a beat changes nothing the rule depends on but the lease, which
    \* LeaseRunsOut and LeaseLapses already free; fairness on it would add a cycle to every state.

Spec == Init /\ [][Next]_vars /\ Fairness

ResultKept == h.done ~> Kept

\* The same rule as an invariant, for short paths: a finished worker's Dispatch is never left where the system
\* has nothing more to do (only an abandon by someone, a fault or the owner could move it).
NotStuck == (h.done /\ ~Kept) => ENABLED SystemNext

\* A stricter reading, reported apart: the reason given is true of a worker that finished.
TrueReason == (h.done /\ RunsAgain) => cp.outcome \notin {"not_started", "start_failed"}

TypeOK ==
    /\ cp.st \in {"queued", "starting", "running", "stopping", "unknown", "stop_unknown",
                  "succeeded", "failed", "canceled", "expired"}
    /\ cp.task \in {"running", "blocked", "succeeded", "retry", "canceled"}
    /\ nd.row \in {"none", "offered", "accepted", "ended"}
    /\ nv.conn \in {"down", "hello", "opening", "open"}
    /\ wk.st \in {"none", "launched", "cli", "finished", "stopped"}

\* A bound for the guard runs only (Guards.cfg): it leaves out finding 2 of README.md, a final report queued while a
\* reattach waits for its answer (from the hello that said reattach to the reattach's answer), so that the guards it
\* does not rest on can be broken one at a time.
ReattachWindow == (nv.conn = "hello" /\ nv.disp = "reattach") \/ \E r \in Range(nd.outbox) : r.k = "reattach"
NoEndWhileReattaching == ~(nd.row # "ended" /\ nd'.row = "ended" /\ ReattachWindow)

\* A bound for the run of the guard "endedStarts" (Guards-write.cfg): the start's write fails only for an adopted
\* worker, which leaves out finding 4 of README.md (a worker the node launched itself).
WriteFailsOnlyAdopted == ~(nv'.startFailed /\ ~nv.startFailed /\ ~nv.adopted)

\* Bounds of the search.
Bounds == /\ Len(toCP) <= 4 /\ Len(toNode) <= 4 /\ h.nid <= 9
=============================================================================
