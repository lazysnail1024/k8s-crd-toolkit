------------------------- MODULE WorkspaceDocuments -------------------------
(*
 * High-fidelity TLA+ specification of workspace.Documents:
 *   - Go: workspace/documents.go:L18-L174
 *
 * Models authoritative open overlays, disk ReadTicket reservations, sequential
 * multi-step Change intermediate byte-limit checks, atomic rollback on failure,
 * PublishRead unconditional ticket consumption, DiscardRead vs Invalidate
 * asymmetry, Close non-restoration of cached disk text, and cross-store tickets.
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    URIs,          \* {"u1", "u2"}
    LimEntries,    \* 2
    LimFileBytes,  \* 4
    LimOpenBytes,  \* 5
    MaxSerial      \* 4

Nil == "NIL"
NoOpen == [present |-> FALSE]
SomeOpen(r, l) == [present |-> TRUE, rev |-> r, len |-> l]
OwnerSelf == "SELF"
OwnerForeign == "FOREIGN"

\* Representative text lengths & UTF-8 validity (0, 2, 4, 5=exceeds LimFileBytes)
TextInputs == [len : {0, 2, 4, 5}, utf8 : BOOLEAN]

ChangeBatches ==
    {
        <<[del |-> 0, ins |-> 1, validRange |-> TRUE, utf8 |-> TRUE]>>,
        <<[del |-> 1, ins |-> 2, validRange |-> TRUE, utf8 |-> TRUE]>>,
        \* Exceeds intermediate limit then shrinks back: MUST be rejected atomically!
        <<[del |-> 0, ins |-> 3, validRange |-> TRUE, utf8 |-> TRUE],
          [del |-> 3, ins |-> 0, validRange |-> TRUE, utf8 |-> TRUE]>>,
        \* First step valid, second step invalid UTF-8: MUST roll back atomically!
        <<[del |-> 0, ins |-> 1, validRange |-> TRUE, utf8 |-> TRUE],
          [del |-> 0, ins |-> 1, validRange |-> TRUE, utf8 |-> FALSE]>>,
        \* Invalid byte range
        <<[del |-> 0, ins |-> 1, validRange |-> FALSE, utf8 |-> TRUE]>>
    }

\* Go: workspace/documents.go:L89-L98 sequential Change pre-check
RECURSIVE CheckChangeSeq(_, _, _, _)
CheckChangeSeq(steps, idx, size, avail) ==
    IF idx > Len(steps) THEN [ok |-> TRUE, err |-> Nil, finalSize |-> size]
    ELSE LET ch == steps[idx]
         IN IF ~ch.validRange \/ ch.del > size THEN
                [ok |-> FALSE, err |-> "ErrInvalidRange", finalSize |-> size]
            ELSE LET afterDel == size - ch.del
                 IN IF ch.ins > avail - afterDel THEN
                        [ok |-> FALSE, err |-> "ErrLimit", finalSize |-> size]
                    ELSE CheckChangeSeq(steps, idx + 1, afterDel + ch.ins, avail)

AllStepsUTF8(steps) == \A i \in 1..Len(steps) : steps[i].utf8

VARIABLES
    serial,         \* uint64 monotonically increasing revision counter
    openBytes,      \* d.bytes
    entries,        \* Map URI -> [read: Nat, open: NoOpen | SomeOpen]
    maxDiskRev,     \* [URIs -> 0..MaxSerial] highest published disk snapshot revision per URI
    publishedRevs,  \* SUBSET (1..MaxSerial): revisions published so far
    revCollision    \* Ghost detector: TRUE iff a duplicate revision or oversized snap was published

vars == <<serial, openBytes, entries, maxDiskRev, publishedRevs, revCollision>>

CandidateReadTickets ==
    {[owner |-> OwnerSelf, uri |-> u, read |-> r] : u \in URIs, r \in 0..serial}
    \cup {[owner |-> Nil, uri |-> "", read |-> 0],
          [owner |-> OwnerForeign, uri |-> CHOOSE u \in URIs : TRUE, read |-> 1]}

Init ==
    /\ serial = 0
    /\ openBytes = 0
    /\ entries = [u \in {} |-> NoOpen]
    /\ maxDiskRev = [u \in URIs |-> 0]
    /\ publishedRevs = {}
    /\ revCollision = FALSE

\* Pure authoritative transition evaluators shared with trace/DocumentsTraceValidate.tla via INSTANCE.

\* Go: workspace/documents.go:L60-L81 Open(uri, text)
EvalOpen(uri, txt) ==
    LET admitted == (uri \in DOMAIN entries) \/ (Cardinality(DOMAIN entries) < LimEntries)
        alreadyOpen == (uri \in DOMAIN entries) /\ entries[uri].open.present
        fits == txt.len <= LimFileBytes /\ txt.len <= LimOpenBytes - openBytes
        noChange(ek, nextSer) ==
            [ok |-> FALSE, errKind |-> ek, rev |-> 0, serial |-> nextSer,
             openBytes |-> openBytes, entries |-> entries, maxDiskRev |-> maxDiskRev,
             publishedRevs |-> publishedRevs, revCollision |-> revCollision]
    IN IF ~admitted THEN noChange("ErrLimit", serial)
       ELSE IF alreadyOpen THEN noChange("ErrOverlay", serial)
       ELSE IF ~fits \/ serial >= MaxSerial THEN noChange("ErrLimit", serial)
       ELSE
           \* Go L72-L79: d.next() increments serial BEFORE source.New UTF-8 check!
           LET nextSer == serial + 1
           IN IF ~txt.utf8 THEN noChange("ErrUTF8", nextSer)
              ELSE
                  LET snap == SomeOpen(nextSer, txt.len)
                  IN [ok |-> TRUE, errKind |-> Nil, rev |-> nextSer, serial |-> nextSer,
                      openBytes |-> openBytes + txt.len,
                      entries |-> MapPut(entries, uri, [read |-> 0, open |-> snap]),
                      maxDiskRev |-> maxDiskRev,
                      publishedRevs |-> publishedRevs \cup {nextSer},
                      revCollision |-> (revCollision \/ (nextSer \in publishedRevs) \/ (txt.len > LimFileBytes))]

Open(uri, txt) ==
    LET res == EvalOpen(uri, txt)
    IN /\ serial' = res.serial
       /\ openBytes' = res.openBytes
       /\ entries' = res.entries
       /\ maxDiskRev' = res.maxDiskRev
       /\ publishedRevs' = res.publishedRevs
       /\ revCollision' = res.revCollision

\* Go: workspace/documents.go:L82-L109 Change(uri, base, changes)
EvalChange(uri, baseRev, batch) ==
    LET isOpen == (uri \in DOMAIN entries) /\ entries[uri].open.present
        noChange(ek, nextSer) ==
            [ok |-> FALSE, errKind |-> ek, rev |-> 0, finalSize |-> 0, serial |-> nextSer,
             openBytes |-> openBytes, entries |-> entries, maxDiskRev |-> maxDiskRev,
             publishedRevs |-> publishedRevs, revCollision |-> revCollision]
    IN IF ~isOpen \/ entries[uri].open.rev # baseRev THEN noChange("ErrStale", serial)
       ELSE
           LET cur == entries[uri].open
               avail == Min(LimFileBytes, LimOpenBytes - (openBytes - cur.len))
               chk == CheckChangeSeq(batch, 1, cur.len, avail)
           IN IF ~chk.ok THEN noChange(chk.err, serial)
              ELSE IF serial >= MaxSerial THEN noChange("ErrLimit", serial)
              ELSE
                  LET nextSer == serial + 1
                  IN IF ~AllStepsUTF8(batch) THEN noChange("ErrUTF8", nextSer)
                     ELSE
                         LET snap == SomeOpen(nextSer, chk.finalSize)
                         IN [ok |-> TRUE, errKind |-> Nil, rev |-> nextSer, finalSize |-> chk.finalSize,
                             serial |-> nextSer,
                             openBytes |-> openBytes + (chk.finalSize - cur.len),
                             entries |-> MapPut(entries, uri, [read |-> 0, open |-> snap]),
                             maxDiskRev |-> maxDiskRev,
                             publishedRevs |-> publishedRevs \cup {nextSer},
                             revCollision |-> (revCollision \/ (nextSer \in publishedRevs) \/ (chk.finalSize > LimFileBytes))]

Change(uri, baseRev, batch) ==
    LET res == EvalChange(uri, baseRev, batch)
    IN /\ serial' = res.serial
       /\ openBytes' = res.openBytes
       /\ entries' = res.entries
       /\ maxDiskRev' = res.maxDiskRev
       /\ publishedRevs' = res.publishedRevs
       /\ revCollision' = res.revCollision

\* Go: workspace/documents.go:L119-L134 BeginRead(uri)
\* Single serial allocated in BeginRead (authoritative upstream contract).
EvalBeginRead(uri) ==
    LET admitted == (uri \in DOMAIN entries) \/ (Cardinality(DOMAIN entries) < LimEntries)
        isOpen == (uri \in DOMAIN entries) /\ entries[uri].open.present
        noChange(ek) ==
            [ok |-> FALSE, errKind |-> ek, readRev |-> 0, serial |-> serial, entries |-> entries]
    IN IF ~admitted THEN noChange("ErrLimit")
       ELSE IF isOpen THEN noChange("ErrOverlay")
       ELSE IF serial >= MaxSerial THEN noChange("ErrLimit")
       ELSE
           LET nextSer == serial + 1
           IN [ok |-> TRUE, errKind |-> Nil, readRev |-> nextSer, serial |-> nextSer,
               entries |-> MapPut(entries, uri, [read |-> nextSer, open |-> NoOpen])]

BeginRead(uri) ==
    LET res == EvalBeginRead(uri)
    IN /\ serial' = res.serial
       /\ entries' = res.entries
       /\ UNCHANGED <<openBytes, maxDiskRev, publishedRevs, revCollision>>

\* Go: workspace/documents.go:L135-L147 PublishRead(ticket, text)
EvalPublishRead(t, txt) ==
    LET valid ==
            /\ t.owner = OwnerSelf
            /\ t.uri \in DOMAIN entries
            /\ ~entries[t.uri].open.present
            /\ t.read # 0
            /\ entries[t.uri].read = t.read
    IN IF ~valid THEN
           [ok |-> FALSE, errKind |-> "ErrStale", rev |-> 0, entries |-> entries,
            maxDiskRev |-> maxDiskRev, publishedRevs |-> publishedRevs, revCollision |-> revCollision]
       ELSE
           \* Valid ticket is ALWAYS deleted from entries even on ErrLimit / ErrUTF8!
           LET nextEntries == MapDel(entries, t.uri)
           IN IF txt.len > LimFileBytes THEN
                  [ok |-> FALSE, errKind |-> "ErrLimit", rev |-> 0, entries |-> nextEntries,
                   maxDiskRev |-> maxDiskRev, publishedRevs |-> publishedRevs, revCollision |-> revCollision]
              ELSE IF ~txt.utf8 THEN
                  [ok |-> FALSE, errKind |-> "ErrUTF8", rev |-> 0, entries |-> nextEntries,
                   maxDiskRev |-> maxDiskRev, publishedRevs |-> publishedRevs, revCollision |-> revCollision]
              ELSE
                  [ok |-> TRUE, errKind |-> Nil, rev |-> t.read, entries |-> nextEntries,
                   maxDiskRev |-> [maxDiskRev EXCEPT ![t.uri] = Max(maxDiskRev[t.uri], t.read)],
                   publishedRevs |-> publishedRevs \cup {t.read},
                   revCollision |-> (revCollision \/ (t.read \in publishedRevs) \/ (txt.len > LimFileBytes))]

PublishRead(t, txt) ==
    LET res == EvalPublishRead(t, txt)
    IN /\ entries' = res.entries
       /\ maxDiskRev' = res.maxDiskRev
       /\ publishedRevs' = res.publishedRevs
       /\ revCollision' = res.revCollision
       /\ UNCHANGED <<serial, openBytes>>

\* Go: workspace/documents.go:L148-L157 DiscardRead(ticket)
EvalDiscardRead(t) ==
    LET valid ==
            /\ t.owner = OwnerSelf
            /\ t.uri \in DOMAIN entries
            /\ ~entries[t.uri].open.present
            /\ t.read # 0
            /\ entries[t.uri].read = t.read
    IN IF ~valid THEN [ok |-> FALSE, entries |-> entries]
       ELSE [ok |-> TRUE, entries |-> MapDel(entries, t.uri)]

DiscardRead(t) ==
    LET res == EvalDiscardRead(t)
    IN /\ entries' = res.entries
       /\ UNCHANGED <<serial, openBytes, maxDiskRev, publishedRevs, revCollision>>

\* Go: workspace/documents.go:L158-L164 Invalidate(uri)
EvalInvalidate(uri) ==
    IF uri \in DOMAIN entries /\ ~entries[uri].open.present
    THEN [entries |-> MapDel(entries, uri)]
    ELSE [entries |-> entries]

Invalidate(uri) ==
    LET res == EvalInvalidate(uri)
    IN /\ entries' = res.entries
       /\ UNCHANGED <<serial, openBytes, maxDiskRev, publishedRevs, revCollision>>

\* Go: workspace/documents.go:L165-L174 Close(uri)
EvalClose(uri) ==
    IF uri \in DOMAIN entries THEN
        LET e == entries[uri]
            wasOpen == e.open.present
        IN [ok |-> wasOpen,
            openBytes |-> IF wasOpen THEN openBytes - e.open.len ELSE openBytes,
            entries |-> MapDel(entries, uri)]
    ELSE [ok |-> FALSE, openBytes |-> openBytes, entries |-> entries]

Close(uri) ==
    LET res == EvalClose(uri)
    IN /\ openBytes' = res.openBytes
       /\ entries' = res.entries
       /\ UNCHANGED <<serial, maxDiskRev, publishedRevs, revCollision>>

Next ==
    \/ \E u \in URIs, txt \in TextInputs : Open(u, txt)
    \/ \E u \in URIs, r \in 0..serial, b \in ChangeBatches : Change(u, r, b)
    \/ \E u \in URIs : BeginRead(u)
    \/ \E t \in CandidateReadTickets, txt \in TextInputs : PublishRead(t, txt)
    \/ \E t \in CandidateReadTickets : DiscardRead(t)
    \/ \E u \in URIs : Invalidate(u)
    \/ \E u \in URIs : Close(u)

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

LimitsAndAccountingInv ==
    LET openLenMap == [u \in DOMAIN entries |->
            IF entries[u].open.present THEN entries[u].open.len ELSE 0]
    IN /\ Cardinality(DOMAIN entries) <= LimEntries
       /\ openBytes = SumSet(DOMAIN entries, openLenMap)
       /\ openBytes >= 0 /\ openBytes <= LimOpenBytes
       /\ \A u \in DOMAIN entries :
            /\ entries[u].open.present <=> (entries[u].read = 0)
            /\ entries[u].open.present =>
                (entries[u].open.len <= LimFileBytes /\ entries[u].open.rev <= serial)
            /\ entries[u].read # 0 => entries[u].read <= serial

PublishedSnapInv ==
    /\ ~revCollision
    /\ \A r \in publishedRevs : r >= 1 /\ r <= serial

OverlayAuthorityInv ==
    \A u \in DOMAIN entries :
        entries[u].open.present => maxDiskRev[u] < entries[u].open.rev

=============================================================================
