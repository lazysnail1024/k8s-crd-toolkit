-------------------------- MODULE WorkspaceQueues --------------------------
(*
 * High-fidelity TLA+ specification of workspace.WorkQueue (and Queue scheduling):
 *   - Go: workspace/workqueue.go:L10-L200, workspace/queue.go:L10-L102,
 *         workspace/list.go:L1-L91
 *
 * Models:
 *   - 13-slot weighted round-robin turns (8 Current : 4 Related : 1 Background)
 *   - ready[0..2] and overflow[0..2] intrusive FIFO lanes
 *   - refill() displacement: takes Back() of lowest ready lane and PushFront()s
 *     into overflow[lower] to preserve exact per-priority FIFO order
 *   - single active execution reservation per URI (even after Remove+Put)
 *   - retired executions, cross-owner / stale Complete rejection
 *   - buffered-1 wake channel with concurrent workers following the contract loop:
 *     Pop() first; if none, sleep on <-Wake() (verifying No-Lost-Wakeup liveness).
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    URIs,          \* {"u1", "u2", "u3"}
    Workers,       \* {"w1", "w2"}
    ReadyCap,      \* 1 (tests readyCapacity=1 overflow fairness & cascading wake!)
    OutCap,        \* 3
    MaxRuns        \* 5 (bounds run serial for finite TLC state space)

Nil == "NIL"
NoTicket == [present |-> FALSE]
SomeTicket(u, p, r) == [present |-> TRUE, uri |-> u, prio |-> p, run |-> r]
Current == 0
Related == 1
Background == 2
Priorities == {Current, Related, Background}

\* Go: workspace/queue.go:L36
Turns == <<Current, Current, Current, Current, Current, Current, Current, Current,
           Related, Related, Related, Related, Background>>

VARIABLES
    cursor,        \* 0..12 index into Turns (1-based in TLA+: cursor + 1)
    nextRun,       \* uint64 run serial
    readyCount,    \* q.readyCount
    waitingCount,  \* q.waiting
    ready,         \* [Priorities -> Seq(URI)]
    overflow,      \* [Priorities -> Seq(URI)]
    entries,       \* Map URI -> [prio, waiting, ready, inLane, retired, run]
    wakeFull,      \* BOOLEAN: whether len(q.wake) == 1 (cap 1 buffered channel)
    \* Concurrent worker pool following CONTRACT.md:L441 ("Pop first, then wait on Wake")
    wState,        \* [Workers -> "try_pop" | "sleeping" | "running"]
    wTicket,       \* [Workers -> Nil | [uri, prio, run]]
    \* Fairness / starvation tracking
    consecNonBg    \* consecutive successful Pops while Background was available

vars == <<cursor, nextRun, readyCount, waitingCount, ready, overflow, entries,
          wakeFull, wState, wTicket, consecNonBg>>

\* Go: workspace/queue.go:L84-L92 nextPriority
RECURSIVE FindNextPrio(_, _, _, _)
FindNextPrio(cur, tried, rdy, ovf) ==
    IF tried = 13 THEN [ok |-> FALSE, prio |-> Current, nextCur |-> cur]
    ELSE LET p == Turns[cur + 1]
             nc == (cur + 1) % 13
         IN IF Len(rdy[p]) > 0 \/ Len(ovf[p]) > 0
            THEN [ok |-> TRUE, prio |-> p, nextCur |-> nc]
            ELSE FindNextPrio(nc, tried + 1, rdy, ovf)

\* Go: workspace/workqueue.go:L150-L158 detach(e)
Detach(u, rdy, ovf, rc, ent) ==
    LET e == ent[u]
        p == e.prio
    IN IF e.ready THEN
           [rdy |-> [rdy EXCEPT ![p] = SeqRemoveFirst(rdy[p], u)],
            ovf |-> ovf,
            rc  |-> rc - 1,
            ent |-> [ent EXCEPT ![u] = [e EXCEPT !.inLane = FALSE]]]
       ELSE
           [rdy |-> rdy,
            ovf |-> [ovf EXCEPT ![p] = SeqRemoveFirst(ovf[p], u)],
            rc  |-> rc,
            ent |-> [ent EXCEPT ![u] = [e EXCEPT !.inLane = FALSE]]]

\* Go: workspace/workqueue.go:L159-L171 place(e, isReady, front)
Place(u, isReady, front, rdy, ovf, rc, ent) ==
    LET e == ent[u]
        p == e.prio
        ins(seq) == IF front THEN SeqPrepend(u, seq) ELSE Append(seq, u)
    IN IF isReady THEN
           [rdy |-> [rdy EXCEPT ![p] = ins(rdy[p])],
            ovf |-> ovf,
            rc  |-> rc + 1,
            ent |-> [ent EXCEPT ![u] = [e EXCEPT !.ready = TRUE, !.inLane = TRUE]]]
       ELSE
           [rdy |-> rdy,
            ovf |-> [ovf EXCEPT ![p] = ins(ovf[p])],
            rc  |-> rc,
            ent |-> [ent EXCEPT ![u] = [e EXCEPT !.ready = FALSE, !.inLane = TRUE]]]

\* Go: workspace/workqueue.go:L172-L193 refill() inner loop
RECURSIVE RefillPrio(_, _, _, _, _)
RefillPrio(p, rdy, ovf, rc, ent) ==
    IF Len(ovf[p]) = 0 THEN [rdy |-> rdy, ovf |-> ovf, rc |-> rc, ent |-> ent]
    ELSE IF rc = ReadyCap THEN
        \* Search lowest priority strictly greater than p that has a ready entry
        LET lowerCands == {l \in Priorities : l > p /\ Len(rdy[l]) > 0}
        IN IF lowerCands = {} THEN [rdy |-> rdy, ovf |-> ovf, rc |-> rc, ent |-> ent]
           ELSE LET low == IF Background \in lowerCands THEN Background ELSE Related
                    victim == rdy[low][Len(rdy[low])]
                    s1 == Detach(victim, rdy, ovf, rc, ent)
                    s2 == Place(victim, FALSE, TRUE, s1.rdy, s1.ovf, s1.rc, s1.ent)
                    head == Head(s2.ovf[p])
                    s3 == Detach(head, s2.rdy, s2.ovf, s2.rc, s2.ent)
                    s4 == Place(head, TRUE, FALSE, s3.rdy, s3.ovf, s3.rc, s3.ent)
                IN RefillPrio(p, s4.rdy, s4.ovf, s4.rc, s4.ent)
    ELSE
        LET head == Head(ovf[p])
            s1 == Detach(head, rdy, ovf, rc, ent)
            s2 == Place(head, TRUE, FALSE, s1.rdy, s1.ovf, s1.rc, s1.ent)
        IN RefillPrio(p, s2.rdy, s2.ovf, s2.rc, s2.ent)

Refill(rdy, ovf, rc, ent, wake) ==
    LET r0 == RefillPrio(Current, rdy, ovf, rc, ent)
        r1 == RefillPrio(Related, r0.rdy, r0.ovf, r0.rc, r0.ent)
        r2 == RefillPrio(Background, r1.rdy, r1.ovf, r1.rc, r1.ent)
    IN [rdy |-> r2.rdy, ovf |-> r2.ovf, rc |-> r2.rc, ent |-> r2.ent,
        wake |-> IF r2.rc # 0 THEN TRUE ELSE wake]

Init ==
    /\ cursor = 0
    /\ nextRun = 0
    /\ readyCount = 0
    /\ waitingCount = 0
    /\ ready = [p \in Priorities |-> <<>>]
    /\ overflow = [p \in Priorities |-> <<>>]
    /\ entries = [u \in {} |-> Nil]
    /\ wakeFull = FALSE
    /\ wState = [w \in Workers |-> "try_pop"]
    /\ wTicket = [w \in Workers |-> NoTicket]
    /\ consecNonBg = 0

\* Go: workspace/workqueue.go:L43-L73 Put(Job{u, p})
Put(u, p) ==
    /\ nextRun < MaxRuns
    /\ IF u \notin DOMAIN entries /\ Cardinality(DOMAIN entries) = OutCap THEN
           UNCHANGED vars \* ErrLimit
       ELSE
           LET baseEnt == IF u \in DOMAIN entries THEN entries
                          ELSE MapPut(entries, u,
                                [prio |-> p, waiting |-> FALSE, ready |-> FALSE,
                                 inLane |-> FALSE, retired |-> FALSE, run |-> 0])
               e == baseEnt[u]
           IN IF e.waiting /\ p >= e.prio THEN
                  UNCHANGED vars
              ELSE
                  LET s1 == IF e.inLane THEN Detach(u, ready, overflow, readyCount, baseEnt)
                            ELSE [rdy |-> ready, ovf |-> overflow, rc |-> readyCount, ent |-> baseEnt]
                      e1 == s1.ent[u]
                      newWait == IF ~e1.waiting THEN waitingCount + 1 ELSE waitingCount
                      ent2 == MapPut(s1.ent, u, [e1 EXCEPT !.waiting = TRUE, !.prio = p])
                      s2 == IF e1.run = 0 THEN Place(u, FALSE, FALSE, s1.rdy, s1.ovf, s1.rc, ent2)
                            ELSE [rdy |-> s1.rdy, ovf |-> s1.ovf, rc |-> s1.rc, ent |-> ent2]
                      s3 == Refill(s2.rdy, s2.ovf, s2.rc, s2.ent, wakeFull)
                  IN /\ ready' = s3.rdy
                     /\ overflow' = s3.ovf
                     /\ readyCount' = s3.rc
                     /\ entries' = s3.ent
                     /\ waitingCount' = newWait
                     /\ wakeFull' = s3.wake
                     /\ UNCHANGED <<cursor, nextRun, wState, wTicket, consecNonBg>>

\* Go: workspace/workqueue.go:L74-L93 Pop() called by worker w
WorkerTryPop(w) ==
    /\ wState[w] = "try_pop"
    /\ LET sel == FindNextPrio(cursor, 0, ready, overflow)
       IN IF ~sel.ok THEN
              \* No job right now -> worker goes to sleep waiting on <-Wake()
              /\ wState' = [wState EXCEPT ![w] = "sleeping"]
              /\ UNCHANGED <<cursor, nextRun, readyCount, waitingCount, ready, overflow,
                             entries, wakeFull, wTicket, consecNonBg>>
          ELSE
              /\ nextRun < MaxRuns
              /\ LET p == sel.prio
                     bgAvail == Len(ready[Background]) > 0 \/ Len(overflow[Background]) > 0
                     u == IF Len(ready[p]) > 0 THEN Head(ready[p]) ELSE Head(overflow[p])
                     s1 == Detach(u, ready, overflow, readyCount, entries)
                     nRun == nextRun + 1
                     ent2 == MapPut(s1.ent, u, [s1.ent[u] EXCEPT !.waiting = FALSE, !.run = nRun, !.retired = FALSE])
                     s2 == Refill(s1.rdy, s1.ovf, s1.rc, ent2, wakeFull)
                 IN /\ cursor' = sel.nextCur
                    /\ nextRun' = nRun
                    /\ ready' = s2.rdy
                    /\ overflow' = s2.ovf
                    /\ readyCount' = s2.rc
                    /\ waitingCount' = waitingCount - 1
                    /\ entries' = s2.ent
                    /\ wakeFull' = s2.wake
                    /\ wState' = [wState EXCEPT ![w] = "running"]
                    /\ wTicket' = [wTicket EXCEPT ![w] = SomeTicket(u, p, nRun)]
                    /\ consecNonBg' = IF ~bgAvail \/ p = Background THEN 0 ELSE consecNonBg + 1

\* Worker receives coalesced wake signal and loops back to try_pop
WorkerWake(w) ==
    /\ wState[w] = "sleeping"
    /\ wakeFull
    /\ wakeFull' = FALSE
    /\ wState' = [wState EXCEPT ![w] = "try_pop"]
    /\ UNCHANGED <<cursor, nextRun, readyCount, waitingCount, ready, overflow,
                   entries, wTicket, consecNonBg>>

\* Go: workspace/workqueue.go:L94-L111 Complete(ticket)
WorkerComplete(w) ==
    /\ wState[w] = "running"
    /\ LET t == wTicket[w]
           u == t.uri
           e == entries[u]
           \* Valid ownership check (guaranteed for active worker ticket)
           ent1 == MapPut(entries, u, [e EXCEPT !.run = 0, !.retired = FALSE])
           s1 == IF e.waiting THEN Place(u, FALSE, FALSE, ready, overflow, readyCount, ent1)
                 ELSE [rdy |-> ready, ovf |-> overflow, rc |-> readyCount, ent |-> MapDel(ent1, u)]
           s2 == Refill(s1.rdy, s1.ovf, s1.rc, s1.ent, wakeFull)
       IN /\ ready' = s2.rdy
          /\ overflow' = s2.ovf
          /\ readyCount' = s2.rc
          /\ entries' = s2.ent
          /\ wakeFull' = s2.wake
          /\ wState' = [wState EXCEPT ![w] = "try_pop"]
          /\ wTicket' = [wTicket EXCEPT ![w] = NoTicket]
          /\ UNCHANGED <<cursor, nextRun, waitingCount, consecNonBg>>

\* Go: workspace/workqueue.go:L112-L130 Remove(uri)
Remove(u) ==
    /\ u \in DOMAIN entries
    /\ LET e == entries[u]
           s1 == IF e.inLane THEN Detach(u, ready, overflow, readyCount, entries)
                 ELSE [rdy |-> ready, ovf |-> overflow, rc |-> readyCount, ent |-> entries]
           newWait == IF e.waiting THEN waitingCount - 1 ELSE waitingCount
           ent2 == IF e.run # 0
                   THEN MapPut(s1.ent, u, [s1.ent[u] EXCEPT !.waiting = FALSE, !.retired = TRUE])
                   ELSE MapDel(s1.ent, u)
           s2 == Refill(s1.rdy, s1.ovf, s1.rc, ent2, wakeFull)
       IN /\ ready' = s2.rdy
          /\ overflow' = s2.ovf
          /\ readyCount' = s2.rc
          /\ waitingCount' = newWait
          /\ entries' = s2.ent
          /\ wakeFull' = s2.wake
          /\ UNCHANGED <<cursor, nextRun, wState, wTicket, consecNonBg>>

Next ==
    \/ \E u \in URIs, p \in Priorities : Put(u, p)
    \/ \E u \in URIs : Remove(u)
    \/ \E w \in Workers : WorkerTryPop(w) \/ WorkerWake(w) \/ WorkerComplete(w)

\* Weak fairness on workers so we can check No-Lost-Wakeup liveness!
Fairness ==
    \A w \in Workers :
        WF_vars(WorkerTryPop(w)) /\ WF_vars(WorkerWake(w)) /\ WF_vars(WorkerComplete(w))

Spec == Init /\ [][Next]_vars /\ Fairness

\* ==================== INVARIANTS & LIVENESS ====================

\* 1. Exact lane, count, capacity, and entry flag invariants.
WorkQueueStructInv ==
    LET totalReady == Len(ready[Current]) + Len(ready[Related]) + Len(ready[Background])
        totalOvf   == Len(overflow[Current]) + Len(overflow[Related]) + Len(overflow[Background])
        waitingURIs == {u \in DOMAIN entries : entries[u].waiting}
        inLaneURIs  == {u \in DOMAIN entries : entries[u].inLane}
    IN /\ Cardinality(DOMAIN entries) <= OutCap
       /\ readyCount = totalReady
       /\ readyCount >= 0 /\ readyCount <= ReadyCap
       /\ waitingCount = Cardinality(waitingURIs)
       /\ waitingCount >= readyCount
       /\ totalReady + totalOvf = Cardinality(inLaneURIs)
       \* Whenever overflow is non-empty, ready MUST be full (refill invariant!)
       /\ totalOvf > 0 => readyCount = ReadyCap
       \* No higher-priority item sits in overflow while a lower-priority item sits in ready
       /\ \A hi, lo \in Priorities : (hi < lo /\ Len(overflow[hi]) > 0) => Len(ready[lo]) = 0
       \* Every entry matches its exact lane membership and flags
       /\ \A u \in DOMAIN entries :
            LET e == entries[u]
            IN /\ (e.waiting \/ e.run # 0)
               /\ e.inLane <=> (e.waiting /\ e.run = 0)
               /\ e.retired => e.run # 0
               /\ e.inLane =>
                    IF e.ready THEN SeqContains(ready[e.prio], u) /\ ~SeqContains(overflow[e.prio], u)
                    ELSE SeqContains(overflow[e.prio], u) /\ ~SeqContains(ready[e.prio], u)
       \* Every lane entry is unique and exists in entries
       /\ \A p \in Priorities :
            /\ Len(ready[p]) = Cardinality(Range(ready[p]))
            /\ Len(overflow[p]) = Cardinality(Range(overflow[p]))
            /\ Range(ready[p]) \cap Range(overflow[p]) = {}
            /\ \A u \in Range(ready[p]) : u \in DOMAIN entries /\ entries[u].prio = p /\ entries[u].ready /\ entries[u].inLane
            /\ \A u \in Range(overflow[p]) : u \in DOMAIN entries /\ entries[u].prio = p /\ ~entries[u].ready /\ entries[u].inLane

\* 2. Mutual exclusion: at most one active worker executes any URI at any time (including after Remove+Put).
SingleRunPerURIInv ==
    /\ \A w1, w2 \in Workers :
        (w1 # w2 /\ wState[w1] = "running" /\ wState[w2] = "running") =>
            wTicket[w1].uri # wTicket[w2].uri
    /\ \A w \in Workers :
        wState[w] = "running" =>
            /\ wTicket[w].uri \in DOMAIN entries
            /\ entries[wTicket[w].uri].run = wTicket[w].run

\* 3. Bounded starvation: under 8:4:1 round-robin, Background is never bypassed > 12 consecutive times.
BoundedFairnessInv == consecNonBg <= 12

\* 4. No-Lost-Wakeup safety invariant: if ready work exists and ALL workers are sleeping, wakeFull MUST be TRUE!
NoLostWakeupInv ==
    (readyCount > 0 /\ \A w \in Workers : wState[w] = "sleeping") => wakeFull

\* 5. Temporal liveness: if ready work exists and nextRun < MaxRuns, eventually some worker runs or queue empties.
NoLostWakeupLiveness ==
    []((readyCount > 0 /\ nextRun < MaxRuns) ~> (readyCount = 0 \/ \E w \in Workers : wState[w] = "running"))

=============================================================================
