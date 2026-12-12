---------------------- MODULE IndexSymbolQueryContext ----------------------
(*
 * High-fidelity interleaved TLA+ specification of index.SymbolsWithPrefixContext
 * executing concurrently with index mutations (Begin / Commit / Reuse / Remove).
 *
 * Go: index/query_context.go:L10-L135, index/query.go:L82-L156
 *
 * Scales symbolQueryBatch (128 -> BatchSize=2) so TLC exhaustively exercises
 * multi-batch lock release, mid-traversal scope mutation, scope recreation,
 * unrelated-scope mutation immunity, work budget exhaustion, context
 * cancellation at every yield point, and final generation re-validation.
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    URIs,          \* Ordered labels e.g. << "u1", "u2" >> as a set {"u1", "u2"}
    Scopes,        \* {"s1", "s2"}
    BatchSize,     \* 2 (scaled from 128)
    MaxGen,        \* 4
    QueryLimit,    \* 2
    QueryMaxWork   \* 4

Nil == "NIL"

\* Each fresh file has 0..2 symbols; each symbol has [id, keyPrefix, spanStart]
\* Ordered deterministically by (uri, spanStart, id).
URIOrder(u) == IF u = "u1" THEN 1 ELSE 2

DefLess(a, b) ==
    \/ URIOrder(a.uri) < URIOrder(b.uri)
    \/ (URIOrder(a.uri) = URIOrder(b.uri) /\ a.span < b.span)
    \/ (URIOrder(a.uri) = URIOrder(b.uri) /\ a.span = b.span /\ a.id < b.id)

\* Keep top-K smallest items (matching max-heap keepSymbol in index/query.go:L140-L153).
RECURSIVE InsertSorted(_, _)
InsertSorted(seq, item) ==
    IF Len(seq) = 0 THEN <<item>>
    ELSE IF DefLess(item, Head(seq)) THEN <<item>> \o seq
    ELSE <<Head(seq)>> \o InsertSorted(Tail(seq), item)

KeepTopK(kept, truncated, item, lim) ==
    LET sorted == InsertSorted(kept, item)
    IN IF Len(sorted) <= lim
       THEN [items |-> sorted, trunc |-> truncated]
       ELSE [items |-> SubSeq(sorted, 1, lim), trunc |-> TRUE]

\* Reference atomic snapshot of SymbolsWithPrefix(scope, prefix="p1", limit).
RECURSIVE CollectAllSyms(_, _, _, _)
CollectAllSyms(filesMap, orderSeq, idx, lim) ==
    IF idx > Len(orderSeq) THEN [items |-> <<>>, trunc |-> FALSE]
    ELSE LET u == orderSeq[idx]
             e == filesMap[u]
             rest == CollectAllSyms(filesMap, orderSeq, idx + 1, lim)
         IN IF e.pending THEN rest
            ELSE LET RECURSIVE FoldFile(_, _, _)
                     FoldFile(sIdx, accItems, accTrunc) ==
                         IF sIdx > Len(e.syms) THEN [items |-> accItems, trunc |-> accTrunc]
                         ELSE LET s == e.syms[sIdx]
                              IN IF s.pfx = "p1"
                                 THEN LET nxt == KeepTopK(accItems, accTrunc,
                                                    [uri |-> u, rev |-> e.rev, span |-> s.span, id |-> s.id], lim)
                                      IN FoldFile(sIdx + 1, nxt.items, nxt.trunc)
                                 ELSE FoldFile(sIdx + 1, accItems, accTrunc)
                 IN FoldFile(1, rest.items, rest.trunc)

\* Expected total work for scanning scope members + all fresh symbols (even non-matching prefix).
RECURSIVE TotalScopeWork(_, _, _)
TotalScopeWork(filesMap, orderSeq, idx) ==
    IF idx > Len(orderSeq) THEN 0
    ELSE LET u == orderSeq[idx]
             e == filesMap[u]
             fileCost == 1 + (IF e.pending THEN 0 ELSE Len(e.syms))
         IN fileCost + TotalScopeWork(filesMap, orderSeq, idx + 1)

SymSets ==
    {
        <<>>,
        <<[id |-> 1, pfx |-> "p1", span |-> 0], [id |-> 2, pfx |-> "p2", span |-> 1]>>,
        <<[id |-> 1, pfx |-> "p1", span |-> 1], [id |-> 2, pfx |-> "p1", span |-> 2]>>
    }

VARIABLES
    generation,
    files,        \* URI -> [scope, rev, pending, syms]
    scopes,       \* Scope -> [gen, order: Seq(URI), pending]
    \* Snapshot history at each global generation to assert exact snapshot equivalence
    snapFiles,    \* generation -> files snapshot
    snapScopes,   \* generation -> scopes snapshot
    \* Single concurrent SymbolsWithPrefixContext query coroutine state machine
    \* Go: index/query_context.go:L17-L86
    qPC,          \* "idle" | "wait_init_lock" | "loop" | "process_batch" | "sort" | "final_check" | "done"
    qScope,       \* queried scope ("s1")
    qCanceled,    \* whether ctx is canceled
    qSnapGen,     \* captured result.State.Generation (0 if scope absent at start)
    qSnapPending, \* captured result.State.Pending
    qMemberIdx,   \* index into scope.order (1..Len+1)
    qSymIdx,      \* -1 means file visit not yet charged; >=1 means next symbol index
    qWork,        \* result.Work
    qBatch,       \* batch extracted under RLock
    qKept,        \* kept top-K items outside lock
    qTrunc,       \* kept.Truncated
    qResult       \* [done, err, complete, truncated, work, items, gen]

vars == <<generation, files, scopes, snapFiles, snapScopes,
          qPC, qScope, qCanceled, qSnapGen, qSnapPending,
          qMemberIdx, qSymIdx, qWork, qBatch, qKept, qTrunc, qResult>>

ScopeUnchanged(sc, gen) ==
    \/ (sc \notin DOMAIN scopes /\ gen = 0)
    \/ (sc \in DOMAIN scopes /\ scopes[sc].gen = gen)

Init ==
    /\ generation = 1
    /\ files = [u \in {"u1", "u2"} |->
                  IF u = "u1"
                  THEN [scope |-> "s1", rev |-> 1, pending |-> FALSE,
                        syms |-> <<[id |-> 1, pfx |-> "p1", span |-> 0],
                                   [id |-> 2, pfx |-> "p2", span |-> 1]>>]
                  ELSE [scope |-> "s1", rev |-> 1, pending |-> FALSE,
                        syms |-> <<[id |-> 1, pfx |-> "p1", span |-> 0]>>]]
    /\ scopes = [s \in {"s1"} |-> [gen |-> 1, order |-> <<"u1", "u2">>, pending |-> 0]]
    /\ snapFiles = [g \in {1} |-> files]
    /\ snapScopes = [g \in {1} |-> scopes]
    /\ qPC = "wait_init_lock"
    /\ qScope = "s1"
    /\ qCanceled = FALSE
    /\ qSnapGen = 0
    /\ qSnapPending = 0
    /\ qMemberIdx = 1
    /\ qSymIdx = -1
    /\ qWork = 0
    /\ qBatch = <<>>
    /\ qKept = <<>>
    /\ qTrunc = FALSE
    /\ qResult = [done |-> FALSE, err |-> Nil, complete |-> FALSE, truncated |-> FALSE,
                  work |-> 0, items |-> <<>>, gen |-> 0]

\* -------- Concurrent Mutation Actions (Index Writer) --------

\* Toggle file pending (Begin) in its scope or migrate to other scope
MutateBegin(u, targetSc) ==
    /\ generation < MaxGen
    /\ LET nextGen == generation + 1
           exists == u \in DOMAIN files
           oldSc == IF exists THEN files[u].scope ELSE Nil
           oldPending == IF exists THEN files[u].pending ELSE FALSE
           oldRev == IF exists THEN files[u].rev ELSE 0
           oldSyms == IF exists THEN files[u].syms ELSE <<>>
           \* Update destination scope
           curDest == IF targetSc \in DOMAIN scopes
                      THEN scopes[targetSc]
                      ELSE [gen |-> 0, order |-> <<>>, pending |-> 0]
           destOrder == IF SeqContains(curDest.order, u) THEN curDest.order ELSE Append(curDest.order, u)
           destPending == IF exists /\ oldSc = targetSc /\ oldPending
                          THEN curDest.pending ELSE curDest.pending + 1
           sc1 == MapPut(scopes, targetSc, [gen |-> nextGen, order |-> destOrder, pending |-> destPending])
           \* If migrating away from oldSc, oldSc also bumps generation and stays pending
           sc2 == IF exists /\ oldSc # targetSc
                  THEN LET os == sc1[oldSc]
                       IN MapPut(sc1, oldSc, [os EXCEPT !.gen = nextGen,
                                              !.pending = IF oldPending THEN os.pending ELSE os.pending + 1])
                  ELSE sc1
           nextFiles == MapPut(files, u, [scope |-> targetSc, rev |-> oldRev + 1,
                                          pending |-> TRUE, syms |-> oldSyms])
       IN /\ generation' = nextGen
          /\ files' = nextFiles
          /\ scopes' = sc2
          /\ snapFiles' = MapPut(snapFiles, nextGen, nextFiles)
          /\ snapScopes' = MapPut(snapScopes, nextGen, sc2)
          /\ UNCHANGED <<qPC, qScope, qCanceled, qSnapGen, qSnapPending,
                         qMemberIdx, qSymIdx, qWork, qBatch, qKept, qTrunc, qResult>>

\* Commit fresh symbols to a pending file (or update in place)
MutateCommit(u, newSyms) ==
    /\ generation < MaxGen
    /\ u \in DOMAIN files
    /\ files[u].pending
    /\ LET nextGen == generation + 1
           e == files[u]
           sc == e.scope
           \* Detach u from any other scope where it was pending during migration
           scCleaned ==
               LET otherSc == {s \in DOMAIN scopes : s # sc /\ SeqContains(scopes[s].order, u)}
               IN IF otherSc = {} THEN scopes
                  ELSE LET os == CHOOSE s \in otherSc : TRUE
                           st == scopes[os]
                           ord == SeqRemoveFirst(st.order, u)
                       IN IF Len(ord) = 0 THEN MapDel(scopes, os)
                          ELSE MapPut(scopes, os, [gen |-> nextGen, order |-> ord, pending |-> st.pending - 1])
           dest == scCleaned[sc]
           scFinal == MapPut(scCleaned, sc, [dest EXCEPT !.gen = nextGen, !.pending = dest.pending - 1])
           nextFiles == MapPut(files, u, [e EXCEPT !.pending = FALSE, !.syms = newSyms])
       IN /\ generation' = nextGen
          /\ files' = nextFiles
          /\ scopes' = scFinal
          /\ snapFiles' = MapPut(snapFiles, nextGen, nextFiles)
          /\ snapScopes' = MapPut(snapScopes, nextGen, scFinal)
          /\ UNCHANGED <<qPC, qScope, qCanceled, qSnapGen, qSnapPending,
                         qMemberIdx, qSymIdx, qWork, qBatch, qKept, qTrunc, qResult>>

\* Remove a file from index (can delete an entire scope and allow later recreation)
MutateRemove(u) ==
    /\ generation < MaxGen
    /\ u \in DOMAIN files
    /\ LET nextGen == generation + 1
           e == files[u]
           remFrom(scMap, s) ==
               IF s \notin DOMAIN scMap \/ ~SeqContains(scMap[s].order, u) THEN scMap
               ELSE LET st == scMap[s]
                        ord == SeqRemoveFirst(st.order, u)
                    IN IF Len(ord) = 0 THEN MapDel(scMap, s)
                       ELSE MapPut(scMap, s, [gen |-> nextGen, order |-> ord,
                                              pending |-> IF e.pending THEN st.pending - 1 ELSE st.pending])
           sc1 == remFrom(scopes, "s1")
           sc2 == remFrom(sc1, "s2")
           nextFiles == MapDel(files, u)
       IN /\ generation' = nextGen
          /\ files' = nextFiles
          /\ scopes' = sc2
          /\ snapFiles' = MapPut(snapFiles, nextGen, nextFiles)
          /\ snapScopes' = MapPut(snapScopes, nextGen, sc2)
          /\ UNCHANGED <<qPC, qScope, qCanceled, qSnapGen, qSnapPending,
                         qMemberIdx, qSymIdx, qWork, qBatch, qKept, qTrunc, qResult>>

\* Non-deterministic context cancellation at any point
CancelQuery ==
    /\ ~qCanceled
    /\ qPC # "done"
    /\ qCanceled' = TRUE
    /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                   qPC, qScope, qSnapGen, qSnapPending, qMemberIdx, qSymIdx,
                   qWork, qBatch, qKept, qTrunc, qResult>>

\* -------- SymbolsWithPrefixContext Multi-Step State Machine --------

\* Step 1: Go index/query_context.go:L22-L29 (acquire RLock, snapshot State.Generation & head)
QueryInitLock ==
    /\ qPC = "wait_init_lock"
    /\ IF qCanceled THEN
           /\ qPC' = "done"
           /\ qResult' = [done |-> TRUE, err |-> "ErrCanceled", complete |-> FALSE,
                          truncated |-> FALSE, work |-> 0, items |-> <<>>, gen |-> 0]
           /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                          qScope, qCanceled, qSnapGen, qSnapPending, qMemberIdx, qSymIdx,
                          qWork, qBatch, qKept, qTrunc>>
       ELSE IF qScope \in DOMAIN scopes THEN
           /\ qSnapGen' = scopes[qScope].gen
           /\ qSnapPending' = scopes[qScope].pending
           /\ qMemberIdx' = 1
           /\ qSymIdx' = -1
           /\ qPC' = "loop"
           /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                          qScope, qCanceled, qWork, qBatch, qKept, qTrunc, qResult>>
       ELSE
           \* Unknown/empty scope: Generation = 0, cursor.member = nil -> straight to final_check
           /\ qSnapGen' = 0
           /\ qSnapPending' = 0
           /\ qMemberIdx' = 1
           /\ qSymIdx' = -1
           /\ qPC' = "final_check"
           /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                          qScope, qCanceled, qWork, qBatch, qKept, qTrunc, qResult>>

\* Helper: Go index/query_context.go:L116-L134 bounded symbolBatch extraction under RLock
RECURSIVE ExtractBatch(_, _, _, _, _, _, _)
ExtractBatch(ord, fMap, mIdx, sIdx, used, budget, acc) ==
    IF mIdx > Len(ord) \/ used >= BatchSize
    THEN [err |-> Nil, used |-> used, mIdx |-> mIdx, sIdx |-> sIdx, items |-> acc]
    ELSE IF used = budget
    THEN [err |-> "ErrQueryBudget", used |-> used, mIdx |-> mIdx, sIdx |-> sIdx, items |-> <<>>]
    ELSE LET u == ord[mIdx]
             e == fMap[u]
         IN IF sIdx = -1 THEN
                \* File visit costs 1 even if pending or symbol-free
                IF e.pending \/ Len(e.syms) = 0
                THEN ExtractBatch(ord, fMap, mIdx + 1, -1, used + 1, budget, acc)
                ELSE ExtractBatch(ord, fMap, mIdx, 1, used + 1, budget, acc)
            ELSE
                LET sym == e.syms[sIdx]
                    item == [uri |-> u, rev |-> e.rev, span |-> sym.span, id |-> sym.id, pfx |-> sym.pfx]
                    nxtAcc == Append(acc, item)
                IN IF sIdx = Len(e.syms)
                   THEN ExtractBatch(ord, fMap, mIdx + 1, -1, used + 1, budget, nxtAcc)
                   ELSE ExtractBatch(ord, fMap, mIdx, sIdx + 1, used + 1, budget, nxtAcc)

\* Step 2: Go index/query_context.go:L34-L38 & L108-L135 symbolBatch (RLock -> check gen -> extract <= BatchSize -> RUnlock)
QueryFetchBatch ==
    /\ qPC = "loop"
    /\ IF qCanceled THEN
           /\ qPC' = "done"
           /\ qResult' = [done |-> TRUE, err |-> "ErrCanceled", complete |-> FALSE,
                          truncated |-> FALSE, work |-> qWork, items |-> <<>>, gen |-> qSnapGen]
           /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                          qScope, qCanceled, qSnapGen, qSnapPending, qMemberIdx, qSymIdx,
                          qWork, qBatch, qKept, qTrunc>>
       ELSE IF ~ScopeUnchanged(qScope, qSnapGen) THEN
           /\ qPC' = "done"
           /\ qResult' = [done |-> TRUE, err |-> "ErrQueryChanged", complete |-> FALSE,
                          truncated |-> FALSE, work |-> qWork, items |-> <<>>, gen |-> qSnapGen]
           /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                          qScope, qCanceled, qSnapGen, qSnapPending, qMemberIdx, qSymIdx,
                          qWork, qBatch, qKept, qTrunc>>
       ELSE
           LET ord == scopes[qScope].order
           IN IF qMemberIdx > Len(ord) THEN
                  /\ qPC' = "final_check"
                  /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                                 qScope, qCanceled, qSnapGen, qSnapPending, qMemberIdx, qSymIdx,
                                 qWork, qBatch, qKept, qTrunc, qResult>>
              ELSE
                  LET res == ExtractBatch(ord, files, qMemberIdx, qSymIdx, 0, QueryMaxWork - qWork, <<>>)
                  IN IF res.err # Nil THEN
                         /\ qWork' = qWork + res.used
                         /\ qPC' = "done"
                         /\ qResult' = [done |-> TRUE, err |-> res.err, complete |-> FALSE,
                                        truncated |-> FALSE, work |-> qWork + res.used,
                                        items |-> <<>>, gen |-> qSnapGen]
                         /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                                        qScope, qCanceled, qSnapGen, qSnapPending, qMemberIdx, qSymIdx,
                                        qBatch, qKept, qTrunc>>
                     ELSE
                         /\ qWork' = qWork + res.used
                         /\ qMemberIdx' = res.mIdx
                         /\ qSymIdx' = res.sIdx
                         /\ qBatch' = res.items
                         /\ qPC' = "process_batch"
                         /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                                        qScope, qCanceled, qSnapGen, qSnapPending, qKept, qTrunc, qResult>>

\* Step 3: Go index/query_context.go:L39-L55 process extracted batch OUTSIDE lock
QueryProcessBatch ==
    /\ qPC = "process_batch"
    /\ IF qCanceled THEN
           /\ qPC' = "done"
           /\ qResult' = [done |-> TRUE, err |-> "ErrCanceled", complete |-> FALSE,
                          truncated |-> FALSE, work |-> qWork, items |-> <<>>, gen |-> qSnapGen]
           /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                          qScope, qCanceled, qSnapGen, qSnapPending, qMemberIdx, qSymIdx,
                          qWork, qBatch, qKept, qTrunc>>
       ELSE IF Len(qBatch) = 0 THEN
           /\ qPC' = "loop"
           /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                          qScope, qCanceled, qSnapGen, qSnapPending, qMemberIdx, qSymIdx,
                          qWork, qBatch, qKept, qTrunc, qResult>>
       ELSE
           LET it == Head(qBatch)
               nxt == IF it.pfx = "p1"
                      THEN KeepTopK(qKept, qTrunc,
                                    [uri |-> it.uri, rev |-> it.rev, span |-> it.span, id |-> it.id],
                                    QueryLimit)
                      ELSE [items |-> qKept, trunc |-> qTrunc]
           IN /\ qKept' = nxt.items
              /\ qTrunc' = nxt.trunc
              /\ qBatch' = Tail(qBatch)
              /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                             qPC, qScope, qCanceled, qSnapGen, qSnapPending,
                             qMemberIdx, qSymIdx, qWork, qResult>>

\* Step 4: Go index/query_context.go:L73-L85 final RLock generation validation fence
QueryFinalCheck ==
    /\ qPC = "final_check"
    /\ IF qCanceled THEN
           /\ qPC' = "done"
           /\ qResult' = [done |-> TRUE, err |-> "ErrCanceled", complete |-> FALSE,
                          truncated |-> FALSE, work |-> qWork, items |-> <<>>, gen |-> qSnapGen]
           /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                          qScope, qCanceled, qSnapGen, qSnapPending, qMemberIdx, qSymIdx,
                          qWork, qBatch, qKept, qTrunc>>
       ELSE IF ~ScopeUnchanged(qScope, qSnapGen) THEN
           /\ qPC' = "done"
           /\ qResult' = [done |-> TRUE, err |-> "ErrQueryChanged", complete |-> FALSE,
                          truncated |-> FALSE, work |-> qWork, items |-> <<>>, gen |-> qSnapGen]
           /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                          qScope, qCanceled, qSnapGen, qSnapPending, qMemberIdx, qSymIdx,
                          qWork, qBatch, qKept, qTrunc>>
       ELSE
           /\ qPC' = "done"
           /\ qResult' = [done |-> TRUE, err |-> Nil, complete |-> TRUE,
                          truncated |-> qTrunc, work |-> qWork, items |-> qKept, gen |-> qSnapGen]
           /\ UNCHANGED <<generation, files, scopes, snapFiles, snapScopes,
                          qScope, qCanceled, qSnapGen, qSnapPending, qMemberIdx, qSymIdx,
                          qWork, qBatch, qKept, qTrunc>>

Next ==
    \/ QueryInitLock
    \/ QueryFetchBatch
    \/ QueryProcessBatch
    \/ QueryFinalCheck
    \/ CancelQuery
    \/ \E u \in URIs, sc \in Scopes : MutateBegin(u, sc)
    \/ \E u \in URIs, ss \in SymSets : MutateCommit(u, ss)
    \/ \E u \in URIs : MutateRemove(u)

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

\* 1. Work never exceeds maxWork.
WorkBoundedInv == qWork <= QueryMaxWork /\ qResult.work <= QueryMaxWork

\* 2. Any failed query returns Complete=FALSE and Items=<<>>.
ErrorDiscardsPartialInv ==
    (qResult.done /\ qResult.err # Nil) => (~qResult.complete /\ qResult.items = <<>>)

\* 3. Snapshot isolation: every Complete=TRUE query matches the EXACT atomic
\*    top-K symbols and total work of the captured scope generation (no mixed generation!).
NoMixedGenerationInv ==
    (qResult.done /\ qResult.complete) =>
        /\ qResult.err = Nil
        /\ IF qResult.gen = 0 THEN
               /\ qResult.items = <<>>
               /\ qResult.work = 0
               /\ ~qResult.truncated
           ELSE
               LET fAtGen == snapFiles[qResult.gen]
                   scAtGen == snapScopes[qResult.gen][qScope]
                   expected == CollectAllSyms(fAtGen, scAtGen.order, 1, QueryLimit)
                   expWork == TotalScopeWork(fAtGen, scAtGen.order, 1)
               IN /\ qResult.items = expected.items
                  /\ qResult.truncated = expected.trunc
                  /\ qResult.work = expWork

=============================================================================
