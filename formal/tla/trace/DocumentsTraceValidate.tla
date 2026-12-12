----------------------- MODULE DocumentsTraceValidate -----------------------
(*
 * Trace validation specification checking real Go `workspace.Documents` NDJSON
 * traces emitted by formal/tla/trace_conformance_test.go directly against the
 * authoritative Stratum 1 behavioral spec `WorkspaceDocuments` via INSTANCE.
 *
 * Enforces exact parity on EVERY step:
 *   - No blind ~ev.ok allowance: failure outcomes MUST match exact preconditions
 *     and error classes (ErrLimit, ErrOverlay, ErrStale, ErrInvalidRange, ErrUTF8).
 *   - Verifies PublishRead ev.ok, errKind, and unconditional ticket consumption.
 *   - Verifies exact single-serial allocation (including BeginRead and failed UTF-8),
 *     openBytes, openCount, and all WorkspaceDocuments invariants at every state.
 *)
EXTENDS Integers, Sequences, FiniteSets, Json, IOUtils, ToolkitCommon

Trace == ndJsonDeserialize(IOEnv.TRACE_PATH)
InitEv == Trace[1]
InitURIs == Range(InitEv.uris)

VARIABLES
    pc,
    serial,
    openBytes,
    entries,
    maxDiskRev,
    publishedRevs,
    revCollision,
    mismatch

vars == <<pc, serial, openBytes, entries, maxDiskRev, publishedRevs, revCollision, mismatch>>

WD == INSTANCE WorkspaceDocuments WITH
    URIs          <- InitURIs,
    LimEntries    <- InitEv.limEntries,
    LimFileBytes  <- InitEv.limFileBytes,
    LimOpenBytes  <- InitEv.limOpenBytes,
    MaxSerial     <- InitEv.maxSerial,
    serial        <- serial,
    openBytes     <- openBytes,
    entries       <- entries,
    maxDiskRev    <- maxDiskRev,
    publishedRevs <- publishedRevs,
    revCollision  <- revCollision

OpenCount(ent) == Cardinality({u \in DOMAIN ent : ent[u].open.present})

Init ==
    /\ pc = 1
    /\ WD!Init
    /\ mismatch = FALSE

Step ==
    /\ pc <= Len(Trace)
    /\ LET ev == Trace[pc]
           op == ev.op
       IN IF op = "init" THEN
              /\ pc' = pc + 1
              /\ UNCHANGED <<serial, openBytes, entries, maxDiskRev, publishedRevs, revCollision, mismatch>>
          ELSE IF op = "open" THEN
              LET res == WD!EvalOpen(ev.uri, [len |-> ev.len, utf8 |-> ev.utf8])
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ ev.serial = res.serial
                      /\ ev.openBytes = res.openBytes
                      /\ ev.openCount = OpenCount(res.entries)
                      /\ IF ~res.ok THEN ev.errKind = res.errKind ELSE ev.rev = res.rev
              IN /\ serial' = res.serial
                 /\ openBytes' = res.openBytes
                 /\ entries' = res.entries
                 /\ maxDiskRev' = res.maxDiskRev
                 /\ publishedRevs' = res.publishedRevs
                 /\ revCollision' = res.revCollision
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
          ELSE IF op = "change" THEN
              LET res == WD!EvalChange(ev.uri, ev.baseRev, ev.changes)
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ ev.serial = res.serial
                      /\ ev.openBytes = res.openBytes
                      /\ ev.openCount = OpenCount(res.entries)
                      /\ IF ~res.ok THEN ev.errKind = res.errKind ELSE (ev.rev = res.rev /\ ev.len = res.finalSize)
              IN /\ serial' = res.serial
                 /\ openBytes' = res.openBytes
                 /\ entries' = res.entries
                 /\ maxDiskRev' = res.maxDiskRev
                 /\ publishedRevs' = res.publishedRevs
                 /\ revCollision' = res.revCollision
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
          ELSE IF op = "beginRead" THEN
              LET res == WD!EvalBeginRead(ev.uri)
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ ev.serial = res.serial
                      /\ ev.openBytes = openBytes
                      /\ ev.openCount = OpenCount(res.entries)
                      /\ IF ~res.ok THEN ev.errKind = res.errKind ELSE ev.rev = res.readRev
              IN /\ serial' = res.serial
                 /\ entries' = res.entries
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED <<openBytes, maxDiskRev, publishedRevs, revCollision>>
          ELSE IF op = "publishRead" THEN
              LET t == [owner |-> ev.ticketOwner, uri |-> ev.uri, read |-> ev.rev]
                  res == WD!EvalPublishRead(t, [len |-> ev.len, utf8 |-> ev.utf8])
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ ev.serial = serial
                      /\ ev.openBytes = openBytes
                      /\ ev.openCount = OpenCount(res.entries)
                      /\ IF ~res.ok THEN ev.errKind = res.errKind ELSE ev.pubRev = res.rev
              IN /\ entries' = res.entries
                 /\ maxDiskRev' = res.maxDiskRev
                 /\ publishedRevs' = res.publishedRevs
                 /\ revCollision' = res.revCollision
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED <<serial, openBytes>>
          ELSE IF op = "discardRead" THEN
              LET t == [owner |-> ev.ticketOwner, uri |-> ev.uri, read |-> ev.rev]
                  res == WD!EvalDiscardRead(t)
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ ev.serial = serial
                      /\ ev.openBytes = openBytes
                      /\ ev.openCount = OpenCount(res.entries)
              IN /\ entries' = res.entries
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED <<serial, openBytes, maxDiskRev, publishedRevs, revCollision>>
          ELSE IF op = "invalidate" THEN
              LET res == WD!EvalInvalidate(ev.uri)
                  okMatch ==
                      /\ ev.ok
                      /\ ev.serial = serial
                      /\ ev.openBytes = openBytes
                      /\ ev.openCount = OpenCount(res.entries)
              IN /\ entries' = res.entries
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED <<serial, openBytes, maxDiskRev, publishedRevs, revCollision>>
          ELSE IF op = "close" THEN
              LET res == WD!EvalClose(ev.uri)
                  okMatch ==
                      /\ ev.ok = res.ok
                      /\ ev.serial = serial
                      /\ ev.openBytes = res.openBytes
                      /\ ev.openCount = OpenCount(res.entries)
              IN /\ openBytes' = res.openBytes
                 /\ entries' = res.entries
                 /\ mismatch' = (mismatch \/ ~okMatch)
                 /\ pc' = pc + 1
                 /\ UNCHANGED <<serial, maxDiskRev, publishedRevs, revCollision>>
          ELSE
              /\ mismatch' = TRUE
              /\ pc' = pc + 1
              /\ UNCHANGED <<serial, openBytes, entries, maxDiskRev, publishedRevs, revCollision>>

Done == pc > Len(Trace) /\ UNCHANGED vars
Next == Step \/ Done
Spec == Init /\ [][Next]_vars

TraceConformsInv == ~mismatch

ModelInvariantsInv ==
    /\ WD!LimitsAndAccountingInv
    /\ WD!PublishedSnapInv
    /\ WD!OverlayAuthorityInv

=============================================================================
