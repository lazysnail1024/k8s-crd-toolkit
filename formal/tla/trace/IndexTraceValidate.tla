------------------------- MODULE IndexTraceValidate -------------------------
(*
 * Trace validation specification checking real Go `index.Index` NDJSON traces
 * emitted by formal/tla/trace_conformance_test.go directly against the
 * authoritative Stratum 1 behavioral spec `IndexLifecycle` via INSTANCE.
 *
 * Enforces exact parity on EVERY step:
 *   - No blind ~ev.ok allowance: failure outcomes MUST match exact preconditions
 *     and error classes (ErrStale, ErrLimit, ErrInvalid, ErrNoPrevious, ErrGen).
 *   - Verifies exact ticket serial match against old.serial on Commit and Reuse.
 *   - Verifies exact symbolsCount, usesCount, stringsCount, generation, file count,
 *     scope pending count, Change.SemanticChanged, and Change.Affected set.
 *   - Re-checks all IndexLifecycle structural invariants at every trace state.
 *)
EXTENDS Integers, Sequences, FiniteSets, Json, IOUtils, ToolkitCommon

Trace == ndJsonDeserialize(IOEnv.TRACE_PATH)
InitEv == Trace[1]
InitURIs == Range(InitEv.uris)
InitScopes == Range(InitEv.scopes)

VARIABLES
    pc,            \* 1..(Len(Trace) + 1)
    generation,
    files,
    scopes,
    definitions,
    dependencies,
    symbolsCount,
    usesCount,
    stringsCount,
    changeErrFlag,
    mismatch

vars == <<pc, generation, files, scopes, definitions, dependencies,
          symbolsCount, usesCount, stringsCount, changeErrFlag, mismatch>>

IL == INSTANCE IndexLifecycle WITH
    URIs          <- InitURIs,
    Scopes        <- InitScopes,
    Keys          <- {},
    SymIDs        <- {},
    Digests       <- {0, 1},
    MaxRev        <- 0,
    MaxGen        <- InitEv.maxGen,
    LimFiles      <- InitEv.limFiles,
    LimSymbols    <- InitEv.limSymbols,
    LimRefs       <- InitEv.limRefs,
    LimBytes      <- InitEv.limBytes,
    URILen        <- InitEv.uriLen,
    ScopeLen      <- InitEv.scopeLen,
    generation    <- generation,
    files         <- files,
    scopes        <- scopes,
    definitions   <- definitions,
    dependencies  <- dependencies,
    symbolsCount  <- symbolsCount,
    usesCount     <- usesCount,
    stringsCount  <- stringsCount,
    changeErrFlag <- changeErrFlag

ScopePend(scMap, sc) ==
    IF sc \in DOMAIN scMap THEN scMap[sc].pending ELSE 0

Init ==
    /\ pc = 1
    /\ IL!Init
    /\ mismatch = FALSE

Step ==
    /\ pc <= Len(Trace)
    /\ LET ev == Trace[pc]
           op == ev.op
       IN IF op = "init" THEN
              /\ pc' = pc + 1
              /\ UNCHANGED <<generation, files, scopes, definitions, dependencies,
                             symbolsCount, usesCount, stringsCount, changeErrFlag, mismatch>>
          ELSE IF op = "begin" THEN
              LET res == IL!EvalBegin(ev.uri, ev.scope, ev.rev)
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ IF ~res.ok THEN
                             /\ ev.errKind = res.errKind
                             /\ ev.gen = generation
                             /\ ev.files = Cardinality(DOMAIN files)
                             /\ ev.symbolsCount = symbolsCount
                             /\ ev.usesCount = usesCount
                             /\ ev.stringsCount = stringsCount
                         ELSE
                             /\ ev.serial = res.serial
                             /\ ev.gen = res.generation
                             /\ ev.files = Cardinality(DOMAIN res.files)
                             /\ ev.scopePending = ScopePend(res.scopes, ev.scope)
                             /\ ev.symbolsCount = symbolsCount
                             /\ ev.usesCount = usesCount
                             /\ ev.stringsCount = res.stringsCount
              IN /\ generation' = res.generation
                 /\ files' = res.files
                 /\ scopes' = res.scopes
                 /\ stringsCount' = res.stringsCount
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED <<definitions, dependencies, symbolsCount, usesCount, changeErrFlag>>
          ELSE IF op = "commit" THEN
              LET t == [owner |-> ev.ticketOwner, uri |-> ev.ticketUri, serial |-> ev.ticketSerial]
                  res == IL!EvalCommit(t, ev.facts)
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ IF ~res.ok THEN
                             /\ ev.errKind = res.errKind
                             /\ ev.gen = generation
                             /\ ev.files = Cardinality(DOMAIN files)
                             /\ ev.symbolsCount = symbolsCount
                             /\ ev.usesCount = usesCount
                             /\ ev.stringsCount = stringsCount
                         ELSE
                             /\ ev.gen = res.generation
                             /\ ev.files = Cardinality(DOMAIN res.files)
                             /\ ev.scopePending = ScopePend(res.scopes, res.files[t.uri].scope)
                             /\ ev.symbolsCount = res.symbolsCount
                             /\ ev.usesCount = res.usesCount
                             /\ ev.stringsCount = res.stringsCount
                             /\ ev.semanticChanged = res.semanticChanged
                             /\ Range(ev.affected) = res.affected
                             /\ res.contractOK
              IN /\ generation' = res.generation
                 /\ files' = res.files
                 /\ scopes' = res.scopes
                 /\ definitions' = res.definitions
                 /\ dependencies' = res.dependencies
                 /\ symbolsCount' = res.symbolsCount
                 /\ usesCount' = res.usesCount
                 /\ stringsCount' = res.stringsCount
                 /\ changeErrFlag' = (changeErrFlag \/ ~res.contractOK)
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
          ELSE IF op = "reuse" THEN
              LET t == [owner |-> ev.ticketOwner, uri |-> ev.ticketUri, serial |-> ev.ticketSerial]
                  res == IL!EvalReuse(t)
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ IF ~res.ok THEN
                             /\ ev.errKind = res.errKind
                             /\ ev.gen = generation
                             /\ ev.files = Cardinality(DOMAIN files)
                             /\ ev.symbolsCount = symbolsCount
                             /\ ev.usesCount = usesCount
                             /\ ev.stringsCount = stringsCount
                         ELSE
                             /\ ev.gen = res.generation
                             /\ ev.files = Cardinality(DOMAIN res.files)
                             /\ ev.scopePending = ScopePend(res.scopes, res.files[t.uri].scope)
                             /\ ev.symbolsCount = symbolsCount
                             /\ ev.usesCount = usesCount
                             /\ ev.stringsCount = stringsCount
                             /\ ev.semanticChanged = res.semanticChanged
                             /\ Range(ev.affected) = res.affected
              IN /\ generation' = res.generation
                 /\ files' = res.files
                 /\ scopes' = res.scopes
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED <<definitions, dependencies, symbolsCount, usesCount, stringsCount, changeErrFlag>>
          ELSE IF op = "remove" THEN
              LET res == IL!EvalRemove(ev.uri)
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ ev.gen = res.generation
                      /\ ev.files = Cardinality(DOMAIN res.files)
                      /\ ev.symbolsCount = res.symbolsCount
                      /\ ev.usesCount = res.usesCount
                      /\ ev.stringsCount = res.stringsCount
                      /\ ev.semanticChanged = res.semanticChanged
                      /\ Range(ev.affected) = res.affected
              IN /\ generation' = res.generation
                 /\ files' = res.files
                 /\ scopes' = res.scopes
                 /\ definitions' = res.definitions
                 /\ dependencies' = res.dependencies
                 /\ symbolsCount' = res.symbolsCount
                 /\ usesCount' = res.usesCount
                 /\ stringsCount' = res.stringsCount
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED changeErrFlag
          ELSE
              /\ mismatch' = TRUE
              /\ pc' = pc + 1
              /\ UNCHANGED <<generation, files, scopes, definitions, dependencies,
                             symbolsCount, usesCount, stringsCount, changeErrFlag>>

Done == pc > Len(Trace) /\ UNCHANGED vars
Next == Step \/ Done
Spec == Init /\ [][Next]_vars

TraceConformsInv == ~mismatch

ModelInvariantsInv ==
    /\ IL!CapacityConservationInv
    /\ IL!ScopeMembershipInv
    /\ IL!LinksConsistencyInv
    /\ IL!TicketAndFreshnessInv

=============================================================================
