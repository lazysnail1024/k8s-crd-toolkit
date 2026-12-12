-------------------------- MODULE WorkspaceScanner --------------------------
(*
 * High-fidelity TLA+ specification of workspace.Scanner + intrusiveList:
 *   - Go: workspace/scanner.go:L14-L286, workspace/list.go:L1-L91
 *
 * Faithfully models the EXACT intrusive doubly-linked list pointer operations
 * (head, tail, n, prev[d], next[d]), seen map (pointing to directoryWork while
 * queued/active/paused, or TombstoneNil once finished/failed), Prioritize ->
 * enqueue -> MoveToFront, active/paused dual cursor preemption, symlinks,
 * excluded dirs, MaxDirectories, mid-batch cancellation, and Close.
 *
 * CONSTANT FixActivePrioritize:
 *   - TRUE: 1:1 translation of current fixed Go code
 *     (workspace/scanner.go:L96-L101 checks `if el.queued` before calling
 *     `s.pending.MoveToFront(el)` so active/paused cursors are never moved).
 *   - FALSE: ablation bug witness reproducing pre-fix T-15 (calling
 *     `s.pending.MoveToFront(el)` even when `el` is active or paused).
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    FixActivePrioritize,   \* TRUE = current fixed Go code; FALSE = T-15 bug witness
    MaxDirs                \* 4

Nil == "NIL"
NoCursor == [present |-> FALSE]
SomeCursor(d, i, e) == [present |-> TRUE, dir |-> d, idx |-> i, eof |-> e]
Tombstone == "TOMBSTONE"

\* Representative directory tree under root "r":
\*   "r"     -> children: file "r/f.yaml", dir "r/a", dir "r/b", dir "r/vendor" (excluded), symlink "r/sym"
\*   "r/a"   -> children: file "r/a/1.yaml", file "r/a/noise.txt"
\*   "r/b"   -> children: file "r/b/2.yaml"
\*   "r/c"   -> separate root/subdir: file "r/c/3.yaml"
\*   "r/vendor" -> excluded dir (never visited even via Prioritize)
Dirs == {"r", "r/a", "r/b", "r/c", "r/vendor"}
ValidDirs == {"r", "r/a", "r/b", "r/c"}
ExpectedFiles == {"r/f.yaml", "r/a/1.yaml", "r/b/2.yaml", "r/c/3.yaml"}

DirEntries(d) ==
    CASE d = "r"   -> <<[kind |-> "file", name |-> "r/f.yaml", extOK |-> TRUE],
                        [kind |-> "dir",  name |-> "r/a",      excl |-> FALSE],
                        [kind |-> "dir",  name |-> "r/b",      excl |-> FALSE],
                        [kind |-> "dir",  name |-> "r/vendor", excl |-> TRUE],
                        [kind |-> "sym",  name |-> "r/sym"]>>
      [] d = "r/a" -> <<[kind |-> "file", name |-> "r/a/1.yaml", extOK |-> TRUE],
                        [kind |-> "file", name |-> "r/a/noise.txt", extOK |-> FALSE]>>
      [] d = "r/b" -> <<[kind |-> "file", name |-> "r/b/2.yaml", extOK |-> TRUE]>>
      [] d = "r/c" -> <<[kind |-> "file", name |-> "r/c/3.yaml", extOK |-> TRUE]>>
      [] OTHER     -> <<>>

\* Configured roots: "r" and "r/c" (two independent roots, both valid, MaxDirs allows testing full & capped)
InitRoots == <<"r", "r/c">>

VARIABLES
    \* Exact intrusiveList fields (Go: workspace/list.go:L14-L17)
    listHead,      \* Nil or Dir
    listTail,      \* Nil or Dir
    listLen,       \* int l.n
    nodePrev,      \* [Dirs -> Nil \cup Dirs]
    nodeNext,      \* [Dirs -> Nil \cup Dirs]
    \* Exact directoryWork & Scanner fields (Go: workspace/scanner.go:L29-L48)
    workPrio,      \* [Dirs -> BOOLEAN]
    seen,          \* [Dirs -> "ABSENT" | "LIVE" | "TOMBSTONE"]
    inPending,     \* Ghost tracker of which nodes are actually linked in pending (for structural inv)
    active,        \* Nil or [dir: Dir, idx: Nat (next entry index), eof: BOOLEAN]
    paused,        \* Nil or [dir: Dir, idx: Nat, eof: BOOLEAN]
    incomplete,    \* BOOLEAN
    closed,        \* BOOLEAN
    \* Observable emitted files & completion
    emittedSeq,    \* Seq(File): every candidate emitted across all Next calls
    lastBatch,     \* [done: BOOLEAN, complete: BOOLEAN, pending: Nat, visited: Nat, err: Nil|"Canceled"|"Closed"]
    steps          \* bound Prioritize calls to keep state space finite

vars == <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
          active, paused, incomplete, closed, emittedSeq, lastBatch, steps>>

\* Exact Go workspace/list.go:L47-L61 Remove(e)
ListRemove(h, t, n, pr, nx, e) ==
    LET p == pr[e]
        q == nx[e]
        h1 == IF p # Nil THEN h ELSE q
        t1 == IF q # Nil THEN t ELSE p
        nx1 == IF p # Nil THEN [nx EXCEPT ![p] = q, ![e] = Nil] ELSE [nx EXCEPT ![e] = Nil]
        pr1 == IF q # Nil THEN [pr EXCEPT ![q] = p, ![e] = Nil] ELSE [pr EXCEPT ![e] = Nil]
    IN [head |-> h1, tail |-> t1, n |-> n - 1, prev |-> pr1, next |-> nx1]

\* Exact Go workspace/list.go:L35-L45 PushFront(e)
ListPushFront(h, t, n, pr, nx, e) ==
    LET pr1 == IF h # Nil THEN [pr EXCEPT ![h] = e, ![e] = Nil] ELSE [pr EXCEPT ![e] = Nil]
        nx1 == [nx EXCEPT ![e] = h]
        t1 == IF h # Nil THEN t ELSE e
    IN [head |-> e, tail |-> t1, n |-> n + 1, prev |-> pr1, next |-> nx1]

\* Exact Go workspace/list.go:L23-L33 PushBack(e)
ListPushBack(h, t, n, pr, nx, e) ==
    LET nx1 == IF t # Nil THEN [nx EXCEPT ![t] = e, ![e] = Nil] ELSE [nx EXCEPT ![e] = Nil]
        pr1 == [pr EXCEPT ![e] = t]
        h1 == IF t # Nil THEN h ELSE e
    IN [head |-> h1, tail |-> e, n |-> n + 1, prev |-> pr1, next |-> nx1]

\* Exact Go workspace/list.go:L63-L69 MoveToFront(e)
ListMoveToFront(h, t, n, pr, nx, e) ==
    IF h = e THEN [head |-> h, tail |-> t, n |-> n, prev |-> pr, next |-> nx]
    ELSE LET r == ListRemove(h, t, n, pr, nx, e)
         IN ListPushFront(r.head, r.tail, r.n, r.prev, r.next, e)

\* Traverse intrusiveList from head to compute reachable set (up to Cardinality(Dirs)+1 steps to guard cycles)
RECURSIVE WalkList(_, _, _)
WalkList(cur, nx, fuel) ==
    IF cur = Nil \/ fuel = 0 THEN <<>>
    ELSE <<cur>> \o WalkList(nx[cur], nx, fuel - 1)

ListSeq == WalkList(listHead, nodeNext, Cardinality(Dirs) + 1)

SeenCount == Cardinality({d \in Dirs : seen[d] # "ABSENT"})

Urgent == listHead # Nil /\ workPrio[listHead]

Init ==
    \* Enqueue InitRoots = <<"r", "r/c">> via PushBack
    /\ listHead = "r"
    /\ listTail = "r/c"
    /\ listLen = 2
    /\ nodePrev = [d \in Dirs |-> IF d = "r/c" THEN "r" ELSE Nil]
    /\ nodeNext = [d \in Dirs |-> IF d = "r" THEN "r/c" ELSE Nil]
    /\ workPrio = [d \in Dirs |-> FALSE]
    /\ seen = [d \in Dirs |-> IF d \in {"r", "r/c"} THEN "LIVE" ELSE "ABSENT"]
    /\ inPending = {"r", "r/c"}
    /\ active = NoCursor
    /\ paused = NoCursor
    /\ incomplete = FALSE
    /\ closed = FALSE
    /\ emittedSeq = <<>>
    /\ lastBatch = [done |-> FALSE, complete |-> FALSE, pending |-> 2, visited |-> 0, err |-> Nil]
    /\ steps = 0

\* Go: workspace/scanner.go:L123-L144 Prioritize(dir) -> enqueue(path, true, false)
Prioritize(d) ==
    /\ ~closed
    /\ steps < 3
    /\ d \in ValidDirs \* excluded "r/vendor" rejected before enqueue
    /\ steps' = steps + 1
    /\ IF seen[d] # "ABSENT" THEN
           IF seen[d] = "LIVE" THEN
               IF FixActivePrioritize /\ d \notin inPending THEN
                   \* Fixed: mark priority on active/paused cursor without calling MoveToFront on non-pending node!
                   /\ workPrio' = [workPrio EXCEPT ![d] = TRUE]
                   /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, seen, inPending,
                                  active, paused, incomplete, closed, emittedSeq, lastBatch>>
               ELSE
                   \* EXACT Go code (scanner.go:L96-L99): ALWAYS calls s.pending.MoveToFront(el)!
                   LET m == ListMoveToFront(listHead, listTail, listLen, nodePrev, nodeNext, d)
                   IN /\ workPrio' = [workPrio EXCEPT ![d] = TRUE]
                      /\ listHead' = m.head
                      /\ listTail' = m.tail
                      /\ listLen' = m.n
                      /\ nodePrev' = m.prev
                      /\ nodeNext' = m.next
                      /\ inPending' = Range(WalkList(m.head, m.next, Cardinality(Dirs) + 1))
                      /\ UNCHANGED <<seen, active, paused, incomplete, closed, emittedSeq, lastBatch>>
           ELSE
               \* Already completed/failed (Tombstone): no-op
               UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
                           active, paused, incomplete, closed, emittedSeq, lastBatch>>
       ELSE IF SeenCount >= MaxDirs THEN
           \* ErrLimit returned by Prioritize
           UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
                       active, paused, incomplete, closed, emittedSeq, lastBatch>>
       ELSE
           LET p == ListPushFront(listHead, listTail, listLen, nodePrev, nodeNext, d)
           IN /\ workPrio' = [workPrio EXCEPT ![d] = TRUE]
              /\ listHead' = p.head
              /\ listTail' = p.tail
              /\ listLen' = p.n
              /\ nodePrev' = p.prev
              /\ nodeNext' = p.next
              /\ seen' = [seen EXCEPT ![d] = "LIVE"]
              /\ inPending' = inPending \cup {d}
              /\ UNCHANGED <<active, paused, incomplete, closed, emittedSeq, lastBatch>>

\* Go: workspace/scanner.go:L151-L239 one unit of work in Next(ctx, maxWork=1)
NextStep ==
    /\ ~closed
    \* Phase A: priority preemption (L174-L176)
    /\ IF active.present /\ ~workPrio[active.dir] /\ Urgent THEN
           /\ paused' = active
           /\ active' = NoCursor
           /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
                          incomplete, closed, emittedSeq, lastBatch, steps>>
       \* Phase B: no active cursor -> resume paused or open next pending directory (L177-L199)
       ELSE IF ~active.present THEN
           IF paused.present /\ ~Urgent THEN
               /\ active' = paused
               /\ paused' = NoCursor
               /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
                              incomplete, closed, emittedSeq, lastBatch, steps>>
           ELSE IF listHead = Nil THEN
               \* Done! Compute defer batch status (L158-L169)
               LET pend == listLen + (IF paused.present THEN 1 ELSE 0)
                   done == (pend = 0)
                   comp == done /\ ~incomplete /\ ~closed
               IN /\ lastBatch' = [done |-> done, complete |-> comp, pending |-> pend, visited |-> 0, err |-> Nil]
                  /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
                                 active, paused, incomplete, closed, emittedSeq, steps>>
           ELSE
               LET d == listHead
                   r == ListRemove(listHead, listTail, listLen, nodePrev, nodeNext, d)
                   pend == r.n + 1 + (IF paused.present THEN 1 ELSE 0)
               IN /\ listHead' = r.head
                  /\ listTail' = r.tail
                  /\ listLen' = r.n
                  /\ nodePrev' = r.prev
                  /\ nodeNext' = r.next
                  /\ inPending' = inPending \ {d}
                  /\ active' = SomeCursor(d, 1, FALSE)
                  /\ lastBatch' = [done |-> FALSE, complete |-> FALSE, pending |-> pend, visited |-> 1, err |-> Nil]
                  /\ UNCHANGED <<workPrio, seen, paused, incomplete, closed, emittedSeq, steps>>
       \* Phase C: active cursor has entries to process (L200-L222)
       ELSE LET ents == DirEntries(active.dir)
            IN IF active.idx <= Len(ents) THEN
                   LET ent == ents[active.idx]
                       nxtAct == [active EXCEPT !.idx = active.idx + 1]
                   IN IF ent.kind = "sym" THEN
                          /\ active' = nxtAct
                          /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
                                         paused, incomplete, closed, emittedSeq, lastBatch, steps>>
                      ELSE IF ent.kind = "dir" THEN
                          IF ent.excl THEN
                              /\ active' = nxtAct
                              /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
                                             paused, incomplete, closed, emittedSeq, lastBatch, steps>>
                          ELSE
                              LET child == ent.name
                                  prio == workPrio[active.dir]
                              IN IF seen[child] # "ABSENT" THEN
                                     IF prio /\ seen[child] = "LIVE" THEN
                                         IF FixActivePrioritize /\ child \notin inPending THEN
                                             /\ workPrio' = [workPrio EXCEPT ![child] = TRUE]
                                             /\ active' = nxtAct
                                             /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, seen, inPending,
                                                            paused, incomplete, closed, emittedSeq, lastBatch, steps>>
                                         ELSE
                                             LET m == ListMoveToFront(listHead, listTail, listLen, nodePrev, nodeNext, child)
                                             IN /\ workPrio' = [workPrio EXCEPT ![child] = TRUE]
                                                /\ listHead' = m.head
                                                /\ listTail' = m.tail
                                                /\ listLen' = m.n
                                                /\ nodePrev' = m.prev
                                                /\ nodeNext' = m.next
                                                /\ inPending' = Range(WalkList(m.head, m.next, Cardinality(Dirs) + 1))
                                                /\ active' = nxtAct
                                                /\ UNCHANGED <<seen, paused, incomplete, closed, emittedSeq, lastBatch, steps>>
                                     ELSE
                                         /\ active' = nxtAct
                                         /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
                                                        paused, incomplete, closed, emittedSeq, lastBatch, steps>>
                                 ELSE IF SeenCount >= MaxDirs THEN
                                     /\ incomplete' = TRUE
                                     /\ active' = nxtAct
                                     /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
                                                    paused, closed, emittedSeq, lastBatch, steps>>
                                 ELSE
                                     LET ins == IF prio THEN ListPushFront(listHead, listTail, listLen, nodePrev, nodeNext, child)
                                                ELSE ListPushBack(listHead, listTail, listLen, nodePrev, nodeNext, child)
                                     IN /\ workPrio' = [workPrio EXCEPT ![child] = prio]
                                        /\ listHead' = ins.head
                                        /\ listTail' = ins.tail
                                        /\ listLen' = ins.n
                                        /\ nodePrev' = ins.prev
                                        /\ nodeNext' = ins.next
                                        /\ seen' = [seen EXCEPT ![child] = "LIVE"]
                                        /\ inPending' = inPending \cup {child}
                                        /\ active' = nxtAct
                                        /\ UNCHANGED <<paused, incomplete, closed, emittedSeq, lastBatch, steps>>
                      ELSE \* Regular file
                          /\ active' = nxtAct
                          /\ emittedSeq' = IF ent.extOK THEN Append(emittedSeq, ent.name) ELSE emittedSeq
                          /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
                                         paused, incomplete, closed, lastBatch, steps>>
               \* Phase D: active cursor finished all entries -> close & set tombstone (L223-L233)
               ELSE
                   LET d == active.dir
                       pend == listLen + (IF paused.present THEN 1 ELSE 0)
                       done == (pend = 0)
                       comp == done /\ ~incomplete /\ ~closed
                   IN /\ seen' = [seen EXCEPT ![d] = "TOMBSTONE"]
                      /\ active' = NoCursor
                      /\ lastBatch' = [done |-> done, complete |-> comp, pending |-> pend, visited |-> 1, err |-> Nil]
                      /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, inPending,
                                     paused, incomplete, closed, emittedSeq, steps>>

\* Go: workspace/scanner.go:L160-L175, L188-L192 mid-batch context cancellation in Next()
\* Returns partial Batch with Complete=FALSE (even if pending=0) without losing cursor state.
CancelNext ==
    /\ ~closed
    /\ lastBatch.err # "Canceled"
    /\ LET pend == listLen + (IF active.present THEN 1 ELSE 0) + (IF paused.present THEN 1 ELSE 0)
       IN /\ lastBatch' = [done |-> (pend = 0), complete |-> FALSE, pending |-> pend, visited |-> 0, err |-> "Canceled"]
          /\ UNCHANGED <<listHead, listTail, listLen, nodePrev, nodeNext, workPrio, seen, inPending,
                         active, paused, incomplete, closed, emittedSeq, steps>>

\* Go: workspace/scanner.go:L278-L289 Close() releases active/paused cursors, clears seen and pending.
Close ==
    /\ ~closed
    /\ closed' = TRUE
    /\ listHead' = Nil
    /\ listTail' = Nil
    /\ listLen' = 0
    /\ nodePrev' = [d \in Dirs |-> Nil]
    /\ nodeNext' = [d \in Dirs |-> Nil]
    /\ seen' = [d \in Dirs |-> "ABSENT"]
    /\ inPending' = {}
    /\ active' = NoCursor
    /\ paused' = NoCursor
    /\ lastBatch' = [done |-> FALSE, complete |-> FALSE, pending |-> 0, visited |-> 0, err |-> "Closed"]
    /\ UNCHANGED <<workPrio, incomplete, emittedSeq, steps>>

\* Post-close idempotent Close(), Next(), or Prioritize() returning fs.ErrClosed leaves state unchanged.
ClosedOp ==
    /\ closed
    /\ UNCHANGED vars

Next ==
    \/ NextStep
    \/ CancelNext
    \/ Close
    \/ ClosedOp
    \/ \E d \in ValidDirs : Prioritize(d)

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

\* 1. Intrusive doubly-linked list integrity: listLen == Len(ListSeq), no cycles, no corruption,
\*    and NO active or paused directory ever resides inside s.pending!
IntrusiveListIntegrityInv ==
    /\ listLen = Len(ListSeq)
    /\ listLen >= 0
    /\ (listHead = Nil) <=> (listTail = Nil)
    /\ (listHead = Nil) <=> (listLen = 0)
    /\ Len(ListSeq) = Cardinality(Range(ListSeq))
    /\ active.present => ~SeqContains(ListSeq, active.dir)
    /\ paused.present => ~SeqContains(ListSeq, paused.dir)

\* 2. Every candidate file is emitted AT MOST ONCE (no duplicate emissions).
CandidatesUniqueInv ==
    Len(emittedSeq) = Cardinality(Range(emittedSeq))

\* 3. Sound completeness: whenever Complete=TRUE, EVERY expected file in the tree was discovered!
SoundCompletenessInv ==
    lastBatch.complete => (Range(emittedSeq) = ExpectedFiles)

\* 4. Close and cancellation safety: Close clears all cursors/pending; errors never report Complete=TRUE.
ClosedAndCanceledSafetyInv ==
    /\ closed => (listHead = Nil /\ listTail = Nil /\ listLen = 0 /\ ~active.present /\ ~paused.present /\ ~lastBatch.complete)
    /\ (lastBatch.err # Nil) => ~lastBatch.complete

=============================================================================
