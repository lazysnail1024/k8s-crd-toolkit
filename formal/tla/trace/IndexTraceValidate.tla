------------------------- MODULE IndexTraceValidate -------------------------
(*
 * Trace validation specification checking real Go `index.Index` NDJSON traces
 * emitted by formal/tla/trace_conformance_test.go against our TLA+ model of
 * index lifecycle, tickets, scope membership, pending counts, and budgets.
 *)
EXTENDS Integers, Sequences, FiniteSets, Json, IOUtils, ToolkitCommon

Trace == ndJsonDeserialize(IOEnv.TRACE_PATH)

Nil == "NIL"
NoData == [present |-> FALSE]

VARIABLES
    pc,            \* 1..(Len(Trace) + 1)
    generation,
    files,         \* Map URI -> [scope, revision, serial, hasData, dataScope, symCount, useCount, dataBytes]
    scopes,        \* Map Scope -> [order: Seq(URI), pendingSet: SUBSET URI]
    symbolsCount,
    usesCount,
    stringsCount,
    mismatch       \* Ghost flag: becomes TRUE on ANY divergence between Go trace and TLA+ model!

vars == <<pc, generation, files, scopes, symbolsCount, usesCount, stringsCount, mismatch>>

AttachSc(scMap, sc, uri, isPend) ==
    LET cur == IF sc \in DOMAIN scMap THEN scMap[sc] ELSE [order |-> <<>>, pendingSet |-> {}]
        ord == IF SeqContains(cur.order, uri) THEN cur.order ELSE Append(cur.order, uri)
        ps  == IF isPend THEN cur.pendingSet \cup {uri} ELSE cur.pendingSet \ {uri}
    IN MapPut(scMap, sc, [order |-> ord, pendingSet |-> ps])

DetachSc(scMap, sc, uri) ==
    IF sc \notin DOMAIN scMap \/ ~SeqContains(scMap[sc].order, uri) THEN scMap
    ELSE LET cur == scMap[sc]
             ord == SeqRemoveFirst(cur.order, uri)
             ps  == cur.pendingSet \ {uri}
         IN IF Len(ord) = 0 THEN MapDel(scMap, sc)
            ELSE MapPut(scMap, sc, [order |-> ord, pendingSet |-> ps])

Init ==
    /\ pc = 1
    /\ generation = 0
    /\ files = [u \in {} |-> NoData]
    /\ scopes = [s \in {} |-> NoData]
    /\ symbolsCount = 0
    /\ usesCount = 0
    /\ stringsCount = 0
    /\ mismatch = FALSE

Step ==
    /\ pc <= Len(Trace)
    /\ LET ev == Trace[pc]
           op == ev.op
       IN IF op = "begin" THEN
              IF ~ev.ok THEN
                  \* On failed Begin, Go state must remain completely unchanged!
                  /\ mismatch' = (mismatch \/ ev.gen # generation \/ ev.files # Cardinality(DOMAIN files))
                  /\ pc' = pc + 1
                  /\ UNCHANGED <<generation, files, scopes, symbolsCount, usesCount, stringsCount>>
              ELSE
                  LET uri == ev.uri
                      sc == ev.scope
                      rev == ev.rev
                      uriLen == ev.uriLen
                      scLen == ev.scopeLen
                      hasE == uri \in DOMAIN files
                      old == IF hasE THEN files[uri] ELSE [scope |-> Nil, revision |-> 0, serial |-> 0, hasData |-> FALSE, dataScope |-> Nil, symCount |-> 0, useCount |-> 0, dataBytes |-> 0]
                      nextGen == generation + 1
                      sc1 == IF hasE /\ old.scope # sc /\ (~old.hasData \/ old.dataScope # old.scope)
                             THEN DetachSc(scopes, old.scope, uri) ELSE scopes
                      sc2 == AttachSc(sc1, sc, uri, TRUE)
                      sc3 == IF old.hasData /\ old.dataScope # sc THEN AttachSc(sc2, old.dataScope, uri, TRUE) ELSE sc2
                      newE == [scope |-> sc, revision |-> rev, serial |-> nextGen,
                               hasData |-> old.hasData, dataScope |-> old.dataScope,
                               symCount |-> old.symCount, useCount |-> old.useCount, dataBytes |-> old.dataBytes]
                      newFiles == MapPut(files, uri, newE)
                      newStrs == (IF hasE THEN stringsCount - ev.oldScopeLen ELSE stringsCount + uriLen) + scLen
                      scPend == IF sc \in DOMAIN sc3 THEN Cardinality(sc3[sc].pendingSet) ELSE 0
                      okMatch ==
                          /\ ev.gen = nextGen
                          /\ ev.files = Cardinality(DOMAIN newFiles)
                          /\ ev.scopePending = scPend
                  IN /\ generation' = nextGen
                     /\ files' = newFiles
                     /\ scopes' = sc3
                     /\ stringsCount' = newStrs
                     /\ mismatch' = (mismatch \/ ~okMatch)
                     /\ pc' = pc + 1
                     /\ UNCHANGED <<symbolsCount, usesCount>>
          ELSE IF op = "commit" THEN
              IF ~ev.ok THEN
                  /\ mismatch' = (mismatch \/ ev.gen # generation \/ ev.files # Cardinality(DOMAIN files))
                  /\ pc' = pc + 1
                  /\ UNCHANGED <<generation, files, scopes, symbolsCount, usesCount, stringsCount>>
              ELSE
                  LET uri == ev.uri
                      hasE == uri \in DOMAIN files
                      old == files[uri]
                      nextGen == generation + 1
                      sc1 == IF old.hasData /\ old.dataScope # old.scope THEN DetachSc(scopes, old.dataScope, uri) ELSE scopes
                      sc2 == AttachSc(sc1, old.scope, uri, FALSE)
                      newSyms == (IF old.hasData THEN symbolsCount - old.symCount ELSE symbolsCount) + ev.symCount
                      newUses == (IF old.hasData THEN usesCount - old.useCount ELSE usesCount) + ev.useCount
                      newStrs == (IF old.hasData THEN stringsCount - old.dataBytes ELSE stringsCount) + ev.dataBytes
                      newE == [scope |-> old.scope, revision |-> old.revision, serial |-> 0,
                               hasData |-> TRUE, dataScope |-> old.scope,
                               symCount |-> ev.symCount, useCount |-> ev.useCount, dataBytes |-> ev.dataBytes]
                      newFiles == MapPut(files, uri, newE)
                      scPend == IF old.scope \in DOMAIN sc2 THEN Cardinality(sc2[old.scope].pendingSet) ELSE 0
                      okMatch ==
                          /\ hasE
                          /\ old.serial # 0
                          /\ ev.gen = nextGen
                          /\ ev.files = Cardinality(DOMAIN newFiles)
                          /\ ev.scopePending = scPend
                  IN /\ generation' = nextGen
                     /\ files' = newFiles
                     /\ scopes' = sc2
                     /\ symbolsCount' = newSyms
                     /\ usesCount' = newUses
                     /\ stringsCount' = newStrs
                     /\ mismatch' = (mismatch \/ ~okMatch)
                     /\ pc' = pc + 1
          ELSE IF op = "reuse" THEN
              IF ~ev.ok THEN
                  /\ mismatch' = (mismatch \/ ev.gen # generation)
                  /\ pc' = pc + 1
                  /\ UNCHANGED <<generation, files, scopes, symbolsCount, usesCount, stringsCount>>
              ELSE
                  LET uri == ev.uri
                      old == files[uri]
                      nextGen == generation + 1
                      sc2 == AttachSc(scopes, old.scope, uri, FALSE)
                      newFiles == MapPut(files, uri, [old EXCEPT !.serial = 0])
                      scPend == IF old.scope \in DOMAIN sc2 THEN Cardinality(sc2[old.scope].pendingSet) ELSE 0
                      okMatch ==
                          /\ uri \in DOMAIN files
                          /\ old.serial # 0
                          /\ old.hasData /\ old.dataScope = old.scope
                          /\ ev.gen = nextGen
                          /\ ev.scopePending = scPend
                  IN /\ generation' = nextGen
                     /\ files' = newFiles
                     /\ scopes' = sc2
                     /\ mismatch' = (mismatch \/ ~okMatch)
                     /\ pc' = pc + 1
                     /\ UNCHANGED <<symbolsCount, usesCount, stringsCount>>
          ELSE IF op = "remove" THEN
              IF ev.uri \notin DOMAIN files THEN
                  /\ mismatch' = (mismatch \/ ev.gen # generation \/ ev.files # Cardinality(DOMAIN files))
                  /\ pc' = pc + 1
                  /\ UNCHANGED <<generation, files, scopes, symbolsCount, usesCount, stringsCount>>
              ELSE
                  LET uri == ev.uri
                      old == files[uri]
                      nextGen == generation + 1
                      sc1 == IF old.hasData /\ old.dataScope # old.scope THEN DetachSc(scopes, old.dataScope, uri) ELSE scopes
                      sc2 == DetachSc(sc1, old.scope, uri)
                      newFiles == MapDel(files, uri)
                      newSyms == IF old.hasData THEN symbolsCount - old.symCount ELSE symbolsCount
                      newUses == IF old.hasData THEN usesCount - old.useCount ELSE usesCount
                      newStrs == (IF old.hasData THEN stringsCount - old.dataBytes ELSE stringsCount) - (ev.uriLen + ev.oldScopeLen)
                      okMatch ==
                          /\ ev.gen = nextGen
                          /\ ev.files = Cardinality(DOMAIN newFiles)
                  IN /\ generation' = nextGen
                     /\ files' = newFiles
                     /\ scopes' = sc2
                     /\ symbolsCount' = newSyms
                     /\ usesCount' = newUses
                     /\ stringsCount' = newStrs
                     /\ mismatch' = (mismatch \/ ~okMatch)
                     /\ pc' = pc + 1
          ELSE
              /\ mismatch' = TRUE
              /\ pc' = pc + 1
              /\ UNCHANGED <<generation, files, scopes, symbolsCount, usesCount, stringsCount>>

Done == pc > Len(Trace) /\ UNCHANGED vars

Next == Step \/ Done

Spec == Init /\ [][Next]_vars

TraceConformsInv == ~mismatch

=============================================================================
