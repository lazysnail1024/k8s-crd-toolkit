----------------------- MODULE WorkQueueTraceValidate -----------------------
(*
 * Trace validation specification checking real Go `workspace.WorkQueue` NDJSON
 * traces emitted by formal/tla/trace_conformance_test.go directly against the
 * authoritative Stratum 1 behavioral spec `WorkspaceQueues` via INSTANCE.
 *
 * Enforces exact parity on EVERY step:
 *   - Exact Put admission / ErrLimit / coalescing / priority promotion.
 *   - Exact 8:4:1 weighted round-robin Pop URI, Priority, and run serial.
 *   - Exact Complete ownership, stale rejection, and retired reservation handling.
 *   - Exact ready Len, Backlog, and WorkspaceQueues!WorkQueueStructInv at every state.
 *)
EXTENDS Integers, Sequences, FiniteSets, Json, IOUtils, ToolkitCommon

Trace == ndJsonDeserialize(IOEnv.TRACE_PATH)
InitEv == Trace[1]
InitURIs == Range(InitEv.uris)

VARIABLES
    pc,
    cursor,
    nextRun,
    readyCount,
    waitingCount,
    ready,
    overflow,
    entries,
    wakeFull,
    wState,
    wTicket,
    consecNonBg,
    mismatch

vars == <<pc, cursor, nextRun, readyCount, waitingCount, ready, overflow,
          entries, wakeFull, wState, wTicket, consecNonBg, mismatch>>

WQ == INSTANCE WorkspaceQueues WITH
    URIs         <- InitURIs,
    Workers      <- {"w1"},
    ReadyCap     <- InitEv.readyCap,
    OutCap       <- InitEv.outCap,
    MaxRuns      <- InitEv.maxRuns,
    cursor       <- cursor,
    nextRun      <- nextRun,
    readyCount   <- readyCount,
    waitingCount <- waitingCount,
    ready        <- ready,
    overflow     <- overflow,
    entries      <- entries,
    wakeFull     <- wakeFull,
    wState       <- wState,
    wTicket      <- wTicket,
    consecNonBg  <- consecNonBg

Init ==
    /\ pc = 1
    /\ WQ!Init
    /\ mismatch = FALSE

Step ==
    /\ pc <= Len(Trace)
    /\ LET ev == Trace[pc]
           op == ev.op
       IN IF op = "init" THEN
              /\ pc' = pc + 1
              /\ UNCHANGED <<cursor, nextRun, readyCount, waitingCount, ready, overflow,
                             entries, wakeFull, wState, wTicket, consecNonBg, mismatch>>
          ELSE IF op = "put" THEN
              LET res == WQ!EvalPut(ev.uri, ev.prio)
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ (~res.ok => ev.errKind = res.errKind)
                      /\ ev.len = res.readyCount
                      /\ ev.backlog = (res.waitingCount - res.readyCount)
              IN /\ ready' = res.ready
                 /\ overflow' = res.overflow
                 /\ readyCount' = res.readyCount
                 /\ waitingCount' = res.waitingCount
                 /\ entries' = res.entries
                 /\ wakeFull' = res.wakeFull
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED <<cursor, nextRun, wState, wTicket, consecNonBg>>
          ELSE IF op = "pop" THEN
              LET res == WQ!EvalPop(nextRun + 1)
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ (res.ok => (ev.uri = res.uri /\ ev.prio = res.prio /\ ev.run = res.run))
                      /\ ev.len = res.readyCount
                      /\ ev.backlog = (res.waitingCount - res.readyCount)
              IN /\ cursor' = res.cursor
                 /\ nextRun' = IF res.ok THEN res.run ELSE nextRun
                 /\ ready' = res.ready
                 /\ overflow' = res.overflow
                 /\ readyCount' = res.readyCount
                 /\ waitingCount' = res.waitingCount
                 /\ entries' = res.entries
                 /\ wakeFull' = res.wakeFull
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED <<wState, wTicket, consecNonBg>>
          ELSE IF op = "complete" THEN
              LET res == WQ!EvalComplete(ev.ticketOwner = "SELF", ev.uri, ev.run)
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ ev.len = res.readyCount
                      /\ ev.backlog = (waitingCount - res.readyCount)
              IN /\ ready' = res.ready
                 /\ overflow' = res.overflow
                 /\ readyCount' = res.readyCount
                 /\ entries' = res.entries
                 /\ wakeFull' = res.wakeFull
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED <<cursor, nextRun, waitingCount, wState, wTicket, consecNonBg>>
          ELSE IF op = "remove" THEN
              LET res == WQ!EvalRemove(ev.uri)
                  okMatch ==
                      /\ ev.ok
                      /\ ev.len = res.readyCount
                      /\ ev.backlog = (res.waitingCount - res.readyCount)
              IN /\ ready' = res.ready
                 /\ overflow' = res.overflow
                 /\ readyCount' = res.readyCount
                 /\ waitingCount' = res.waitingCount
                 /\ entries' = res.entries
                 /\ wakeFull' = res.wakeFull
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED <<cursor, nextRun, wState, wTicket, consecNonBg>>
          ELSE
              /\ mismatch' = TRUE
              /\ pc' = pc + 1
              /\ UNCHANGED <<cursor, nextRun, readyCount, waitingCount, ready, overflow,
                             entries, wakeFull, wState, wTicket, consecNonBg>>

Done == pc > Len(Trace) /\ UNCHANGED vars
Next == Step \/ Done
Spec == Init /\ [][Next]_vars

TraceConformsInv == ~mismatch

ModelInvariantsInv == WQ!WorkQueueStructInv

=============================================================================
