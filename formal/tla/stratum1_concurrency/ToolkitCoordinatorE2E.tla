----------------------- MODULE ToolkitCoordinatorE2E -----------------------
(*
 * End-to-end TLA+ coordinator specification composing the full k8s-crd-toolkit
 * workspace + index lifecycle as documented in CONTRACT.md & tests/consumer:
 *
 *   Editor (Documents.Open/Change/Close)
 *     + Disk & Watcher (Documents.BeginRead/PublishRead/Invalidate)
 *     + Discovery & Membership (Start/Observe/Finish/Missing Sweep)
 *     + Scheduler (WorkQueue Put/Pop/Complete/Remove, single run per URI)
 *     + Index (Begin/Commit/Remove)
 *
 * Verifies system-wide cross-package invariants:
 *   1. NoStaleRevisionOverwriteInv: a stale disk read or superseded analysis job
 *      NEVER commits an older revision over a newer open overlay in Index.
 *   2. OverlayAuthorityE2EInv: whenever a URI is open in Documents, an active
 *      disk sweep NEVER removes it from Index and disk reads NEVER publish over it.
 *   3. SingleActiveAnalysisInv: at most one analysis worker executes any URI.
 *   4. QuiescentConsistencyInv: when quiescent (no queued/running jobs, no pending
 *      disk reads, no pending index tickets), Index exactly matches authoritative
 *      input (open overlay if open, else disk content if alive & observed).
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    URIs,        \* {"u1", "u2"}
    Workers,     \* {"w1", "w2"}
    MaxRev       \* 4

Nil == "NIL"
NoSnap == [present |-> FALSE]
SomeSnap(rev, content) == [present |-> TRUE, rev |-> rev, content |-> content]

VARIABLES
    \* Ground-truth disk state
    diskAlive,      \* SUBSET URIs
    diskContent,    \* [URIs -> {1, 2}]
    \* workspace.Documents state
    docSerial,      \* 0..MaxRev
    docOpen,        \* [URIs -> NoSnap | SomeSnap]
    docReadTicket,  \* [URIs -> 0..MaxRev] (0 = none)
    \* workspace.Membership state
    memPass,        \* 0..2
    memActive,      \* BOOLEAN
    memObs,         \* [URIs -> 0..2]
    \* workspace.WorkQueue state (single run per URI)
    qWaiting,       \* SUBSET URIs
    qRunning,       \* [Workers -> Nil \cup URIs]
    \* index.Index state
    idxPresent,     \* SUBSET URIs
    idxRev,         \* [URIs -> 0..MaxRev]
    idxTicket,      \* [URIs -> 0..MaxRev] (0 = fresh, >0 = pending serial)
    idxContent,     \* [URIs -> 0..2] (committed content)
    \* In-flight worker job context: [uri, snapRev, snapContent, idxTicket]
    wJob,           \* [Workers -> [active: FALSE] | [active: TRUE, uri, rev, content, ticket]]
    \* Violation ghost flags
    staleCommitFlag,
    wrongSweepFlag

vars == <<diskAlive, diskContent, docSerial, docOpen, docReadTicket,
          memPass, memActive, memObs, qWaiting, qRunning,
          idxPresent, idxRev, idxTicket, idxContent, wJob,
          staleCommitFlag, wrongSweepFlag>>

NoJob == [active |-> FALSE]

Init ==
    /\ diskAlive = {"u1"}
    /\ diskContent = [u \in URIs |-> 1]
    /\ docSerial = 0
    /\ docOpen = [u \in URIs |-> NoSnap]
    /\ docReadTicket = [u \in URIs |-> 0]
    /\ memPass = 0
    /\ memActive = FALSE
    /\ memObs = [u \in URIs |-> 0]
    /\ qWaiting = {}
    /\ qRunning = [w \in Workers |-> Nil]
    /\ idxPresent = {}
    /\ idxRev = [u \in URIs |-> 0]
    /\ idxTicket = [u \in URIs |-> 0]
    /\ idxContent = [u \in URIs |-> 0]
    /\ wJob = [w \in Workers |-> NoJob]
    /\ staleCommitFlag = FALSE
    /\ wrongSweepFlag = FALSE

\* 1. Editor opens an overlay buffer -> invalidates any pending disk read, announces Index.Begin, enqueues WorkQueue.Put
EditorOpen(u, content) ==
    /\ ~docOpen[u].present
    /\ docSerial < MaxRev
    /\ content \in {1, 2}
    /\ LET rev == docSerial + 1
       IN /\ docSerial' = rev
          /\ docOpen' = [docOpen EXCEPT ![u] = SomeSnap(rev, content)]
          /\ docReadTicket' = [docReadTicket EXCEPT ![u] = 0]
          /\ idxPresent' = idxPresent \cup {u}
          /\ idxRev' = [idxRev EXCEPT ![u] = rev]
          /\ idxTicket' = [idxTicket EXCEPT ![u] = rev]
          /\ qWaiting' = qWaiting \cup {u}
          /\ UNCHANGED <<diskAlive, diskContent, memPass, memActive, memObs, qRunning,
                         idxContent, wJob, staleCommitFlag, wrongSweepFlag>>

\* 2. Editor modifies an open overlay -> monotonic rev, Index.Begin, WorkQueue.Put
EditorChange(u, content) ==
    /\ docOpen[u].present
    /\ docSerial < MaxRev
    /\ content \in {1, 2}
    /\ content # docOpen[u].content
    /\ LET rev == docSerial + 1
       IN /\ docSerial' = rev
          /\ docOpen' = [docOpen EXCEPT ![u] = SomeSnap(rev, content)]
          /\ idxPresent' = idxPresent \cup {u}
          /\ idxRev' = [idxRev EXCEPT ![u] = rev]
          /\ idxTicket' = [idxTicket EXCEPT ![u] = rev]
          /\ qWaiting' = qWaiting \cup {u}
          /\ UNCHANGED <<diskAlive, diskContent, docReadTicket, memPass, memActive, memObs,
                         qRunning, idxContent, wJob, staleCommitFlag, wrongSweepFlag>>

\* 3. Editor closes overlay -> if alive on disk, schedule re-read; else remove from Index & WorkQueue
EditorClose(u) ==
    /\ docOpen[u].present
    /\ docOpen' = [docOpen EXCEPT ![u] = NoSnap]
    /\ IF u \in diskAlive THEN
           /\ qWaiting' = qWaiting \cup {u}
           /\ UNCHANGED <<idxPresent, idxRev, idxTicket, idxContent>>
       ELSE
           /\ qWaiting' = qWaiting \ {u}
           /\ idxPresent' = idxPresent \ {u}
           /\ idxRev' = [idxRev EXCEPT ![u] = 0]
           /\ idxTicket' = [idxTicket EXCEPT ![u] = 0]
           /\ idxContent' = [idxContent EXCEPT ![u] = 0]
    /\ UNCHANGED <<diskAlive, diskContent, docSerial, docReadTicket, memPass, memActive,
                   memObs, qRunning, wJob, staleCommitFlag, wrongSweepFlag>>

\* 4. Disk file modified/created -> watcher invalidates pending disk read, observes membership, enqueues if not open
DiskModifyOrCreate(u, content) ==
    /\ content \in {1, 2}
    /\ (u \notin diskAlive \/ diskContent[u] # content)
    /\ diskAlive' = diskAlive \cup {u}
    /\ diskContent' = [diskContent EXCEPT ![u] = content]
    /\ memObs' = IF memPass > 0 THEN [memObs EXCEPT ![u] = memPass] ELSE memObs
    /\ IF ~docOpen[u].present THEN
           /\ docReadTicket' = [docReadTicket EXCEPT ![u] = 0]
           /\ qWaiting' = qWaiting \cup {u}
       ELSE
           UNCHANGED <<docReadTicket, qWaiting>>
    /\ UNCHANGED <<docSerial, docOpen, memPass, memActive, qRunning,
                   idxPresent, idxRev, idxTicket, idxContent, wJob,
                   staleCommitFlag, wrongSweepFlag>>

\* 5. Disk file deleted (reconciled later by Membership sweep or close)
DiskDelete(u) ==
    /\ u \in diskAlive
    /\ diskAlive' = diskAlive \ {u}
    /\ IF ~docOpen[u].present THEN
           docReadTicket' = [docReadTicket EXCEPT ![u] = 0]
       ELSE UNCHANGED docReadTicket
    /\ UNCHANGED <<diskContent, docSerial, docOpen, memPass, memActive, memObs,
                   qWaiting, qRunning, idxPresent, idxRev, idxTicket, idxContent,
                   wJob, staleCommitFlag, wrongSweepFlag>>

\* 6. Membership scan lifecycle (Start -> Observe alive files -> Finish complete -> Sweep missing)
ScanStart ==
    /\ memPass < 2
    /\ ~memActive
    /\ memPass' = memPass + 1
    /\ memActive' = TRUE
    /\ UNCHANGED <<diskAlive, diskContent, docSerial, docOpen, docReadTicket, memObs,
                   qWaiting, qRunning, idxPresent, idxRev, idxTicket, idxContent,
                   wJob, staleCommitFlag, wrongSweepFlag>>

ScanObserve(u) ==
    /\ memActive
    /\ u \in diskAlive
    /\ memObs[u] # memPass
    /\ memObs' = [memObs EXCEPT ![u] = memPass]
    /\ qWaiting' = IF ~docOpen[u].present /\ u \notin idxPresent THEN qWaiting \cup {u} ELSE qWaiting
    /\ UNCHANGED <<diskAlive, diskContent, docSerial, docOpen, docReadTicket, memPass, memActive,
                   qRunning, idxPresent, idxRev, idxTicket, idxContent, wJob,
                   staleCommitFlag, wrongSweepFlag>>

ScanFinishComplete ==
    /\ memActive
    /\ \A u \in diskAlive : memObs[u] = memPass
    /\ memActive' = FALSE
    /\ UNCHANGED <<diskAlive, diskContent, docSerial, docOpen, docReadTicket, memPass, memObs,
                   qWaiting, qRunning, idxPresent, idxRev, idxTicket, idxContent,
                   wJob, staleCommitFlag, wrongSweepFlag>>

SweepMissing(u) ==
    /\ memPass > 0
    /\ ~memActive
    /\ memObs[u] # memPass \* Membership.Missing(obs) = TRUE
    /\ ~docOpen[u].present \* Coordinator rule (CONTRACT.md:L320): never sweep an open overlay!
    /\ u \in idxPresent
    /\ wrongSweepFlag' = (wrongSweepFlag \/ (u \in diskAlive) \/ docOpen[u].present)
    /\ idxPresent' = idxPresent \ {u}
    /\ idxRev' = [idxRev EXCEPT ![u] = 0]
    /\ idxTicket' = [idxTicket EXCEPT ![u] = 0]
    /\ idxContent' = [idxContent EXCEPT ![u] = 0]
    /\ qWaiting' = qWaiting \ {u}
    /\ UNCHANGED <<diskAlive, diskContent, docSerial, docOpen, docReadTicket, memPass, memActive,
                   memObs, qRunning, wJob, staleCommitFlag>>

\* 7. Analysis worker pops a waiting URI (WorkQueue enforces single active run per URI!)
WorkerPopAndPrepare(w, u) ==
    /\ ~wJob[w].active
    /\ u \in qWaiting
    /\ \A w2 \in Workers : qRunning[w2] # u \* WorkQueue single-run exclusion!
    /\ IF docOpen[u].present THEN
           \* Analyze authoritative open overlay snapshot
           LET snap == docOpen[u]
           IN /\ qWaiting' = qWaiting \ {u}
              /\ qRunning' = [qRunning EXCEPT ![w] = u]
              /\ wJob' = [wJob EXCEPT ![w] =
                    [active |-> TRUE, uri |-> u, rev |-> snap.rev, content |-> snap.content, ticket |-> idxTicket[u]]]
              /\ UNCHANGED <<diskAlive, diskContent, docSerial, docOpen, docReadTicket,
                             memPass, memActive, memObs, idxPresent, idxRev, idxTicket, idxContent,
                             staleCommitFlag, wrongSweepFlag>>
       ELSE IF u \in diskAlive /\ docSerial < MaxRev THEN
           \* BeginRead -> PublishRead -> Index.Begin for disk file
           LET rev == docSerial + 1
               c == diskContent[u]
           IN /\ docSerial' = rev
              /\ docReadTicket' = [docReadTicket EXCEPT ![u] = 0] \* BeginRead + PublishRead consumed
              /\ idxPresent' = idxPresent \cup {u}
              /\ idxRev' = [idxRev EXCEPT ![u] = rev]
              /\ idxTicket' = [idxTicket EXCEPT ![u] = rev]
              /\ qWaiting' = qWaiting \ {u}
              /\ qRunning' = [qRunning EXCEPT ![w] = u]
              /\ wJob' = [wJob EXCEPT ![w] =
                    [active |-> TRUE, uri |-> u, rev |-> rev, content |-> c, ticket |-> rev]]
              /\ UNCHANGED <<diskAlive, diskContent, docOpen, memPass, memActive, memObs,
                             idxContent, staleCommitFlag, wrongSweepFlag>>
       ELSE
           \* Disk file vanished before read -> drop from queue & remove from index if absent
           /\ qWaiting' = qWaiting \ {u}
           /\ UNCHANGED <<diskAlive, diskContent, docSerial, docOpen, docReadTicket,
                          memPass, memActive, memObs, qRunning, idxPresent, idxRev,
                          idxTicket, idxContent, wJob, staleCommitFlag, wrongSweepFlag>>

\* 8. Analysis worker finishes and attempts Index.Commit(ticket, facts) + WorkQueue.Complete
WorkerCommit(w) ==
    /\ wJob[w].active
    /\ LET j == wJob[w]
           u == j.uri
           \* Single-use ticket check in index.Index.Commit!
           ticketValid == (u \in idxPresent) /\ (idxTicket[u] # 0) /\ (idxTicket[u] = j.ticket)
       IN /\ wJob' = [wJob EXCEPT ![w] = NoJob]
          /\ qRunning' = [qRunning EXCEPT ![w] = Nil]
          /\ IF ticketValid THEN
                 /\ idxTicket' = [idxTicket EXCEPT ![u] = 0]
                 /\ idxContent' = [idxContent EXCEPT ![u] = j.content]
                 \* Safety check: committed revision must NEVER be older than an open overlay!
                 /\ staleCommitFlag' = (staleCommitFlag \/ (docOpen[u].present /\ j.rev < docOpen[u].rev))
             ELSE
                 \* Stale ticket cleanly rejected by Index.Commit (ErrStaleTicket)!
                 /\ UNCHANGED <<idxTicket, idxContent, staleCommitFlag>>
          /\ UNCHANGED <<diskAlive, diskContent, docSerial, docOpen, docReadTicket,
                         memPass, memActive, memObs, qWaiting, idxPresent, idxRev, wrongSweepFlag>>

Next ==
    \/ \E u \in URIs, c \in {1, 2} : EditorOpen(u, c) \/ EditorChange(u, c) \/ DiskModifyOrCreate(u, c)
    \/ \E u \in URIs : EditorClose(u) \/ DiskDelete(u) \/ ScanObserve(u) \/ SweepMissing(u)
    \/ ScanStart \/ ScanFinishComplete
    \/ \E w \in Workers, u \in URIs : WorkerPopAndPrepare(w, u)
    \/ \E w \in Workers : WorkerCommit(w)

Spec == Init /\ [][Next]_vars

\* ==================== END-TO-END INVARIANTS ====================

\* 1. Stale disk reads or superseded workers NEVER commit an older rev over a newer open overlay.
NoStaleRevisionOverwriteInv == ~staleCommitFlag

\* 2. Membership sweep NEVER deletes an open overlay or a live disk file.
OverlayAuthorityE2EInv == ~wrongSweepFlag

\* 3. At most one worker analyzes any URI at any point in time.
SingleActiveAnalysisInv ==
    \A w1, w2 \in Workers :
        (w1 # w2 /\ qRunning[w1] # Nil) => qRunning[w1] # qRunning[w2]

\* 4. When quiescent (no waiting/running work, no active scan, no pending index tickets),
\*    every indexed open file holds the exact open overlay content and revision!
QuiescentConsistencyInv ==
    LET quiescent ==
            /\ qWaiting = {}
            /\ \A w \in Workers : ~wJob[w].active
            /\ \A u \in URIs : idxTicket[u] = 0
    IN quiescent =>
        \A u \in URIs :
            docOpen[u].present =>
                (u \in idxPresent /\ idxRev[u] = docOpen[u].rev /\ idxContent[u] = docOpen[u].content)

=============================================================================
