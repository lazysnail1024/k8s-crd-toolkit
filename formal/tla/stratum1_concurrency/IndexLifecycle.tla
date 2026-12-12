--------------------------- MODULE IndexLifecycle ---------------------------
(*
 * High-fidelity TLA+ specification of package index:
 *   - Go: index/types.go, index/facts.go, index/index.go, index/query.go
 *
 * Models exact admission checks, single-use tickets, cross-scope migrations,
 * abandoned intermediate scopes, byte/symbol/reference capacity accounting,
 * generation exhaustion, semantic equality (ignoring spans and slice order,
 * preserving reference/dependency multiset counts), Reuse, and Remove.
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    URIs,          \* e.g. {"u1", "u2"}
    Scopes,        \* e.g. {"s1", "s2", "s3"}
    Keys,          \* e.g. {"k1", "k2"}
    SymIDs,        \* e.g. {"id1", "id2"}
    Digests,       \* e.g. {0, 1}
    MaxRev,        \* e.g. 1 (tests rev 0->1 and stale rev 0 < 1)
    MaxGen,        \* e.g. 5 (also exercises generation exhaustion)
    LimFiles,      \* e.g. 2
    LimSymbols,    \* e.g. 3
    LimRefs,       \* e.g. 3
    LimBytes,      \* e.g. 16
    URILen,        \* function [URIs -> Nat]
    ScopeLen       \* function [Scopes -> Nat]

Nil == "NIL"
NoData == [present |-> FALSE]
SomeData(sc, f, b) == [present |-> TRUE, scope |-> sc, facts |-> f, bytes |-> b]
OwnerSelf == "SELF"
OwnerForeign == "FOREIGN"

DefaultURILen == [u \in URIs |-> 2]
DefaultScopeLen == [s \in Scopes |-> IF s = "s3" THEN 3 ELSE 2]

\* Representative Fact universe exercising:
\* empty facts, span-only shift, digest-only shift, cross-file ref/dep links,
\* capacity-limit overflow, and invalid facts.
FactCatalog ==
    {
        \* Empty facts (valid)
        [digest |-> 0, syms |-> <<>>, refs |-> <<>>, deps |-> <<>>, valid |-> TRUE],
        \* One symbol k1 at span 0, digest 0
        [digest |-> 0, syms |-> <<[id |-> "id1", key |-> "k1", name |-> "a", span |-> 0]>>,
         refs |-> <<>>, deps |-> <<>>, valid |-> TRUE],
        \* Position-only shift of same symbol (span 1, same digest/id/key/name -> SemanticChanged=FALSE)
        [digest |-> 0, syms |-> <<[id |-> "id1", key |-> "k1", name |-> "a", span |-> 1]>>,
         refs |-> <<>>, deps |-> <<>>, valid |-> TRUE],
        \* Semantic digest change only (digest 1, same symbol -> SemanticChanged=TRUE)
        [digest |-> 1, syms |-> <<[id |-> "id1", key |-> "k1", name |-> "a", span |-> 0]>>,
         refs |-> <<>>, deps |-> <<>>, valid |-> TRUE],
        \* Symbol k2 + reference to k1 + dependency on k1 (exercises definitions, dependents, affected)
        [digest |-> 0, syms |-> <<[id |-> "id1", key |-> "k2", name |-> "b", span |-> 0]>>,
         refs |-> <<"k1">>, deps |-> <<"k1">>, valid |-> TRUE],
        \* Two symbols + ref (exceeds tight LimSymbols/LimBytes under multiple files)
        [digest |-> 0,
         syms |-> <<[id |-> "id1", key |-> "k1", name |-> "a", span |-> 0],
                    [id |-> "id2", key |-> "k2", name |-> "b", span |-> 1]>>,
         refs |-> <<"k2">>, deps |-> <<>>, valid |-> TRUE],
        \* Invalid facts (e.g. duplicate symbol ID or invalid span)
        [digest |-> 0, syms |-> <<[id |-> "id1", key |-> "k1", name |-> "a", span |-> 0]>>,
         refs |-> <<>>, deps |-> <<>>, valid |-> FALSE]
    }

\* Go: index/facts.go:L10
UseCount(f) == Len(f.refs) + Len(f.deps)

\* Go: index/facts.go:L13-L38
\* Supports explicit exact byte length (f.bytes) from real Go traces while keeping
\* the compact formula for model checking FactCatalog.
FactBytes(f) ==
    IF "bytes" \in DOMAIN f THEN f.bytes
    ELSE 4 * Len(f.syms) + 2 * Len(f.refs) + 2 * Len(f.deps)

\* Go: index/facts.go:L108-L134
NormSym(s) == [id |-> s.id, key |-> s.key, name |-> s.name,
               kind |-> IF "kind" \in DOMAIN s THEN s.kind ELSE ""]
NormSyms(seq) == [i \in 1..Len(seq) |-> NormSym(seq[i])]

SameMeaning(a, b) ==
    /\ a.digest = b.digest
    /\ Len(a.syms) = Len(b.syms)
    /\ Len(a.refs) = Len(b.refs)
    /\ Len(a.deps) = Len(b.deps)
    /\ SameBag(NormSyms(a.syms), NormSyms(b.syms))
    /\ SameBag(a.refs, b.refs)
    /\ SameBag(a.deps, b.deps)

SymKeys(f) == {f.syms[i].key : i \in 1..Len(f.syms)}
DepKeys(f) == Range(f.refs) \cup Range(f.deps)

VARIABLES
    generation,      \* uint64 in 0..MaxGen
    files,           \* Map URI -> [uri, scope, revision, serial, data: NoData | SomeData]
    scopes,          \* Map Scope -> [generation, order: Seq(URI), pendingSet: SUBSET URI, pending: Nat]
    definitions,     \* Map <<Scope, Key>> -> SUBSET URI
    dependencies,    \* Map <<Scope, Key>> -> SUBSET URI
    symbolsCount,    \* i.symbols
    usesCount,       \* i.uses
    stringsCount,    \* i.strings
    changeErrFlag    \* Ghost detector: TRUE iff any Commit/Reuse/Remove violates Change contract

vars == <<generation, files, scopes, definitions, dependencies,
          symbolsCount, usesCount, stringsCount, changeErrFlag>>

\* Helper: Go index/index.go:L181-L206 attach(scope, uri, pending)
AttachScope(scMap, sc, uri, isPending, gen) ==
    LET cur == IF sc \in DOMAIN scMap
               THEN scMap[sc]
               ELSE [generation |-> 0, order |-> <<>>, pendingSet |-> {}, pending |-> 0]
        newOrder == IF SeqContains(cur.order, uri) THEN cur.order ELSE Append(cur.order, uri)
        wasPending == uri \in cur.pendingSet
        newPendingSet == IF isPending THEN cur.pendingSet \cup {uri} ELSE cur.pendingSet \ {uri}
        newPending == IF wasPending = isPending THEN cur.pending
                      ELSE IF isPending THEN cur.pending + 1 ELSE cur.pending - 1
    IN MapPut(scMap, sc, [generation |-> gen, order |-> newOrder,
                          pendingSet |-> newPendingSet, pending |-> newPending])

\* Helper: Go index/index.go:L207-L230 detach(scope, uri)
DetachScope(scMap, sc, uri, gen) ==
    IF sc \notin DOMAIN scMap \/ ~SeqContains(scMap[sc].order, uri) THEN scMap
    ELSE LET cur == scMap[sc]
             newOrder == SeqRemoveFirst(cur.order, uri)
             newPendingSet == cur.pendingSet \ {uri}
             newPending == IF uri \in cur.pendingSet THEN cur.pending - 1 ELSE cur.pending
         IN IF Len(newOrder) = 0 THEN MapDel(scMap, sc)
            ELSE MapPut(scMap, sc, [generation |-> gen, order |-> newOrder,
                                    pendingSet |-> newPendingSet, pending |-> newPending])

\* Helper: Go index/index.go:L231-L252 updateLinks
AddLinks(tbl, sc, uri, ks) ==
    [p \in (DOMAIN tbl \cup {<<sc, k>> : k \in ks}) |->
        IF p[1] = sc /\ p[2] \in ks
        THEN (IF p \in DOMAIN tbl THEN tbl[p] ELSE {}) \cup {uri}
        ELSE tbl[p]]

DelLinks(tbl, sc, uri, ks) ==
    LET rem(p) == IF p[1] = sc /\ p[2] \in ks THEN tbl[p] \ {uri} ELSE tbl[p]
        keep == {p \in DOMAIN tbl : rem(p) # {}}
    IN [p \in keep |-> rem(p)]

\* Helper: Go index/index.go:L263-L271 affected(data, result)
AffectedByData(depsTbl, sc, f) ==
    UNION {IF <<sc, k>> \in DOMAIN depsTbl THEN depsTbl[<<sc, k>>] ELSE {} : k \in SymKeys(f)}

\* Helper: Go index/facts.go:L39-L45 fits(old, f, bytes)
Fits(oldData, f, totalBytes) ==
    LET syms == IF ~oldData.present THEN symbolsCount ELSE symbolsCount - Len(oldData.facts.syms)
        uses == IF ~oldData.present THEN usesCount ELSE usesCount - UseCount(oldData.facts)
        strs == IF ~oldData.present THEN stringsCount ELSE stringsCount - oldData.bytes
    IN /\ Len(f.syms) <= LimSymbols - syms
       /\ UseCount(f) <= LimRefs - uses
       /\ totalBytes <= LimBytes - strs

\* All candidate tickets (valid, stale, zero, and foreign) tested without state-space history blowup
CandidateTickets ==
    {[owner |-> OwnerSelf, uri |-> u, serial |-> s] : u \in URIs, s \in 0..generation}
    \cup {[owner |-> Nil, uri |-> "", serial |-> 0],
          [owner |-> OwnerForeign, uri |-> CHOOSE u \in URIs : TRUE, serial |-> 1]}

Init ==
    /\ generation = 0
    /\ files = [u \in {} |-> NoData]
    /\ scopes = [s \in {} |-> NoData]
    /\ definitions = [p \in {} |-> {}]
    /\ dependencies = [p \in {} |-> {}]
    /\ symbolsCount = 0
    /\ usesCount = 0
    /\ stringsCount = 0
    /\ changeErrFlag = FALSE

\* Pure authoritative transition evaluators shared with trace/IndexTraceValidate.tla via INSTANCE.

\* Go: index/index.go:L61-L98 Begin(uri, scope, revision)
EvalBegin(uri, sc, rev) ==
    LET hasEntry == uri \in DOMAIN files
        e == IF hasEntry THEN files[uri] ELSE [uri |-> Nil, scope |-> Nil, revision |-> 0, serial |-> 0, data |-> NoData]
        revOK == ~hasEntry \/ rev >= e.revision
        baseBytes == IF ~hasEntry THEN stringsCount + URILen[uri] ELSE stringsCount - ScopeLen[e.scope]
        fileCapOK == hasEntry \/ (Cardinality(DOMAIN files) < LimFiles /\ URILen[uri] <= LimBytes - stringsCount)
        scopeCapOK == ScopeLen[sc] <= LimBytes - baseBytes
        genOK == generation < MaxGen
    IN IF ~revOK THEN
           [ok |-> FALSE, errKind |-> "ErrStale", serial |-> 0,
            generation |-> generation, files |-> files, scopes |-> scopes, stringsCount |-> stringsCount]
       ELSE IF ~fileCapOK \/ ~scopeCapOK THEN
           [ok |-> FALSE, errKind |-> "ErrLimit", serial |-> 0,
            generation |-> generation, files |-> files, scopes |-> scopes, stringsCount |-> stringsCount]
       ELSE IF ~genOK THEN
           [ok |-> FALSE, errKind |-> "ErrGen", serial |-> 0,
            generation |-> generation, files |-> files, scopes |-> scopes, stringsCount |-> stringsCount]
       ELSE
           LET nextGen == generation + 1
               oldData == IF hasEntry THEN e.data ELSE NoData
               scAfterDetach ==
                   IF hasEntry /\ e.scope # sc /\ (~oldData.present \/ oldData.scope # e.scope)
                   THEN DetachScope(scopes, e.scope, uri, nextGen)
                   ELSE scopes
               newEntry == [uri |-> uri, scope |-> sc, revision |-> rev,
                            serial |-> nextGen, data |-> oldData]
               scAfterDest == AttachScope(scAfterDetach, sc, uri, TRUE, nextGen)
               scFinal == IF oldData.present /\ oldData.scope # sc
                          THEN AttachScope(scAfterDest, oldData.scope, uri, TRUE, nextGen)
                          ELSE scAfterDest
           IN [ok |-> TRUE, errKind |-> Nil, serial |-> nextGen,
               generation |-> nextGen, files |-> MapPut(files, uri, newEntry),
               scopes |-> scFinal, stringsCount |-> baseBytes + ScopeLen[sc]]

Begin(uri, sc, rev) ==
    LET res == EvalBegin(uri, sc, rev)
    IN IF ~res.ok THEN UNCHANGED vars
       ELSE /\ generation' = res.generation
            /\ files' = res.files
            /\ scopes' = res.scopes
            /\ stringsCount' = res.stringsCount
            /\ UNCHANGED <<definitions, dependencies, symbolsCount, usesCount, changeErrFlag>>

\* Go: index/index.go:L99-L131 Commit(ticket, facts)
EvalCommit(t, f) ==
    LET validTicket ==
            /\ t.owner = OwnerSelf
            /\ t.uri \in DOMAIN files
            /\ files[t.uri].serial # 0
            /\ files[t.uri].serial = t.serial
        noChange(ek) ==
            [ok |-> FALSE, errKind |-> ek, generation |-> generation, files |-> files,
             scopes |-> scopes, definitions |-> definitions, dependencies |-> dependencies,
             symbolsCount |-> symbolsCount, usesCount |-> usesCount, stringsCount |-> stringsCount,
             semanticChanged |-> FALSE, affected |-> {}, contractOK |-> TRUE]
    IN IF ~validTicket THEN noChange("ErrStale")
       ELSE
           LET e == files[t.uri]
               fBytes == FactBytes(f)
               measureOK == Len(f.syms) <= LimSymbols /\ UseCount(f) <= LimRefs /\ fBytes <= LimBytes
               fitsOK == ScopeLen[e.scope] <= LimBytes - fBytes /\ Fits(e.data, f, fBytes + ScopeLen[e.scope])
               genOK == generation < MaxGen
           IN IF ~measureOK THEN noChange("ErrLimit")
              ELSE IF ~f.valid THEN noChange("ErrInvalid")
              ELSE IF ~fitsOK THEN noChange("ErrLimit")
              ELSE IF ~genOK THEN noChange("ErrGen")
              ELSE
                  LET nextGen == generation + 1
                      storedBytes == fBytes + ScopeLen[e.scope]
                      changed == (~e.data.present) \/ (e.data.scope # e.scope) \/ ~SameMeaning(e.data.facts, f)
                      affOld == IF changed /\ e.data.present
                                THEN AffectedByData(dependencies, e.data.scope, e.data.facts)
                                ELSE {}
                      affNew == IF changed
                                THEN AffectedByData(dependencies, e.scope, f)
                                ELSE {}
                      affected == {e.uri} \cup affOld \cup affNew
                      contractOK == (e.uri \in affected) /\ (~changed => affected = {e.uri})
                      defsAfterForget == IF e.data.present THEN DelLinks(definitions, e.data.scope, e.uri, SymKeys(e.data.facts)) ELSE definitions
                      depsAfterForget == IF e.data.present THEN DelLinks(dependencies, e.data.scope, e.uri, DepKeys(e.data.facts)) ELSE dependencies
                      scAfterForget == IF e.data.present /\ e.data.scope # e.scope
                                       THEN DetachScope(scopes, e.data.scope, e.uri, nextGen)
                                       ELSE scopes
                      symsBase == IF e.data.present THEN symbolsCount - Len(e.data.facts.syms) ELSE symbolsCount
                      usesBase == IF e.data.present THEN usesCount - UseCount(e.data.facts) ELSE usesCount
                      strsBase == IF e.data.present THEN stringsCount - e.data.bytes ELSE stringsCount
                      newData == SomeData(e.scope, f, storedBytes)
                      newEntry == [e EXCEPT !.data = newData, !.serial = 0]
                  IN [ok |-> TRUE, errKind |-> Nil, generation |-> nextGen,
                      files |-> MapPut(files, e.uri, newEntry),
                      scopes |-> AttachScope(scAfterForget, e.scope, e.uri, FALSE, nextGen),
                      definitions |-> AddLinks(defsAfterForget, e.scope, e.uri, SymKeys(f)),
                      dependencies |-> AddLinks(depsAfterForget, e.scope, e.uri, DepKeys(f)),
                      symbolsCount |-> symsBase + Len(f.syms),
                      usesCount |-> usesBase + UseCount(f),
                      stringsCount |-> strsBase + storedBytes,
                      semanticChanged |-> changed,
                      affected |-> affected,
                      contractOK |-> contractOK]

Commit(t, f) ==
    LET res == EvalCommit(t, f)
    IN IF ~res.ok THEN UNCHANGED vars
       ELSE /\ generation' = res.generation
            /\ files' = res.files
            /\ definitions' = res.definitions
            /\ dependencies' = res.dependencies
            /\ scopes' = res.scopes
            /\ symbolsCount' = res.symbolsCount
            /\ usesCount' = res.usesCount
            /\ stringsCount' = res.stringsCount
            /\ changeErrFlag' = (changeErrFlag \/ ~res.contractOK)

\* Go: index/index.go:L132-L148 Reuse(ticket)
EvalReuse(t) ==
    LET validTicket ==
            /\ t.owner = OwnerSelf
            /\ t.uri \in DOMAIN files
            /\ files[t.uri].serial # 0
            /\ files[t.uri].serial = t.serial
        noChange(ek) ==
            [ok |-> FALSE, errKind |-> ek, generation |-> generation, files |-> files,
             scopes |-> scopes, semanticChanged |-> FALSE, affected |-> {}]
    IN IF ~validTicket THEN noChange("ErrStale")
       ELSE
           LET e == files[t.uri]
           IN IF (~e.data.present) \/ e.data.scope # e.scope THEN noChange("ErrNoPrevious")
              ELSE IF generation >= MaxGen THEN noChange("ErrGen")
              ELSE
                  LET nextGen == generation + 1
                  IN [ok |-> TRUE, errKind |-> Nil, generation |-> nextGen,
                      files |-> MapPut(files, e.uri, [e EXCEPT !.serial = 0]),
                      scopes |-> AttachScope(scopes, e.scope, e.uri, FALSE, nextGen),
                      semanticChanged |-> FALSE, affected |-> {e.uri}]

Reuse(t) ==
    LET res == EvalReuse(t)
    IN IF ~res.ok THEN UNCHANGED vars
       ELSE /\ generation' = res.generation
            /\ files' = res.files
            /\ scopes' = res.scopes
            /\ UNCHANGED <<definitions, dependencies, symbolsCount, usesCount, stringsCount, changeErrFlag>>

\* Go: index/index.go:L149-L166 Remove(uri)
\* Note: Remove(uri) ALWAYS includes the removed uri in Affected when existed=TRUE.
EvalRemove(uri) ==
    IF uri \notin DOMAIN files THEN
        [ok |-> TRUE, existed |-> FALSE, errKind |-> Nil, generation |-> generation,
         files |-> files, scopes |-> scopes, definitions |-> definitions, dependencies |-> dependencies,
         symbolsCount |-> symbolsCount, usesCount |-> usesCount, stringsCount |-> stringsCount,
         semanticChanged |-> FALSE, affected |-> {}]
    ELSE IF generation >= MaxGen THEN
        [ok |-> FALSE, existed |-> TRUE, errKind |-> "ErrGen", generation |-> generation,
         files |-> files, scopes |-> scopes, definitions |-> definitions, dependencies |-> dependencies,
         symbolsCount |-> symbolsCount, usesCount |-> usesCount, stringsCount |-> stringsCount,
         semanticChanged |-> FALSE, affected |-> {}]
    ELSE
        LET nextGen == generation + 1
            e == files[uri]
            changed == e.data.present
            aff == {uri} \cup (IF e.data.present THEN AffectedByData(dependencies, e.data.scope, e.data.facts) ELSE {})
            defsAfterForget == IF e.data.present THEN DelLinks(definitions, e.data.scope, uri, SymKeys(e.data.facts)) ELSE definitions
            depsAfterForget == IF e.data.present THEN DelLinks(dependencies, e.data.scope, uri, DepKeys(e.data.facts)) ELSE dependencies
            scAfterForget == IF e.data.present /\ e.data.scope # e.scope
                             THEN DetachScope(scopes, e.data.scope, uri, nextGen)
                             ELSE scopes
            scFinal == DetachScope(scAfterForget, e.scope, uri, nextGen)
            symsNext == IF e.data.present THEN symbolsCount - Len(e.data.facts.syms) ELSE symbolsCount
            usesNext == IF e.data.present THEN usesCount - UseCount(e.data.facts) ELSE usesCount
            strsNext == (IF e.data.present THEN stringsCount - e.data.bytes ELSE stringsCount) - (URILen[uri] + ScopeLen[e.scope])
        IN [ok |-> TRUE, existed |-> TRUE, errKind |-> Nil, generation |-> nextGen,
            files |-> MapDel(files, uri), scopes |-> scFinal,
            definitions |-> defsAfterForget, dependencies |-> depsAfterForget,
            symbolsCount |-> symsNext, usesCount |-> usesNext, stringsCount |-> strsNext,
            semanticChanged |-> changed, affected |-> aff]

Remove(uri) ==
    LET res == EvalRemove(uri)
    IN IF ~res.ok \/ ~res.existed THEN UNCHANGED vars
       ELSE /\ generation' = res.generation
            /\ files' = res.files
            /\ definitions' = res.definitions
            /\ dependencies' = res.dependencies
            /\ scopes' = res.scopes
            /\ symbolsCount' = res.symbolsCount
            /\ usesCount' = res.usesCount
            /\ stringsCount' = res.stringsCount
            /\ UNCHANGED changeErrFlag

Next ==
    \/ \E u \in URIs, sc \in Scopes, rev \in 0..MaxRev : Begin(u, sc, rev)
    \/ \E t \in CandidateTickets, f \in FactCatalog : Commit(t, f)
    \/ \E t \in CandidateTickets : Reuse(t)
    \/ \E u \in URIs : Remove(u)

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

CapacityConservationInv ==
    LET symMap == [u \in DOMAIN files |-> IF files[u].data.present THEN Len(files[u].data.facts.syms) ELSE 0]
        useMap == [u \in DOMAIN files |-> IF files[u].data.present THEN UseCount(files[u].data.facts) ELSE 0]
        strMap == [u \in DOMAIN files |->
            URILen[u] + ScopeLen[files[u].scope] + (IF files[u].data.present THEN files[u].data.bytes ELSE 0)]
    IN /\ ~changeErrFlag
       /\ Cardinality(DOMAIN files) <= LimFiles
       /\ symbolsCount = SumSet(DOMAIN files, symMap)
       /\ usesCount = SumSet(DOMAIN files, useMap)
       /\ stringsCount = SumSet(DOMAIN files, strMap)
       /\ symbolsCount >= 0 /\ symbolsCount <= LimSymbols
       /\ usesCount >= 0 /\ usesCount <= LimRefs
       /\ stringsCount >= 0 /\ stringsCount <= LimBytes

ScopeMembershipInv ==
    /\ \A sc \in DOMAIN scopes :
        LET st == scopes[sc]
        IN /\ Len(st.order) > 0
           /\ Len(st.order) = Cardinality(Range(st.order))
           /\ st.pending = Cardinality(st.pendingSet)
           /\ st.pendingSet \subseteq Range(st.order)
           /\ st.generation <= generation
           /\ \A u \in Range(st.order) :
               /\ u \in DOMAIN files
               /\ (files[u].scope = sc \/ (files[u].data.present /\ files[u].data.scope = sc))
               /\ (u \in st.pendingSet) <=> (files[u].serial # 0)
    /\ \A u \in DOMAIN files :
        LET e == files[u]
        IN /\ e.scope \in DOMAIN scopes
           /\ SeqContains(scopes[e.scope].order, u)
           /\ (e.data.present /\ e.data.scope # e.scope) =>
                (e.data.scope \in DOMAIN scopes /\ SeqContains(scopes[e.data.scope].order, u) /\ e.serial # 0)
           /\ (e.serial = 0) => (e.data.present /\ e.data.scope = e.scope)

LinksConsistencyInv ==
    /\ \A p \in DOMAIN definitions :
        /\ definitions[p] # {}
        /\ \A u \in definitions[p] :
            u \in DOMAIN files /\ files[u].data.present /\ files[u].data.scope = p[1] /\ p[2] \in SymKeys(files[u].data.facts)
    /\ \A p \in DOMAIN dependencies :
        /\ dependencies[p] # {}
        /\ \A u \in dependencies[p] :
            u \in DOMAIN files /\ files[u].data.present /\ files[u].data.scope = p[1] /\ p[2] \in DepKeys(files[u].data.facts)
    /\ \A u \in DOMAIN files :
        files[u].data.present =>
            /\ \A k \in SymKeys(files[u].data.facts) :
                <<files[u].data.scope, k>> \in DOMAIN definitions /\ u \in definitions[<<files[u].data.scope, k>>]
            /\ \A k \in DepKeys(files[u].data.facts) :
                <<files[u].data.scope, k>> \in DOMAIN dependencies /\ u \in dependencies[<<files[u].data.scope, k>>]

TicketAndFreshnessInv ==
    /\ generation \in 0..MaxGen
    /\ \A u \in DOMAIN files : files[u].serial <= generation
    /\ \A u1, u2 \in DOMAIN files :
        (u1 # u2 /\ files[u1].serial # 0 /\ files[u2].serial # 0) => files[u1].serial # files[u2].serial

QueryConsistencyInv ==
    \A sc \in Scopes, k \in Keys :
        LET defs == IF <<sc, k>> \in DOMAIN definitions
                    THEN {u \in definitions[<<sc, k>>] : files[u].serial = 0}
                    ELSE {}
            deps == IF <<sc, k>> \in DOMAIN dependencies THEN dependencies[<<sc, k>>] ELSE {}
        IN /\ \A u \in defs : files[u].scope = sc /\ files[u].serial = 0 /\ files[u].data.present
           /\ \A u \in deps : u \in DOMAIN files /\ files[u].data.present /\ files[u].data.scope = sc

=============================================================================
