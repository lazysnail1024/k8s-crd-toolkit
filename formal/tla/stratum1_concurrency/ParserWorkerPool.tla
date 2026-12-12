------------------------- MODULE ParserWorkerPool -------------------------
(*
 * High-fidelity TLA+ specification of yamlview/internal/parser workerPool:
 *   - Go: yamlview/internal/parser/parser.go:L21-L290
 *
 * Models:
 *   - Lazy OS-thread-pinned workers (active <= MaxWorkers = 2)
 *   - Unbuffered jobs rendezvous channel & done close channel
 *   - Locked fast path in submit(ctx, job): checks p.closed and ctx.Err() under
 *     p.mu before non-blocking handoff `p.jobs <- job`, for BOTH initial submit
 *     and slice 2+ resubmission!
 *   - Worker close-priority guard in runWorker(): checks <-p.done before and
 *     after <-p.jobs so slow-path select races with Close() close parser and
 *     return ErrClosed without executing a slice on a closed pool.
 *   - Idle timer race guard: worker checks `if p.waiters > 0 { continue }`
 *   - 10ms timeout slicing loop & native parser cleanup on cancel/error/close.
 *
 * CONSTANT FixSliceResubmitCtx:
 *   - TRUE: matches current fixed Go code (submit checks p.closed and ctx.Err()
 *     under p.mu on fast path, and Parse passes caller ctx on slice resubmit).
 *   - FALSE: ablation bug witness reproducing pre-fix T-07 (L223 passed
 *     context.Background() and fast path bypassed ctx.Err() / p.mu).
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    Clients,             \* {"c1", "c2", "c3"} (3 callers competing for 2 workers!)
    WorkerSlots,         \* {"w1", "w2"}
    MaxWorkers,          \* 2
    SlicesNeeded,        \* [Clients -> 1..2] (2 slices forces timeout yield & resubmit)
    FixSliceResubmitCtx  \* TRUE = current fixed Go code; FALSE = pre-fix bug witness

Nil == "NIL"

DefaultSlicesNeeded == [c \in Clients |-> IF c = "c1" THEN 2 ELSE 1]

VARIABLES
    \* workerPool fields (Go: parser.go:L36-L47)
    active,        \* int p.active
    waiters,       \* int p.waiters
    closed,        \* bool p.closed
    \* Per-worker state
    wState,        \* [WorkerSlots -> "dead" | "idle" | "running" | "timer_fired"]
    wClient,       \* [WorkerSlots -> Nil \cup Clients]
    wReusedParser, \* [WorkerSlots -> BOOLEAN]
    \* Per-client Parse() coroutine state
    cPC,           \* [Clients -> "start" | "submit_wait" | "wait_res" | "resubmit" | "resubmit_wait" | "done"]
    cCanceled,     \* [Clients -> BOOLEAN]
    cSlicesLeft,   \* [Clients -> 0..2]
    cHasParser,    \* [Clients -> BOOLEAN] (native C *sitter.Parser currently owned by parseCall)
    cResult,       \* [Clients -> Nil | "ok" | "canceled" | "closed"]
    cResBuf,       \* [Clients -> Nil | "slice_yield" | "tree" | "canceled" | "closed"]
    badFastSubmit  \* Ghost flag: TRUE iff fast path handed a job while canceled or closed

vars == <<active, waiters, closed, wState, wClient, wReusedParser,
          cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>

Init ==
    /\ active = 0
    /\ waiters = 0
    /\ closed = FALSE
    /\ wState = [w \in WorkerSlots |-> "dead"]
    /\ wClient = [w \in WorkerSlots |-> Nil]
    /\ wReusedParser = [w \in WorkerSlots |-> FALSE]
    /\ cPC = [c \in Clients |-> "start"]
    /\ cCanceled = [c \in Clients |-> FALSE]
    /\ cSlicesLeft = SlicesNeeded
    /\ cHasParser = [c \in Clients |-> FALSE]
    /\ cResult = [c \in Clients |-> Nil]
    /\ cResBuf = [c \in Clients |-> Nil]
    /\ badFastSubmit = FALSE

\* Any non-done client's context can cancel asynchronously
ClientCancel(c) ==
    /\ cPC[c] # "done"
    /\ ~cCanceled[c]
    /\ cCanceled' = [cCanceled EXCEPT ![c] = TRUE]
    /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser,
                   cPC, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>

\* Go: parser.go:L124-L139 initial Parse -> submit(ctx, job) fast path under p.mu:
\* checks p.closed and ctx.Err() under p.mu before non-blocking handoff to idle worker.
ClientFastSubmit(c, w) ==
    /\ cPC[c] = "start"
    /\ wState[w] = "idle"
    /\ IF FixSliceResubmitCtx THEN
           /\ ~closed
           /\ ~cCanceled[c]
           /\ wState' = [wState EXCEPT ![w] = "running"]
           /\ wClient' = [wClient EXCEPT ![w] = c]
           /\ cPC' = [cPC EXCEPT ![c] = "wait_res"]
           /\ UNCHANGED <<active, waiters, closed, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>
       ELSE
           \* Pre-fix lockless fast path could race with ctx cancel or pool close
           /\ wState' = [wState EXCEPT ![w] = "running"]
           /\ wClient' = [wClient EXCEPT ![w] = c]
           /\ cPC' = [cPC EXCEPT ![c] = "wait_res"]
           /\ badFastSubmit' = (badFastSubmit \/ closed \/ cCanceled[c])
           /\ UNCHANGED <<active, waiters, closed, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>

\* Go: parser.go:L124-L152 slow path under p.mu when no idle worker took fast path (or closed/canceled)
ClientEnterSubmitWait(c) ==
    /\ cPC[c] = "start"
    /\ IF closed THEN
           /\ cPC' = [cPC EXCEPT ![c] = "done"]
           /\ cResult' = [cResult EXCEPT ![c] = "closed"]
           /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResBuf, badFastSubmit>>
       ELSE IF cCanceled[c] THEN
           /\ cPC' = [cPC EXCEPT ![c] = "done"]
           /\ cResult' = [cResult EXCEPT ![c] = "canceled"]
           /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResBuf, badFastSubmit>>
       ELSE
           LET canSpawn == active < MaxWorkers /\ (\E w \in WorkerSlots : wState[w] = "dead")
               spawnW == CHOOSE w \in WorkerSlots : wState[w] = "dead"
           IN /\ waiters' = waiters + 1
              /\ active' = IF canSpawn THEN active + 1 ELSE active
              /\ wState' = IF canSpawn THEN [wState EXCEPT ![spawnW] = "idle"] ELSE wState
              /\ cPC' = [cPC EXCEPT ![c] = "submit_wait"]
              /\ UNCHANGED <<closed, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>

\* Blocking select in submit(ctx, job): handoff to idle worker (even if racing closed, worker catches <-p.done)
ClientSubmitRendezvous(c, w) ==
    /\ cPC[c] = "submit_wait"
    /\ wState[w] = "idle"
    /\ waiters' = waiters - 1
    /\ wState' = [wState EXCEPT ![w] = "running"]
    /\ wClient' = [wClient EXCEPT ![w] = c]
    /\ cPC' = [cPC EXCEPT ![c] = "wait_res"]
    /\ UNCHANGED <<active, closed, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>

ClientSubmitAbort(c) ==
    /\ cPC[c] = "submit_wait"
    /\ (cCanceled[c] \/ closed)
    /\ waiters' = waiters - 1
    /\ cPC' = [cPC EXCEPT ![c] = "done"]
    /\ cResult' = [cResult EXCEPT ![c] = IF closed THEN "closed" ELSE "canceled"]
    /\ UNCHANGED <<active, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResBuf, badFastSubmit>>

\* Go: parser.go:L176-L202 & L244-L283 worker executes one 10ms slice() or aborts immediately on <-p.done
WorkerFinishSlice(w) ==
    /\ wState[w] = "running"
    /\ LET c == wClient[w]
       IN IF closed THEN
              \* Worker saw <-p.done after <-p.jobs: closeParser, reply ErrClosed, and exit!
              /\ active' = active - 1
              /\ cHasParser' = [cHasParser EXCEPT ![c] = FALSE]
              /\ cResBuf' = [cResBuf EXCEPT ![c] = "closed"]
              /\ wState' = [wState EXCEPT ![w] = "dead"]
              /\ wClient' = [wClient EXCEPT ![w] = Nil]
              /\ wReusedParser' = [wReusedParser EXCEPT ![w] = FALSE]
              /\ UNCHANGED <<waiters, closed, cPC, cCanceled, cSlicesLeft, cResult, badFastSubmit>>
          ELSE IF cCanceled[c] THEN
              \* Canceled before or during slice: closeParser() & release resources!
              /\ cHasParser' = [cHasParser EXCEPT ![c] = FALSE]
              /\ cResBuf' = [cResBuf EXCEPT ![c] = "canceled"]
              /\ wState' = [wState EXCEPT ![w] = "idle"]
              /\ wClient' = [wClient EXCEPT ![w] = Nil]
              /\ UNCHANGED <<active, waiters, closed, wReusedParser, cPC, cCanceled, cSlicesLeft, cResult, badFastSubmit>>
          ELSE IF cSlicesLeft[c] <= 1 THEN
              \* Final slice succeeded! Return tree; recycle parser into worker's *reused if nil
              /\ cSlicesLeft' = [cSlicesLeft EXCEPT ![c] = 0]
              /\ cHasParser' = [cHasParser EXCEPT ![c] = FALSE]
              /\ wReusedParser' = [wReusedParser EXCEPT ![w] = TRUE]
              /\ cResBuf' = [cResBuf EXCEPT ![c] = "tree"]
              /\ wState' = [wState EXCEPT ![w] = "idle"]
              /\ wClient' = [wClient EXCEPT ![w] = Nil]
              /\ UNCHANGED <<active, waiters, closed, cPC, cCanceled, cResult, badFastSubmit>>
          ELSE
              \* 10ms timeout slice expired: tree=nil, err=nil; call retains its native parser!
              /\ cSlicesLeft' = [cSlicesLeft EXCEPT ![c] = cSlicesLeft[c] - 1]
              /\ cHasParser' = [cHasParser EXCEPT ![c] = TRUE]
              /\ wReusedParser' = [wReusedParser EXCEPT ![w] = FALSE]
              /\ cResBuf' = [cResBuf EXCEPT ![c] = "slice_yield"]
              /\ wState' = [wState EXCEPT ![w] = "idle"]
              /\ wClient' = [wClient EXCEPT ![w] = Nil]
              /\ UNCHANGED <<active, waiters, closed, cPC, cCanceled, cResult, badFastSubmit>>

\* Go: parser.go:L219-L237 caller receives value := <-job.result
\* On "slice_yield", transitions to "resubmit" right before calling p.submit(ctx, job).
ClientReceiveResult(c) ==
    /\ cPC[c] = "wait_res"
    /\ cResBuf[c] # Nil
    /\ LET res == cResBuf[c]
       IN IF res = "canceled" THEN
              /\ cResBuf' = [cResBuf EXCEPT ![c] = Nil]
              /\ cPC' = [cPC EXCEPT ![c] = "done"]
              /\ cResult' = [cResult EXCEPT ![c] = "canceled"]
              /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, badFastSubmit>>
          ELSE IF res = "closed" THEN
              /\ cResBuf' = [cResBuf EXCEPT ![c] = Nil]
              /\ cPC' = [cPC EXCEPT ![c] = "done"]
              /\ cResult' = [cResult EXCEPT ![c] = "closed"]
              /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, badFastSubmit>>
          ELSE IF res = "tree" THEN
              /\ cResBuf' = [cResBuf EXCEPT ![c] = Nil]
              /\ cPC' = [cPC EXCEPT ![c] = "done"]
              /\ cResult' = [cResult EXCEPT ![c] = IF cCanceled[c] THEN "canceled" ELSE "ok"]
              /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, badFastSubmit>>
          ELSE
              \* res = "slice_yield": proceed to resubmit step (p.submit(ctx, job) at L231)
              /\ cResBuf' = [cResBuf EXCEPT ![c] = Nil]
              /\ cPC' = [cPC EXCEPT ![c] = "resubmit"]
              /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, badFastSubmit>>

\* Go: parser.go:L231 -> L124-L139 slice resubmit fast path under p.mu!
\* Fixed code checks p.closed and ctx.Err() under p.mu before non-blocking p.jobs <- job.
ClientFastResubmit(c, w) ==
    /\ cPC[c] = "resubmit"
    /\ wState[w] = "idle"
    /\ IF FixSliceResubmitCtx THEN
           /\ ~closed
           /\ ~cCanceled[c]
           /\ wState' = [wState EXCEPT ![w] = "running"]
           /\ wClient' = [wClient EXCEPT ![w] = c]
           /\ cPC' = [cPC EXCEPT ![c] = "wait_res"]
           /\ UNCHANGED <<active, waiters, closed, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>
       ELSE
           \* Pre-fix: L223 passed context.Background() and fast path ignored ctx.Err() & p.mu
           /\ wState' = [wState EXCEPT ![w] = "running"]
           /\ wClient' = [wClient EXCEPT ![w] = c]
           /\ cPC' = [cPC EXCEPT ![c] = "wait_res"]
           /\ badFastSubmit' = (badFastSubmit \/ closed \/ cCanceled[c])
           /\ UNCHANGED <<active, waiters, closed, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>

\* Go: parser.go:L231 -> L124-L152 slice resubmit slow path (or immediate abort on closed/canceled)
ClientEnterResubmitWait(c) ==
    /\ cPC[c] = "resubmit"
    /\ IF closed THEN
           /\ cHasParser' = [cHasParser EXCEPT ![c] = FALSE]
           /\ cPC' = [cPC EXCEPT ![c] = "done"]
           /\ cResult' = [cResult EXCEPT ![c] = "closed"]
           /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cResBuf, badFastSubmit>>
       ELSE IF FixSliceResubmitCtx /\ cCanceled[c] THEN
           /\ cHasParser' = [cHasParser EXCEPT ![c] = FALSE]
           /\ cPC' = [cPC EXCEPT ![c] = "done"]
           /\ cResult' = [cResult EXCEPT ![c] = "canceled"]
           /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cResBuf, badFastSubmit>>
       ELSE
           LET canSpawn == active < MaxWorkers /\ (\E w \in WorkerSlots : wState[w] = "dead")
               spawnW == CHOOSE w \in WorkerSlots : wState[w] = "dead"
           IN /\ waiters' = waiters + 1
              /\ active' = IF canSpawn THEN active + 1 ELSE active
              /\ wState' = IF canSpawn THEN [wState EXCEPT ![spawnW] = "idle"] ELSE wState
              /\ cPC' = [cPC EXCEPT ![c] = "resubmit_wait"]
              /\ UNCHANGED <<closed, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>

ClientResubmitRendezvous(c, w) ==
    /\ cPC[c] = "resubmit_wait"
    /\ wState[w] = "idle"
    /\ waiters' = waiters - 1
    /\ wState' = [wState EXCEPT ![w] = "running"]
    /\ wClient' = [wClient EXCEPT ![w] = c]
    /\ cPC' = [cPC EXCEPT ![c] = "wait_res"]
    /\ UNCHANGED <<active, closed, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>

ClientResubmitAbort(c) ==
    /\ cPC[c] = "resubmit_wait"
    /\ (closed \/ (FixSliceResubmitCtx /\ cCanceled[c]))
    /\ waiters' = waiters - 1
    /\ cHasParser' = [cHasParser EXCEPT ![c] = FALSE]
    /\ cPC' = [cPC EXCEPT ![c] = "done"]
    /\ cResult' = [cResult EXCEPT ![c] = IF closed THEN "closed" ELSE "canceled"]
    /\ UNCHANGED <<active, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cResBuf, badFastSubmit>>

\* Go: parser.go idle timer fires (2-step race: timer fires before acquiring p.mu!)
WorkerTimerFire(w) ==
    /\ wState[w] = "idle"
    /\ wState' = [wState EXCEPT ![w] = "timer_fired"]
    /\ UNCHANGED <<active, waiters, closed, wClient, wReusedParser,
                   cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>

WorkerTimerCheck(w) ==
    /\ wState[w] = "timer_fired"
    /\ IF waiters > 0 /\ ~closed THEN
           /\ wState' = [wState EXCEPT ![w] = "idle"]
           /\ UNCHANGED <<active, waiters, closed, wClient, wReusedParser,
                          cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>
       ELSE
           /\ active' = active - 1
           /\ wState' = [wState EXCEPT ![w] = "dead"]
           /\ wReusedParser' = [wReusedParser EXCEPT ![w] = FALSE]
           /\ UNCHANGED <<waiters, closed, wClient, cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>

\* Go: parser.go:L111-L122 Close() and worker exit on <-p.done
PoolClose ==
    /\ ~closed
    /\ closed' = TRUE
    /\ UNCHANGED <<active, waiters, wState, wClient, wReusedParser,
                   cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>

WorkerExitOnClose(w) ==
    /\ closed
    /\ wState[w] = "idle"
    /\ active' = active - 1
    /\ wState' = [wState EXCEPT ![w] = "dead"]
    /\ wReusedParser' = [wReusedParser EXCEPT ![w] = FALSE]
    /\ UNCHANGED <<waiters, closed, wClient, cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf, badFastSubmit>>

\* Terminal quiescent stutter ONLY after pool is closed, all clients are done, and all workers exited.
\* Any earlier deadlock is caught by TLC with CheckDeadlock=true!
PoolTerminated ==
    /\ closed
    /\ \A c \in Clients : cPC[c] = "done"
    /\ \A w \in WorkerSlots : wState[w] = "dead"
    /\ UNCHANGED vars

Next ==
    \/ PoolClose
    \/ PoolTerminated
    \/ \E c \in Clients :
        \/ ClientCancel(c)
        \/ ClientEnterSubmitWait(c)
        \/ ClientSubmitAbort(c)
        \/ ClientReceiveResult(c)
        \/ ClientEnterResubmitWait(c)
        \/ ClientResubmitAbort(c)
    \/ \E c \in Clients, w \in WorkerSlots :
        \/ ClientFastSubmit(c, w)
        \/ ClientSubmitRendezvous(c, w)
        \/ ClientFastResubmit(c, w)
        \/ ClientResubmitRendezvous(c, w)
    \/ \E w \in WorkerSlots :
        \/ WorkerFinishSlice(w)
        \/ WorkerTimerFire(w)
        \/ WorkerTimerCheck(w)
        \/ WorkerExitOnClose(w)

ClientProgress(c) ==
    \/ ClientEnterSubmitWait(c)
    \/ ClientSubmitAbort(c)
    \/ ClientReceiveResult(c)
    \/ ClientEnterResubmitWait(c)
    \/ ClientResubmitAbort(c)
    \/ \E w \in WorkerSlots :
        ClientFastSubmit(c, w) \/ ClientSubmitRendezvous(c, w) \/
        ClientFastResubmit(c, w) \/ ClientResubmitRendezvous(c, w)

WorkerProgress(w) ==
    \/ WorkerFinishSlice(w)
    \/ WorkerTimerCheck(w)
    \/ WorkerExitOnClose(w)

Fairness ==
    /\ \A c \in Clients : SF_vars(ClientProgress(c))
    /\ \A w \in WorkerSlots : WF_vars(WorkerProgress(w))

Spec == Init /\ [][Next]_vars /\ Fairness

\* ==================== INVARIANTS & PROPERTIES ====================

\* 1. Active worker count strictly bounded by MaxWorkers and matches live slots.
WorkerBoundInv ==
    /\ active >= 0 /\ active <= MaxWorkers
    /\ active = Cardinality({w \in WorkerSlots : wState[w] # "dead"})
    /\ waiters = Cardinality({c \in Clients : cPC[c] \in {"submit_wait", "resubmit_wait"}})

\* 2. No native parser leak: when a client is done, it retains zero native parsers;
\*    when a worker is idle/dead/timer_fired, it retains zero client references!
NoResourceRetentionInv ==
    /\ \A c \in Clients : (cPC[c] = "done") => ~cHasParser[c]
    /\ \A w \in WorkerSlots : (wState[w] \in {"idle", "dead", "timer_fired"}) => (wClient[w] = Nil)

\* 3. No lost wakeup on timer race: if any waiter is waiting and pool is open, active > 0!
NoWaiterStrandedInv ==
    (waiters > 0 /\ ~closed) => (active > 0)

\* 4. Fast-path submit & resubmit NEVER hand a canceled or post-close job to an idle worker!
NoBadFastSubmitInv == ~badFastSubmit

\* 5. Admission cancellation invariant (targets Bug T-07):
\*    A canceled client waiting for admission while all workers are busy with OTHER
\*    clients MUST be able to abort admission immediately without waiting for a worker!
CanceledAdmissionCanAbortInv ==
    \A c \in Clients :
        (cPC[c] \in {"submit_wait", "resubmit_wait"} /\ cCanceled[c] /\ ~closed /\
         \A w \in WorkerSlots : wState[w] = "running") =>
            (ENABLED ClientSubmitAbort(c) \/ ENABLED ClientResubmitAbort(c))

\* 6. Liveness: every Parse() call eventually finishes cleanly.
AllClientsTerminate == <>(\A c \in Clients : cPC[c] = "done")

=============================================================================
