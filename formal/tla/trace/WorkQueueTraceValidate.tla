----------------------- MODULE WorkQueueTraceValidate -----------------------
(*
 * Trace validation specification checking real Go `workspace.WorkQueue` NDJSON
 * traces emitted by formal/tla/trace_conformance_test.go against our TLA+ model.
 *)
EXTENDS Integers, Sequences, FiniteSets, Json, IOUtils, ToolkitCommon

Trace == ndJsonDeserialize(IOEnv.TRACE_PATH)

Current == 0
Related == 1
Background == 2
Priorities == {Current, Related, Background}
Turns == <<Current, Current, Current, Current, Current, Current, Current, Current,
           Related, Related, Related, Related, Background>>

VARIABLES
    pc,
    readyCap,
    outCap,
    cursor,
    nextRun,
    readyCount,
    waitingCount,
    ready,
    overflow,
    entries,
    mismatch

vars == <<pc, readyCap, outCap, cursor, nextRun, readyCount, waitingCount,
          ready, overflow, entries, mismatch>>

RECURSIVE FindNextPrio(_, _, _, _)
FindNextPrio(cur, tried, rdy, ovf) ==
    IF tried = 13 THEN [ok |-> FALSE, prio |-> Current, nextCur |-> cur]
    ELSE LET p == Turns[cur + 1]
             nc == (cur + 1) % 13
         IN IF Len(rdy[p]) > 0 \/ Len(ovf[p]) > 0
            THEN [ok |-> TRUE, prio |-> p, nextCur |-> nc]
            ELSE FindNextPrio(nc, tried + 1, rdy, ovf)

Detach(u, rdy, ovf, rc, ent) ==
    LET e == ent[u]
        p == e.prio
    IN IF e.ready THEN
           [rdy |-> [rdy EXCEPT ![p] = SeqRemoveFirst(rdy[p], u)],
            ovf |-> ovf, rc |-> rc - 1,
            ent |-> [ent EXCEPT ![u] = [e EXCEPT !.inLane = FALSE]]]
       ELSE
           [rdy |-> rdy,
            ovf |-> [ovf EXCEPT ![p] = SeqRemoveFirst(ovf[p], u)],
            rc |-> rc,
            ent |-> [ent EXCEPT ![u] = [e EXCEPT !.inLane = FALSE]]]

Place(u, isReady, front, rdy, ovf, rc, ent) ==
    LET e == ent[u]
        p == e.prio
        ins(seq) == IF front THEN SeqPrepend(u, seq) ELSE Append(seq, u)
    IN IF isReady THEN
           [rdy |-> [rdy EXCEPT ![p] = ins(rdy[p])], ovf |-> ovf, rc |-> rc + 1,
            ent |-> [ent EXCEPT ![u] = [e EXCEPT !.ready = TRUE, !.inLane = TRUE]]]
       ELSE
           [rdy |-> rdy, ovf |-> [ovf EXCEPT ![p] = ins(ovf[p])], rc |-> rc,
            ent |-> [ent EXCEPT ![u] = [e EXCEPT !.ready = FALSE, !.inLane = TRUE]]]

RECURSIVE RefillPrio(_, _, _, _, _, _)
RefillPrio(p, rCap, rdy, ovf, rc, ent) ==
    IF Len(ovf[p]) = 0 THEN [rdy |-> rdy, ovf |-> ovf, rc |-> rc, ent |-> ent]
    ELSE IF rc = rCap THEN
        LET lowerCands == {l \in Priorities : l > p /\ Len(rdy[l]) > 0}
        IN IF lowerCands = {} THEN [rdy |-> rdy, ovf |-> ovf, rc |-> rc, ent |-> ent]
           ELSE LET low == IF Background \in lowerCands THEN Background ELSE Related
                    victim == rdy[low][Len(rdy[low])]
                    s1 == Detach(victim, rdy, ovf, rc, ent)
                    s2 == Place(victim, FALSE, TRUE, s1.rdy, s1.ovf, s1.rc, s1.ent)
                    head == Head(s2.ovf[p])
                    s3 == Detach(head, s2.rdy, s2.ovf, s2.rc, s2.ent)
                    s4 == Place(head, TRUE, FALSE, s3.rdy, s3.ovf, s3.rc, s3.ent)
                IN RefillPrio(p, rCap, s4.rdy, s4.ovf, s4.rc, s4.ent)
    ELSE
        LET head == Head(ovf[p])
            s1 == Detach(head, rdy, ovf, rc, ent)
            s2 == Place(head, TRUE, FALSE, s1.rdy, s1.ovf, s1.rc, s1.ent)
        IN RefillPrio(p, rCap, s2.rdy, s2.ovf, s2.rc, s2.ent)

Refill(rCap, rdy, ovf, rc, ent) ==
    LET r0 == RefillPrio(Current, rCap, rdy, ovf, rc, ent)
        r1 == RefillPrio(Related, rCap, r0.rdy, r0.ovf, r0.rc, r0.ent)
    IN RefillPrio(Background, rCap, r1.rdy, r1.ovf, r1.rc, r1.ent)

Init ==
    /\ pc = 1
    /\ readyCap = Trace[1].readyCap
    /\ outCap = Trace[1].outCap
    /\ cursor = 0
    /\ nextRun = 0
    /\ readyCount = 0
    /\ waitingCount = 0
    /\ ready = [p \in Priorities |-> <<>>]
    /\ overflow = [p \in Priorities |-> <<>>]
    /\ entries = [u \in {} |-> [prio |-> 0, waiting |-> FALSE, ready |-> FALSE, inLane |-> FALSE, retired |-> FALSE, run |-> 0]]
    /\ mismatch = FALSE

Step ==
    /\ pc <= Len(Trace)
    /\ LET ev == Trace[pc]
           op == ev.op
       IN IF op = "init" THEN
              /\ pc' = pc + 1
              /\ UNCHANGED <<readyCap, outCap, cursor, nextRun, readyCount, waitingCount, ready, overflow, entries, mismatch>>
          ELSE IF op = "put" THEN
              LET u == ev.uri
                  p == ev.prio
              IN IF u \notin DOMAIN entries /\ Cardinality(DOMAIN entries) = outCap THEN
                     /\ mismatch' = (mismatch \/ ev.ok \/ ev.len # readyCount \/ ev.backlog # (waitingCount - readyCount))
                     /\ pc' = pc + 1
                     /\ UNCHANGED <<readyCap, outCap, cursor, nextRun, readyCount, waitingCount, ready, overflow, entries>>
                 ELSE
                     LET baseEnt == IF u \in DOMAIN entries THEN entries
                                    ELSE MapPut(entries, u, [prio |-> p, waiting |-> FALSE, ready |-> FALSE, inLane |-> FALSE, retired |-> FALSE, run |-> 0])
                         e == baseEnt[u]
                     IN IF e.waiting /\ p >= e.prio THEN
                            /\ mismatch' = (mismatch \/ ~ev.ok \/ ev.len # readyCount \/ ev.backlog # (waitingCount - readyCount))
                            /\ pc' = pc + 1
                            /\ UNCHANGED <<readyCap, outCap, cursor, nextRun, readyCount, waitingCount, ready, overflow, entries>>
                        ELSE
                            LET s1 == IF e.inLane THEN Detach(u, ready, overflow, readyCount, baseEnt)
                                      ELSE [rdy |-> ready, ovf |-> overflow, rc |-> readyCount, ent |-> baseEnt]
                                e1 == s1.ent[u]
                                newWait == IF ~e1.waiting THEN waitingCount + 1 ELSE waitingCount
                                ent2 == MapPut(s1.ent, u, [e1 EXCEPT !.waiting = TRUE, !.prio = p])
                                s2 == IF e1.run = 0 THEN Place(u, FALSE, FALSE, s1.rdy, s1.ovf, s1.rc, ent2)
                                      ELSE [rdy |-> s1.rdy, ovf |-> s1.ovf, rc |-> s1.rc, ent |-> ent2]
                                s3 == Refill(readyCap, s2.rdy, s2.ovf, s2.rc, s2.ent)
                                okMatch == ev.ok /\ ev.len = s3.rc /\ ev.backlog = (newWait - s3.rc)
                            IN /\ ready' = s3.rdy
                               /\ overflow' = s3.ovf
                               /\ readyCount' = s3.rc
                               /\ waitingCount' = newWait
                               /\ entries' = s3.ent
                               /\ mismatch' = (mismatch \/ ~okMatch)
                               /\ pc' = pc + 1
                               /\ UNCHANGED <<readyCap, outCap, cursor, nextRun>>
          ELSE IF op = "pop" THEN
              LET sel == FindNextPrio(cursor, 0, ready, overflow)
              IN IF ~sel.ok THEN
                     /\ mismatch' = (mismatch \/ ev.ok \/ ev.len # readyCount \/ ev.backlog # (waitingCount - readyCount))
                     /\ pc' = pc + 1
                     /\ UNCHANGED <<readyCap, outCap, cursor, nextRun, readyCount, waitingCount, ready, overflow, entries>>
                 ELSE
                     LET p == sel.prio
                         u == IF Len(ready[p]) > 0 THEN Head(ready[p]) ELSE Head(overflow[p])
                         s1 == Detach(u, ready, overflow, readyCount, entries)
                         nRun == nextRun + 1
                         ent2 == MapPut(s1.ent, u, [s1.ent[u] EXCEPT !.waiting = FALSE, !.run = nRun, !.retired = FALSE])
                         s2 == Refill(readyCap, s1.rdy, s1.ovf, s1.rc, ent2)
                         newWait == waitingCount - 1
                         okMatch ==
                             /\ ev.ok
                             /\ ev.uri = u
                             /\ ev.prio = p
                             /\ ev.len = s2.rc
                             /\ ev.backlog = (newWait - s2.rc)
                     IN /\ cursor' = sel.nextCur
                        /\ nextRun' = nRun
                        /\ ready' = s2.rdy
                        /\ overflow' = s2.ovf
                        /\ readyCount' = s2.rc
                        /\ waitingCount' = newWait
                        /\ entries' = s2.ent
                        /\ mismatch' = (mismatch \/ ~okMatch)
                        /\ pc' = pc + 1
                        /\ UNCHANGED <<readyCap, outCap>>
          ELSE IF op = "complete" THEN
              LET u == ev.uri
                  valid == u \in DOMAIN entries /\ ev.run # 0 /\ entries[u].run = ev.run
              IN IF ~valid THEN
                     /\ mismatch' = (mismatch \/ ev.ok \/ ev.len # readyCount \/ ev.backlog # (waitingCount - readyCount))
                     /\ pc' = pc + 1
                     /\ UNCHANGED <<readyCap, outCap, cursor, nextRun, readyCount, waitingCount, ready, overflow, entries>>
                 ELSE
                     LET e == entries[u]
                         accepted == ~e.retired
                         ent1 == MapPut(entries, u, [e EXCEPT !.run = 0, !.retired = FALSE])
                         s1 == IF e.waiting THEN Place(u, FALSE, FALSE, ready, overflow, readyCount, ent1)
                               ELSE [rdy |-> ready, ovf |-> overflow, rc |-> readyCount, ent |-> MapDel(ent1, u)]
                         s2 == Refill(readyCap, s1.rdy, s1.ovf, s1.rc, s1.ent)
                         okMatch == (ev.ok = accepted) /\ ev.len = s2.rc /\ ev.backlog = (waitingCount - s2.rc)
                     IN /\ ready' = s2.rdy
                        /\ overflow' = s2.ovf
                        /\ readyCount' = s2.rc
                        /\ entries' = s2.ent
                        /\ mismatch' = (mismatch \/ ~okMatch)
                        /\ pc' = pc + 1
                        /\ UNCHANGED <<readyCap, outCap, cursor, nextRun, waitingCount>>
          ELSE IF op = "remove" THEN
              LET u == ev.uri
              IN IF u \notin DOMAIN entries THEN
                     /\ mismatch' = (mismatch \/ ev.len # readyCount \/ ev.backlog # (waitingCount - readyCount))
                     /\ pc' = pc + 1
                     /\ UNCHANGED <<readyCap, outCap, cursor, nextRun, readyCount, waitingCount, ready, overflow, entries>>
                 ELSE
                     LET e == entries[u]
                         s1 == IF e.inLane THEN Detach(u, ready, overflow, readyCount, entries)
                               ELSE [rdy |-> ready, ovf |-> overflow, rc |-> readyCount, ent |-> entries]
                         newWait == IF e.waiting THEN waitingCount - 1 ELSE waitingCount
                         ent2 == IF e.run # 0
                                 THEN MapPut(s1.ent, u, [s1.ent[u] EXCEPT !.waiting = FALSE, !.retired = TRUE])
                                 ELSE MapDel(s1.ent, u)
                         s2 == Refill(readyCap, s1.rdy, s1.ovf, s1.rc, ent2)
                         okMatch == ev.len = s2.rc /\ ev.backlog = (newWait - s2.rc)
                     IN /\ ready' = s2.rdy
                        /\ overflow' = s2.ovf
                        /\ readyCount' = s2.rc
                        /\ waitingCount' = newWait
                        /\ entries' = s2.ent
                        /\ mismatch' = (mismatch \/ ~okMatch)
                        /\ pc' = pc + 1
                        /\ UNCHANGED <<readyCap, outCap, cursor, nextRun>>
          ELSE
              /\ mismatch' = TRUE
              /\ pc' = pc + 1
              /\ UNCHANGED <<readyCap, outCap, cursor, nextRun, readyCount, waitingCount, ready, overflow, entries>>

Done == pc > Len(Trace) /\ UNCHANGED vars
Next == Step \/ Done
Spec == Init /\ [][Next]_vars

TraceConformsInv == ~mismatch

=============================================================================
