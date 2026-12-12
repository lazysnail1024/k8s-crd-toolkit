------------------------- MODULE ParserWorkerPool -------------------------
(*
 * High-fidelity TLA+ specification of yamlview/internal/parser workerPool:
 *   - Go: yamlview/internal/parser/parser.go:L21-L274
 *
 * Models:
 *   - Lazy OS-thread-pinned workers (active <= MaxWorkers = 2)
 *   - Unbuffered jobs rendezvous channel & done close channel
 *   - Idle timer race guard: worker checks `if p.waiters > 0 { continue }`
 *   - 10ms timeout slicing loop: slice() returns (tree=nil, err=nil) -> caller
 *     resubmits job via submit(context.Background(), job) [Go:L223]!
 *   - Per-call native parser ownership & cleanup on cancel/error/close
 *
 * CONSTANT FixSliceResubmitCtx:
 *   - FALSE (default): exact Go code at parser.go:L223 (`p.submit(context.Background(), job)`)
 *   - TRUE: passes caller `ctx` on slice resubmit + calls `job.call.closeParser()` on cancel
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    Clients,             \* {"c1", "c2", "c3"} (3 callers competing for 2 workers!)
    WorkerSlots,         \* {"w1", "w2"}
    MaxWorkers,          \* 2
    SlicesNeeded,        \* [Clients -> 1..2] (2 slices forces timeout yield & resubmit)
    FixSliceResubmitCtx  \* FALSE = exact Go parser.go:L223; TRUE = pass ctx on resubmit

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
    cPC,           \* [Clients -> "start" | "submit_wait" | "wait_res" | "resubmit_wait" | "done"]
    cCanceled,     \* [Clients -> BOOLEAN]
    cSlicesLeft,   \* [Clients -> 0..2]
    cHasParser,    \* [Clients -> BOOLEAN] (native C *sitter.Parser currently owned by parseCall)
    cResult,       \* [Clients -> Nil | "ok" | "canceled" | "closed"]
    cResBuf        \* [Clients -> Nil | "slice_yield" | "tree" | "canceled"] (chan parseResult, cap 1)

vars == <<active, waiters, closed, wState, wClient, wReusedParser,
          cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>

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

\* Any non-done client's context can cancel asynchronously
ClientCancel(c) ==
    /\ cPC[c] # "done"
    /\ ~cCanceled[c]
    /\ cCanceled' = [cCanceled EXCEPT ![c] = TRUE]
    /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser,
                   cPC, cSlicesLeft, cHasParser, cResult, cResBuf>>

\* Go: parser.go:L203-L211 + L124-L162 initial Parse -> submit(ctx, job)
\* Case 1: fast non-blocking handoff to an already-idle worker (L130-L132)
ClientFastSubmit(c, w) ==
    /\ cPC[c] = "start"
    /\ ~cCanceled[c]
    /\ ~closed
    /\ wState[w] = "idle"
    /\ wState' = [wState EXCEPT ![w] = "running"]
    /\ wClient' = [wClient EXCEPT ![w] = c]
    /\ cPC' = [cPC EXCEPT ![c] = "wait_res"]
    /\ UNCHANGED <<active, waiters, closed, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>

\* Case 2: slow path under p.mu: increment waiters, lazily spawn dead worker if active < MaxWorkers (L135-L146)
ClientEnterSubmitWait(c) ==
    /\ cPC[c] = "start"
    /\ IF cCanceled[c] THEN
           /\ cPC' = [cPC EXCEPT ![c] = "done"]
           /\ cResult' = [cResult EXCEPT ![c] = "canceled"]
           /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResBuf>>
       ELSE IF closed THEN
           /\ cPC' = [cPC EXCEPT ![c] = "done"]
           /\ cResult' = [cResult EXCEPT ![c] = "closed"]
           /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResBuf>>
       ELSE
           LET canSpawn == active < MaxWorkers /\ (\E w \in WorkerSlots : wState[w] = "dead")
               spawnW == CHOOSE w \in WorkerSlots : wState[w] = "dead"
           IN /\ waiters' = waiters + 1
              /\ active' = IF canSpawn THEN active + 1 ELSE active
              /\ wState' = IF canSpawn THEN [wState EXCEPT ![spawnW] = "idle"] ELSE wState
              /\ cPC' = [cPC EXCEPT ![c] = "submit_wait"]
              /\ UNCHANGED <<closed, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>

\* Blocking select in submit(ctx, job) (L154-L161): handoff to idle worker OR cancel OR closed
ClientSubmitRendezvous(c, w) ==
    /\ cPC[c] = "submit_wait"
    /\ wState[w] = "idle"
    /\ waiters' = waiters - 1
    /\ wState' = [wState EXCEPT ![w] = "running"]
    /\ wClient' = [wClient EXCEPT ![w] = c]
    /\ cPC' = [cPC EXCEPT ![c] = "wait_res"]
    /\ UNCHANGED <<active, closed, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>

ClientSubmitAbort(c) ==
    /\ cPC[c] = "submit_wait"
    /\ (cCanceled[c] \/ closed)
    /\ waiters' = waiters - 1
    /\ cPC' = [cPC EXCEPT ![c] = "done"]
    /\ cResult' = [cResult EXCEPT ![c] = IF closed THEN "closed" ELSE "canceled"]
    /\ UNCHANGED <<active, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResBuf>>

\* Go: parser.go:L178-L184 & L236-L274 worker executes one 10ms slice() and sends parseResult
WorkerFinishSlice(w) ==
    /\ wState[w] = "running"
    /\ LET c == wClient[w]
       IN IF cCanceled[c] THEN
              \* Canceled before or during slice: closeParser() & release resources!
              /\ cHasParser' = [cHasParser EXCEPT ![c] = FALSE]
              /\ cResBuf' = [cResBuf EXCEPT ![c] = "canceled"]
              /\ wState' = [wState EXCEPT ![w] = "idle"]
              /\ wClient' = [wClient EXCEPT ![w] = Nil]
              /\ UNCHANGED <<active, waiters, closed, wReusedParser, cPC, cCanceled, cSlicesLeft, cResult>>
          ELSE IF cSlicesLeft[c] <= 1 THEN
              \* Final slice succeeded! Return tree; recycle parser into worker's *reused if nil (L267-L272)
              /\ cSlicesLeft' = [cSlicesLeft EXCEPT ![c] = 0]
              /\ cHasParser' = [cHasParser EXCEPT ![c] = FALSE]
              /\ wReusedParser' = [wReusedParser EXCEPT ![w] = TRUE]
              /\ cResBuf' = [cResBuf EXCEPT ![c] = "tree"]
              /\ wState' = [wState EXCEPT ![w] = "idle"]
              /\ wClient' = [wClient EXCEPT ![w] = Nil]
              /\ UNCHANGED <<active, waiters, closed, cPC, cCanceled, cResult>>
          ELSE
              \* 10ms timeout slice expired: tree=nil, err=nil; call retains its native parser! (L242-L273)
              /\ cSlicesLeft' = [cSlicesLeft EXCEPT ![c] = cSlicesLeft[c] - 1]
              /\ cHasParser' = [cHasParser EXCEPT ![c] = TRUE]
              /\ wReusedParser' = [wReusedParser EXCEPT ![w] = FALSE] \* borrowed if had reused
              /\ cResBuf' = [cResBuf EXCEPT ![c] = "slice_yield"]
              /\ wState' = [wState EXCEPT ![w] = "idle"]
              /\ wClient' = [wClient EXCEPT ![w] = Nil]
              /\ UNCHANGED <<active, waiters, closed, cPC, cCanceled, cResult>>

\* Go: parser.go:L212-L227 caller receives value := <-job.result
ClientReceiveResult(c) ==
    /\ cPC[c] = "wait_res"
    /\ cResBuf[c] # Nil
    /\ LET res == cResBuf[c]
       IN IF res = "canceled" THEN
              /\ cResBuf' = [cResBuf EXCEPT ![c] = Nil]
              /\ cPC' = [cPC EXCEPT ![c] = "done"]
              /\ cResult' = [cResult EXCEPT ![c] = "canceled"]
              /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser>>
          ELSE IF res = "tree" THEN
              /\ cResBuf' = [cResBuf EXCEPT ![c] = Nil]
              /\ cPC' = [cPC EXCEPT ![c] = "done"]
              /\ cResult' = [cResult EXCEPT ![c] = IF cCanceled[c] THEN "canceled" ELSE "ok"]
              /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser>>
          ELSE
              \* res = "slice_yield": Go L223 calls p.submit(context.Background(), job)!!
              IF closed THEN
                  /\ cResBuf' = [cResBuf EXCEPT ![c] = Nil]
                  /\ cHasParser' = [cHasParser EXCEPT ![c] = FALSE]
                  /\ cPC' = [cPC EXCEPT ![c] = "done"]
                  /\ cResult' = [cResult EXCEPT ![c] = "closed"]
                  /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft>>
              ELSE IF FixSliceResubmitCtx /\ cCanceled[c] THEN
                  /\ cResBuf' = [cResBuf EXCEPT ![c] = Nil]
                  /\ cHasParser' = [cHasParser EXCEPT ![c] = FALSE]
                  /\ cPC' = [cPC EXCEPT ![c] = "done"]
                  /\ cResult' = [cResult EXCEPT ![c] = "canceled"]
                  /\ UNCHANGED <<active, waiters, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft>>
              ELSE
                  \* Enter resubmit_wait (incrementing waiters & spawning worker if needed)
                  LET canSpawn == active < MaxWorkers /\ (\E w \in WorkerSlots : wState[w] = "dead")
                      spawnW == CHOOSE w \in WorkerSlots : wState[w] = "dead"
                  IN /\ cResBuf' = [cResBuf EXCEPT ![c] = Nil]
                     /\ waiters' = waiters + 1
                     /\ active' = IF canSpawn THEN active + 1 ELSE active
                     /\ wState' = IF canSpawn THEN [wState EXCEPT ![spawnW] = "idle"] ELSE wState
                     /\ cPC' = [cPC EXCEPT ![c] = "resubmit_wait"]
                     /\ UNCHANGED <<closed, wClient, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult>>

\* Resubmit select: NOTE that when FixSliceResubmitCtx = FALSE, Go L223 passed
\* context.Background(), so `case <-ctx.Done():` is NEVER enabled during resubmit_wait!
ClientResubmitRendezvous(c, w) ==
    /\ cPC[c] = "resubmit_wait"
    /\ wState[w] = "idle"
    /\ waiters' = waiters - 1
    /\ wState' = [wState EXCEPT ![w] = "running"]
    /\ wClient' = [wClient EXCEPT ![w] = c]
    /\ cPC' = [cPC EXCEPT ![c] = "wait_res"]
    /\ UNCHANGED <<active, closed, wReusedParser, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>

ClientResubmitAbort(c) ==
    /\ cPC[c] = "resubmit_wait"
    /\ (closed \/ (FixSliceResubmitCtx /\ cCanceled[c]))
    /\ waiters' = waiters - 1
    /\ cHasParser' = [cHasParser EXCEPT ![c] = FALSE]
    /\ cPC' = [cPC EXCEPT ![c] = "done"]
    /\ cResult' = [cResult EXCEPT ![c] = IF closed THEN "closed" ELSE "canceled"]
    /\ UNCHANGED <<active, closed, wState, wClient, wReusedParser, cCanceled, cSlicesLeft, cResBuf>>

\* Go: parser.go:L189-L198 idle timer fires (2-step race: timer fires before acquiring p.mu!)
WorkerTimerFire(w) ==
    /\ wState[w] = "idle"
    /\ wState' = [wState EXCEPT ![w] = "timer_fired"]
    /\ UNCHANGED <<active, waiters, closed, wClient, wReusedParser,
                   cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>

WorkerTimerCheck(w) ==
    /\ wState[w] = "timer_fired"
    /\ IF waiters > 0 /\ ~closed THEN
           \* Race prevented! Worker resets timer and stays alive (L191-L195)
           /\ wState' = [wState EXCEPT ![w] = "idle"]
           /\ UNCHANGED <<active, waiters, closed, wClient, wReusedParser,
                          cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>
       ELSE
           \* Worker exits and closes its reused parser (L168-L172, L196-L198)
           /\ active' = active - 1
           /\ wState' = [wState EXCEPT ![w] = "dead"]
           /\ wReusedParser' = [wReusedParser EXCEPT ![w] = FALSE]
           /\ UNCHANGED <<waiters, closed, wClient, cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>

\* Go: parser.go:L111-L122 Close() and worker exit on <-p.done
PoolClose ==
    /\ ~closed
    /\ closed' = TRUE
    /\ UNCHANGED <<active, waiters, wState, wClient, wReusedParser,
                   cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>

WorkerExitOnClose(w) ==
    /\ closed
    /\ wState[w] = "idle"
    /\ active' = active - 1
    /\ wState' = [wState EXCEPT ![w] = "dead"]
    /\ wReusedParser' = [wReusedParser EXCEPT ![w] = FALSE]
    /\ UNCHANGED <<waiters, closed, wClient, cPC, cCanceled, cSlicesLeft, cHasParser, cResult, cResBuf>>

Next ==
    \/ PoolClose
    \/ \E c \in Clients :
        \/ ClientCancel(c)
        \/ ClientEnterSubmitWait(c)
        \/ ClientSubmitAbort(c)
        \/ ClientReceiveResult(c)
        \/ ClientResubmitAbort(c)
    \/ \E c \in Clients, w \in WorkerSlots :
        \/ ClientFastSubmit(c, w)
        \/ ClientSubmitRendezvous(c, w)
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
    \/ ClientResubmitAbort(c)
    \/ \E w \in WorkerSlots : ClientSubmitRendezvous(c, w) \/ ClientResubmitRendezvous(c, w)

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
\*    when a worker is idle, it retains zero client references!
NoResourceRetentionInv ==
    /\ \A c \in Clients : (cPC[c] = "done") => ~cHasParser[c]
    /\ \A w \in WorkerSlots : (wState[w] \in {"idle", "dead", "timer_fired"}) => (wClient[w] = Nil)

\* 3. No lost wakeup on timer race: if any waiter is waiting and pool is open, active > 0!
NoWaiterStrandedInv ==
    (waiters > 0 /\ ~closed) => (active > 0)

\* 4. Admission cancellation invariant (targets Bug T-07: parser.go:L223!):
\*    "Native execution admission observes context cancellation" (CONTRACT.md:L76).
\*    A canceled client waiting for admission while all workers are busy with OTHER
\*    clients MUST be able to abort admission immediately without waiting for a worker!
CanceledAdmissionCanAbortInv ==
    \A c \in Clients :
        (cPC[c] \in {"submit_wait", "resubmit_wait"} /\ cCanceled[c] /\ ~closed /\
         \A w \in WorkerSlots : wState[w] = "running") =>
            (ENABLED ClientSubmitAbort(c) \/ ENABLED ClientResubmitAbort(c))

\* 5. Liveness: every Parse() call eventually finishes cleanly.
AllClientsTerminate == <>(\A c \in Clients : cPC[c] = "done")

=============================================================================
