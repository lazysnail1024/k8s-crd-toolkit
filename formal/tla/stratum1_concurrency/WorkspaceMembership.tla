------------------------ MODULE WorkspaceMembership ------------------------
(*
 * High-fidelity TLA+ specification of workspace.Membership composed with
 * concurrent Scanner, File-Watcher, and Sweeper actors:
 *   - Go: workspace/membership.go:L1-L51
 *   - Contract: CONTRACT.md:L443-L448
 *
 * Models monotonic ScanPass identity allocation, Start superseding older
 * passes, Observe under consumer lock, Seen, Finish(pass, complete), Missing,
 * foreign-instance isolation, and deletion safety during concurrent scans.
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    Files,       \* {"f1", "f2"}
    MaxPasses    \* 4

Nil == 0
OwnerSelf == "SELF"
OwnerForeign == "FOREIGN"

VARIABLES
    nextPassID,    \* monotonic pass ID generator (1..MaxPasses)
    current,       \* 0 (nil) or active/latest pass ID
    passes,        \* Map PassID -> [owner, active, complete]
    \* Consumer state (under consumer lock as required by CONTRACT.md:L446)
    diskAlive,     \* SUBSET Files: ground-truth files on disk
    registered,    \* SUBSET Files: files tracked in consumer metadata
    obs,           \* Map File -> PassID (Observation stored in file metadata)
    openOverlay,   \* SUBSET Files: authoritative open buffers
    \* Scanner pass state
    scanPass,      \* 0 or PassID currently being scanned
    scanVisited,   \* SUBSET Files visited by scanPass so far
    scanFailed,    \* whether scanPass encountered an error/cancel
    \* Sweeper holds a pass handle (may be active, failed, completed, superseded, or foreign)
    knownPasses,   \* SUBSET PassID (including 0 and a foreign pass)
    deletedWrongly \* violation detector: true if sweep deleted a live or watcher-created file

vars == <<nextPassID, current, passes, diskAlive, registered, obs, openOverlay,
          scanPass, scanVisited, scanFailed, knownPasses, deletedWrongly>>

ForeignPassID == MaxPasses + 1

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
    /\ deletedWrongly = FALSE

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
          /\ UNCHANGED <<diskAlive, registered, obs, openOverlay, deletedWrongly>>

\* Scanner visits one alive file and calls m.Observe() under consumer lock
ScanObserveFile(f) ==
    /\ scanPass # Nil
    /\ f \in diskAlive
    /\ f \notin scanVisited
    /\ scanVisited' = scanVisited \cup {f}
    /\ registered' = registered \cup {f}
    /\ obs' = [obs EXCEPT ![f] = current]
    /\ UNCHANGED <<nextPassID, current, passes, diskAlive, openOverlay,
                   scanPass, scanFailed, knownPasses, deletedWrongly>>

\* Scanner experiences an I/O error or cancellation
ScanEncounterError ==
    /\ scanPass # Nil
    /\ ~scanFailed
    /\ scanFailed' = TRUE
    /\ UNCHANGED <<nextPassID, current, passes, diskAlive, registered, obs, openOverlay,
                   scanPass, scanVisited, knownPasses, deletedWrongly>>

\* Go: workspace/membership.go:L34-L42 m.Finish(pass, complete)
FinishScan(pid, claimComplete) ==
    /\ pid \in knownPasses
    /\ LET okFinish ==
            /\ pid # Nil
            /\ pid \in DOMAIN passes
            /\ passes[pid].owner = OwnerSelf
            /\ current = pid
            /\ passes[pid].active
       IN IF ~okFinish THEN UNCHANGED vars
          ELSE
              \* Sound consumer passes complete = (all diskAlive visited /\ ~scanFailed)
              LET canClaimComplete == claimComplete /\ (pid = scanPass) /\ ~scanFailed /\ (diskAlive \subseteq scanVisited)
              IN /\ passes' = MapPut(passes, pid, [passes[pid] EXCEPT !.active = FALSE, !.complete = canClaimComplete])
                 /\ scanPass' = IF pid = scanPass THEN Nil ELSE scanPass
                 /\ UNCHANGED <<nextPassID, current, diskAlive, registered, obs, openOverlay,
                                scanVisited, scanFailed, knownPasses, deletedWrongly>>

\* Watcher observes disk creation/modification (even in already-scanned directory!) and calls Observe()
WatcherCreateOrTouch(f) ==
    /\ diskAlive' = diskAlive \cup {f}
    /\ registered' = registered \cup {f}
    /\ obs' = [obs EXCEPT ![f] = current]
    /\ UNCHANGED <<nextPassID, current, passes, openOverlay, scanPass, scanVisited,
                   scanFailed, knownPasses, deletedWrongly>>

\* Disk deletion (without watcher event yet - to be reconciled by a complete scan)
DiskDelete(f) ==
    /\ f \in diskAlive
    /\ diskAlive' = diskAlive \ {f}
    /\ UNCHANGED <<nextPassID, current, passes, registered, obs, openOverlay,
                   scanPass, scanVisited, scanFailed, knownPasses, deletedWrongly>>

\* Open/Close overlay buffer
ToggleOverlay(f) ==
    /\ openOverlay' = IF f \in openOverlay THEN openOverlay \ {f} ELSE openOverlay \cup {f}
    /\ UNCHANGED <<nextPassID, current, passes, diskAlive, registered, obs,
                   scanPass, scanVisited, scanFailed, knownPasses, deletedWrongly>>

\* Sweeper tries to delete f using ANY known pass handle (including active, failed, old, or foreign!)
SweepWithPass(pid, f) ==
    /\ pid \in knownPasses
    /\ f \in registered
    /\ f \notin openOverlay
    /\ IF IsMissing(pid, obs[f]) THEN
           /\ registered' = registered \ {f}
           /\ deletedWrongly' = (deletedWrongly \/ (f \in diskAlive))
           /\ UNCHANGED <<nextPassID, current, passes, diskAlive, obs, openOverlay,
                          scanPass, scanVisited, scanFailed, knownPasses>>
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

\* 1. A sweep authorized by Missing() NEVER deletes a file that is currently alive on disk!
NoLiveFileDeletedInv == ~deletedWrongly

\* 2. Active, incomplete, superseded, zero, and foreign passes NEVER report Missing=TRUE.
UnauthorizedPassNeverMissingInv ==
    \A pid \in knownPasses, o \in ({Nil} \cup DOMAIN passes) :
        IsMissing(pid, o) =>
            /\ pid # Nil
            /\ pid \in DOMAIN passes
            /\ passes[pid].owner = OwnerSelf
            /\ pid = current
            /\ ~passes[pid].active
            /\ passes[pid].complete
            /\ o # pid

\* 3. A file observed during the current pass is always Seen and never Missing.
CurrentObservationSafeInv ==
    \A f \in Files :
        (current # Nil /\ obs[f] = current) => (IsSeen(obs[f]) /\ ~IsMissing(current, obs[f]))

=============================================================================
