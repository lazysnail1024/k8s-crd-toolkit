------------------------ MODULE WorkspaceMembership ------------------------
(*
 * High-fidelity TLA+ specification of workspace.Membership composed with
 * concurrent Scanner, File-Watcher, and Sweeper actors:
 *   - Go: workspace/membership.go:L1-L51
 *   - Contract: CONTRACT.md:L443-L448
 *
 * Models monotonic ScanPass identity allocation, Start superseding older
 * passes, Observe under consumer lock, Seen, Finish(pass, complete) WITHOUT
 * assuming the caller's complete claim satisfies diskAlive \subseteq scanVisited,
 * Missing, foreign-instance isolation, finish single-consumption, and
 * watcher/scan observation protection during concurrent sweeps.
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    Files,       \* {"f1", "f2"}
    MaxPasses    \* 3

Nil == 0
OwnerSelf == "SELF"
OwnerForeign == "FOREIGN"

VARIABLES
    nextPassID,          \* monotonic pass ID generator (1..MaxPasses)
    current,             \* 0 (nil) or active/latest pass ID
    passes,              \* Map PassID -> [owner, active, complete]
    \* Consumer state (under consumer lock as required by CONTRACT.md:L446)
    diskAlive,           \* SUBSET Files: ground-truth files on disk
    registered,          \* SUBSET Files: files tracked in consumer metadata
    obs,                 \* Map File -> PassID (Observation stored in file metadata)
    openOverlay,         \* SUBSET Files: authoritative open buffers
    \* Scanner pass state
    scanPass,            \* 0 or PassID currently being scanned
    scanVisited,         \* SUBSET Files visited by scanPass so far
    scanFailed,          \* whether scanPass encountered an error/cancel
    \* Sweeper holds pass handles (active, failed, complete, superseded, zero, or foreign)
    knownPasses,         \* SUBSET PassID (including 0 and a foreign pass)
    \* Ghost protocol history (verifies protocol guarantees without tautology or oracle assumptions)
    observedInPass,      \* Map PassID -> SUBSET Files observed during that pass
    supersededSnap,      \* Map PassID -> [active, complete] captured when superseded by StartScan
    finishedOutcome,     \* Map PassID -> BOOLEAN first recorded complete value on FinishScan
    finishCount,         \* Map PassID -> Nat number of FinishScan mutations on that pass
    soundComplete,       \* SUBSET PassID validly finished with complete = TRUE after sound enumeration
    protocolViolation,   \* TRUE iff SweepWithPass deleted under an unauthorized/superseded/observed pass
    soundLiveDeleted     \* TRUE iff a sound complete pass deleted a currently live disk file

vars == <<nextPassID, current, passes, diskAlive, registered, obs, openOverlay,
          scanPass, scanVisited, scanFailed, knownPasses, observedInPass,
          supersededSnap, finishedOutcome, finishCount, soundComplete,
          protocolViolation, soundLiveDeleted>>

ForeignPassID == MaxPasses + 1

SupersededPasses == DOMAIN supersededSnap
EverFinishedFalse == {p \in DOMAIN finishedOutcome : ~finishedOutcome[p]}

\* Go: workspace/membership.go:L43-L51 pass.Missing(observed)
IsMissing(passID, obsID) ==
    /\ passID # Nil
    /\ passID \in DOMAIN passes
    /\ passes[passID].owner = OwnerSelf
    /\ current = passID
    /\ ~passes[passID].active
    /\ passes[passID].complete
    /\ obsID # passID

\* Go: workspace/membership.go:L29-L33 m.Seen(o)
IsSeen(obsID) ==
    current # Nil /\ obsID = current

Init ==
    /\ nextPassID = 0
    /\ current = Nil
    /\ passes = [p \in {ForeignPassID} |-> [owner |-> OwnerForeign, active |-> FALSE, complete |-> TRUE]]
    /\ diskAlive = {"f1"}
    /\ registered = {"f1"}
    /\ obs = [f \in Files |-> Nil]
    /\ openOverlay = {}
    /\ scanPass = Nil
    /\ scanVisited = {}
    /\ scanFailed = FALSE
    /\ knownPasses = {Nil, ForeignPassID}
    /\ observedInPass = [p \in {} |-> {}]
    /\ supersededSnap = [p \in {} |-> [active |-> FALSE, complete |-> FALSE]]
    /\ finishedOutcome = [p \in {} |-> FALSE]
    /\ finishCount = [p \in {} |-> 0]
    /\ soundComplete = {}
    /\ protocolViolation = FALSE
    /\ soundLiveDeleted = FALSE

\* Go: workspace/membership.go:L18-L23 m.Start()
StartScan ==
    /\ nextPassID < MaxPasses
    /\ LET pid == nextPassID + 1
       IN /\ nextPassID' = pid
          /\ current' = pid
          /\ passes' = MapPut(passes, pid, [owner |-> OwnerSelf, active |-> TRUE, complete |-> FALSE])
          /\ scanPass' = pid
          /\ scanVisited' = {}
          /\ scanFailed' = FALSE
          /\ knownPasses' = knownPasses \cup {pid}
          /\ observedInPass' = MapPut(observedInPass, pid, {})
          /\ supersededSnap' = IF current # Nil /\ current \notin DOMAIN supersededSnap
                               THEN MapPut(supersededSnap, current,
                                           [active |-> passes[current].active,
                                            complete |-> passes[current].complete])
                               ELSE supersededSnap
          /\ UNCHANGED <<diskAlive, registered, obs, openOverlay,
                         finishedOutcome, finishCount, soundComplete,
                         protocolViolation, soundLiveDeleted>>

\* Scanner visits one alive file and calls m.Observe() under consumer lock
ScanObserveFile(f) ==
    /\ scanPass # Nil
    /\ f \in diskAlive
    /\ f \notin scanVisited
    /\ scanVisited' = scanVisited \cup {f}
    /\ registered' = registered \cup {f}
    /\ obs' = [obs EXCEPT ![f] = current]
    /\ observedInPass' = IF current # Nil
                         THEN MapPut(observedInPass, current, observedInPass[current] \cup {f})
                         ELSE observedInPass
    /\ UNCHANGED <<nextPassID, current, passes, diskAlive, openOverlay,
                   scanPass, scanFailed, knownPasses, supersededSnap,
                   finishedOutcome, finishCount, soundComplete,
                   protocolViolation, soundLiveDeleted>>

\* Scanner experiences an I/O error or cancellation
ScanEncounterError ==
    /\ scanPass # Nil
    /\ ~scanFailed
    /\ scanFailed' = TRUE
    /\ UNCHANGED <<nextPassID, current, passes, diskAlive, registered, obs, openOverlay,
                   scanPass, scanVisited, knownPasses, observedInPass, supersededSnap,
                   finishedOutcome, finishCount, soundComplete,
                   protocolViolation, soundLiveDeleted>>

\* Go: workspace/membership.go:L34-L42 m.Finish(pass, complete)
\* Notice: FinishScan does NOT assume diskAlive \subseteq scanVisited; callers may
\* pass arbitrary claimComplete \in BOOLEAN for any known pass handle.
FinishScan(pid, claimComplete) ==
    /\ pid \in knownPasses
    /\ LET okFinish ==
            /\ pid # Nil
            /\ pid \in DOMAIN passes
            /\ passes[pid].owner = OwnerSelf
            /\ current = pid
            /\ passes[pid].active
       IN IF ~okFinish THEN
              UNCHANGED vars
          ELSE
              LET isSound ==
                      /\ claimComplete
                      /\ pid = scanPass
                      /\ ~scanFailed
                      /\ \A f \in diskAlive : (f \in scanVisited \/ f \in observedInPass[pid])
              IN /\ passes' = MapPut(passes, pid, [passes[pid] EXCEPT !.active = FALSE, !.complete = claimComplete])
                 /\ scanPass' = IF pid = scanPass THEN Nil ELSE scanPass
                 /\ finishedOutcome' = IF pid \in DOMAIN finishedOutcome
                                       THEN finishedOutcome
                                       ELSE MapPut(finishedOutcome, pid, claimComplete)
                 /\ finishCount' = MapPut(finishCount, pid, MapGetOr(finishCount, pid, 0) + 1)
                 /\ soundComplete' = IF isSound THEN soundComplete \cup {pid} ELSE soundComplete
                 /\ UNCHANGED <<nextPassID, current, diskAlive, registered, obs, openOverlay,
                                scanVisited, scanFailed, knownPasses, observedInPass, supersededSnap,
                                protocolViolation, soundLiveDeleted>>

\* Watcher observes disk creation/modification (even in already-scanned directory!) and calls Observe()
WatcherCreateOrTouch(f) ==
    /\ diskAlive' = diskAlive \cup {f}
    /\ registered' = registered \cup {f}
    /\ obs' = [obs EXCEPT ![f] = current]
    /\ observedInPass' = IF current # Nil
                         THEN MapPut(observedInPass, current, observedInPass[current] \cup {f})
                         ELSE observedInPass
    /\ UNCHANGED <<nextPassID, current, passes, openOverlay, scanPass, scanVisited,
                   scanFailed, knownPasses, supersededSnap, finishedOutcome, finishCount,
                   soundComplete, protocolViolation, soundLiveDeleted>>

\* Disk deletion (without watcher event yet - to be reconciled by a complete scan)
DiskDelete(f) ==
    /\ f \in diskAlive
    /\ diskAlive' = diskAlive \ {f}
    /\ UNCHANGED <<nextPassID, current, passes, registered, obs, openOverlay,
                   scanPass, scanVisited, scanFailed, knownPasses, observedInPass,
                   supersededSnap, finishedOutcome, finishCount, soundComplete,
                   protocolViolation, soundLiveDeleted>>

\* Open/Close overlay buffer
ToggleOverlay(f) ==
    /\ openOverlay' = IF f \in openOverlay THEN openOverlay \ {f} ELSE openOverlay \cup {f}
    /\ UNCHANGED <<nextPassID, current, passes, diskAlive, registered, obs,
                   scanPass, scanVisited, scanFailed, knownPasses, observedInPass,
                   supersededSnap, finishedOutcome, finishCount, soundComplete,
                   protocolViolation, soundLiveDeleted>>

\* Sweeper tries to delete f using ANY known pass handle (zero, foreign, active, failed, superseded, or complete)
SweepWithPass(pid, f) ==
    /\ pid \in knownPasses
    /\ f \in registered
    /\ f \notin openOverlay
    /\ IF IsMissing(pid, obs[f]) THEN
           LET unauthorized ==
                   \/ pid = Nil
                   \/ pid = ForeignPassID
                   \/ pid \in SupersededPasses
                   \/ pid \in EverFinishedFalse
                   \/ (pid \in DOMAIN passes /\ passes[pid].active)
                   \/ (pid \in DOMAIN observedInPass /\ f \in observedInPass[pid])
           IN /\ registered' = registered \ {f}
              /\ protocolViolation' = (protocolViolation \/ unauthorized)
              /\ soundLiveDeleted' = (soundLiveDeleted \/ (pid \in soundComplete /\ f \in diskAlive))
              /\ UNCHANGED <<nextPassID, current, passes, diskAlive, obs, openOverlay,
                             scanPass, scanVisited, scanFailed, knownPasses, observedInPass,
                             supersededSnap, finishedOutcome, finishCount, soundComplete>>
       ELSE UNCHANGED vars

Next ==
    \/ StartScan
    \/ \E f \in Files : ScanObserveFile(f)
    \/ ScanEncounterError
    \/ \E pid \in knownPasses, c \in BOOLEAN : FinishScan(pid, c)
    \/ \E f \in Files : WatcherCreateOrTouch(f)
    \/ \E f \in Files : DiskDelete(f)
    \/ \E f \in Files : ToggleOverlay(f)
    \/ \E pid \in knownPasses, f \in Files : SweepWithPass(pid, f)

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

\* 1. Protocol authorization protection: SweepWithPass NEVER deletes a file using
\*    a zero, foreign, active, incomplete, or superseded pass, nor any file observed
\*    (by scanner or watcher) during that pass.
ProtocolAuthorizationInv == ~protocolViolation

\* 2. Finish single-consumption and pass history immutability (explicit state-history invariant):
\*    - Every finished self pass remains inactive (~active), keeps its first recorded
\*      complete outcome forever, and was finished at most once (finishCount[pid] = 1).
\*    - Every inactive self pass has an explicit recorded finish outcome matching passes[pid].complete.
\*    - Every superseded pass is no longer current, preserves its exact [active, complete]
\*      snapshot captured upon supersession, and cannot be finished after supersession.
\*    - The foreign pass is never finished or mutated.
FinishSingleUseInv ==
    /\ \A pid \in DOMAIN finishedOutcome :
           /\ pid \in DOMAIN passes
           /\ passes[pid].owner = OwnerSelf
           /\ ~passes[pid].active
           /\ passes[pid].complete = finishedOutcome[pid]
           /\ pid \in DOMAIN finishCount
           /\ finishCount[pid] = 1
    /\ \A pid \in DOMAIN finishCount :
           /\ pid \in DOMAIN finishedOutcome
           /\ finishCount[pid] = 1
    /\ \A pid \in DOMAIN passes :
           (passes[pid].owner = OwnerSelf /\ ~passes[pid].active) =>
               /\ pid \in DOMAIN finishedOutcome
               /\ passes[pid].complete = finishedOutcome[pid]
    /\ \A pid \in DOMAIN supersededSnap :
           /\ pid \in DOMAIN passes
           /\ passes[pid].owner = OwnerSelf
           /\ pid # current
           /\ passes[pid].active = supersededSnap[pid].active
           /\ passes[pid].complete = supersededSnap[pid].complete
           /\ supersededSnap[pid].active =>
                  (pid \notin DOMAIN finishedOutcome /\ pid \notin DOMAIN finishCount /\ ~passes[pid].complete)
           /\ ~supersededSnap[pid].active =>
                  (pid \in DOMAIN finishedOutcome /\ finishedOutcome[pid] = supersededSnap[pid].complete)
    /\ ForeignPassID \notin DOMAIN finishedOutcome
    /\ ForeignPassID \notin DOMAIN finishCount
    /\ passes[ForeignPassID] = [owner |-> OwnerForeign, active |-> FALSE, complete |-> TRUE]

\* 3. Sound-scan live-file preservation: whenever a pass genuinely covered live files
\*    via scan enumeration or concurrent watcher Observe(), sweeping NEVER deletes a live file.
SoundScanNoLiveDeletionInv == ~soundLiveDeleted

\* 4. Any file observed during the current pass (by scanner or concurrent watcher)
\*    is Seen and never Missing.
CurrentObservationSafeInv ==
    \A f \in Files :
        (current # Nil /\ f \in observedInPass[current]) => (IsSeen(obs[f]) /\ ~IsMissing(current, obs[f]))

\* ==================== ACTION PROPERTIES ====================

\* 5. Step-level immutability: once a pass is inactive (~active) or superseded,
\*    neither its active flag nor its complete outcome can ever change.
FinishedAndSupersededImmutable ==
    [][\A pid \in DOMAIN passes :
        (~passes[pid].active \/ pid \in DOMAIN supersededSnap) =>
            /\ pid \in DOMAIN passes'
            /\ passes'[pid].active = passes[pid].active
            /\ passes'[pid].complete = passes[pid].complete]_vars

=============================================================================
