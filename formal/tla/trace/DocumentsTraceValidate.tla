----------------------- MODULE DocumentsTraceValidate -----------------------
(*
 * Trace validation specification checking real Go `workspace.Documents` NDJSON
 * traces emitted by formal/tla/trace_conformance_test.go against our TLA+ model.
 *)
EXTENDS Integers, Sequences, FiniteSets, Json, IOUtils, ToolkitCommon

Trace == ndJsonDeserialize(IOEnv.TRACE_PATH)

NoOpen == [present |-> FALSE]

VARIABLES
    pc,
    openBytes,
    entries,   \* Map URI -> [isOpen: BOOLEAN, openLen: Nat, openRev: Nat, readRev: Nat]
    mismatch

vars == <<pc, openBytes, entries, mismatch>>

Init ==
    /\ pc = 1
    /\ openBytes = 0
    /\ entries = [u \in {} |-> NoOpen]
    /\ mismatch = FALSE

OpenCount(ent) == Cardinality({u \in DOMAIN ent : ent[u].isOpen})

Step ==
    /\ pc <= Len(Trace)
    /\ LET ev == Trace[pc]
           op == ev.op
           u == ev.uri
       IN IF op = "open" THEN
              IF ~ev.ok THEN
                  /\ mismatch' = (mismatch \/ ev.openBytes # openBytes \/ ev.openCount # OpenCount(entries))
                  /\ pc' = pc + 1
                  /\ UNCHANGED <<openBytes, entries>>
              ELSE
                  LET newBytes == openBytes + ev.len
                      newEnt == MapPut(entries, u, [isOpen |-> TRUE, openLen |-> ev.len, openRev |-> ev.rev, readRev |-> 0])
                      okMatch ==
                          /\ ~(u \in DOMAIN entries /\ entries[u].isOpen)
                          /\ ev.openBytes = newBytes
                          /\ ev.openCount = OpenCount(newEnt)
                  IN /\ openBytes' = newBytes
                     /\ entries' = newEnt
                     /\ mismatch' = (mismatch \/ ~okMatch)
                     /\ pc' = pc + 1
          ELSE IF op = "change" THEN
              IF ~ev.ok THEN
                  /\ mismatch' = (mismatch \/ ev.openBytes # openBytes \/ ev.openCount # OpenCount(entries))
                  /\ pc' = pc + 1
                  /\ UNCHANGED <<openBytes, entries>>
              ELSE
                  LET old == entries[u]
                      newBytes == openBytes + (ev.len - old.openLen)
                      newEnt == MapPut(entries, u, [isOpen |-> TRUE, openLen |-> ev.len, openRev |-> ev.rev, readRev |-> 0])
                      okMatch ==
                          /\ u \in DOMAIN entries /\ old.isOpen /\ ev.rev > old.openRev
                          /\ ev.openBytes = newBytes
                          /\ ev.openCount = OpenCount(newEnt)
                  IN /\ openBytes' = newBytes
                     /\ entries' = newEnt
                     /\ mismatch' = (mismatch \/ ~okMatch)
                     /\ pc' = pc + 1
          ELSE IF op = "beginRead" THEN
              IF ~ev.ok THEN
                  /\ mismatch' = (mismatch \/ ev.openBytes # openBytes \/ ev.openCount # OpenCount(entries))
                  /\ pc' = pc + 1
                  /\ UNCHANGED <<openBytes, entries>>
              ELSE
                  LET newEnt == MapPut(entries, u, [isOpen |-> FALSE, openLen |-> 0, openRev |-> 0, readRev |-> ev.rev])
                      okMatch ==
                          /\ ~(u \in DOMAIN entries /\ entries[u].isOpen)
                          /\ ev.openBytes = openBytes
                          /\ ev.openCount = OpenCount(newEnt)
                  IN /\ entries' = newEnt
                     /\ mismatch' = (mismatch \/ ~okMatch)
                     /\ pc' = pc + 1
                     /\ UNCHANGED openBytes
          ELSE IF op = "publishRead" THEN
              LET validTicket == u \in DOMAIN entries /\ ~entries[u].isOpen /\ ev.rev # 0 /\ entries[u].readRev = ev.rev
              IN IF ~validTicket THEN
                     /\ mismatch' = (mismatch \/ ev.ok \/ ev.openBytes # openBytes \/ ev.openCount # OpenCount(entries))
                     /\ pc' = pc + 1
                     /\ UNCHANGED <<openBytes, entries>>
                 ELSE
                     \* Valid ticket ALWAYS consumed even if PublishRead returned error (ErrLimit/ErrUTF8)
                     LET newEnt == MapDel(entries, u)
                         okMatch == ev.openBytes = openBytes /\ ev.openCount = OpenCount(newEnt)
                     IN /\ entries' = newEnt
                        /\ mismatch' = (mismatch \/ ~okMatch)
                        /\ pc' = pc + 1
                        /\ UNCHANGED openBytes
          ELSE IF op = "discardRead" THEN
              LET validTicket == u \in DOMAIN entries /\ ~entries[u].isOpen /\ ev.rev # 0 /\ entries[u].readRev = ev.rev
              IN IF ~validTicket THEN
                     /\ mismatch' = (mismatch \/ ev.ok \/ ev.openCount # OpenCount(entries))
                     /\ pc' = pc + 1
                     /\ UNCHANGED <<openBytes, entries>>
                 ELSE
                     LET newEnt == MapDel(entries, u)
                     IN /\ entries' = newEnt
                        /\ mismatch' = (mismatch \/ ~ev.ok \/ ev.openCount # OpenCount(newEnt))
                        /\ pc' = pc + 1
                        /\ UNCHANGED openBytes
          ELSE IF op = "invalidate" THEN
              LET newEnt == IF u \in DOMAIN entries /\ ~entries[u].isOpen THEN MapDel(entries, u) ELSE entries
              IN /\ entries' = newEnt
                 /\ mismatch' = (mismatch \/ ev.openBytes # openBytes \/ ev.openCount # OpenCount(newEnt))
                 /\ pc' = pc + 1
                 /\ UNCHANGED openBytes
          ELSE IF op = "close" THEN
              IF u \in DOMAIN entries THEN
                  LET old == entries[u]
                      newBytes == IF old.isOpen THEN openBytes - old.openLen ELSE openBytes
                      newEnt == MapDel(entries, u)
                  IN /\ openBytes' = newBytes
                     /\ entries' = newEnt
                     /\ mismatch' = (mismatch \/ ev.ok # old.isOpen \/ ev.openBytes # newBytes \/ ev.openCount # OpenCount(newEnt))
                     /\ pc' = pc + 1
              ELSE
                  /\ mismatch' = (mismatch \/ ev.ok \/ ev.openBytes # openBytes \/ ev.openCount # OpenCount(entries))
                  /\ pc' = pc + 1
                  /\ UNCHANGED <<openBytes, entries>>
          ELSE
              /\ mismatch' = TRUE
              /\ pc' = pc + 1
              /\ UNCHANGED <<openBytes, entries>>

Done == pc > Len(Trace) /\ UNCHANGED vars
Next == Step \/ Done
Spec == Init /\ [][Next]_vars

TraceConformsInv == ~mismatch

=============================================================================
