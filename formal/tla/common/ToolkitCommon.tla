--------------------------- MODULE ToolkitCommon ---------------------------
(*
 * Shared pure TLA+ utility operators for k8s-crd-toolkit formal specifications.
 * Strictly ASCII-only to satisfy tools/devtool lint-repo hygiene rules.
 *)
EXTENDS Integers, Sequences, FiniteSets

Min(a, b) == IF a <= b THEN a ELSE b
Max(a, b) == IF a >= b THEN a ELSE b

Range(s) == {s[i] : i \in 1..Len(s)}

SeqContains(s, x) == \E i \in 1..Len(s) : s[i] = x

SeqPrepend(x, s) == <<x>> \o s

SeqRemoveAt(s, idx) ==
    IF idx < 1 \/ idx > Len(s) THEN s
    ELSE SubSeq(s, 1, idx - 1) \o SubSeq(s, idx + 1, Len(s))

SeqReplaceAt(s, idx, val) ==
    [i \in 1..Len(s) |-> IF i = idx THEN val ELSE s[i]]

SeqFirstIndex(s, x) ==
    IF ~SeqContains(s, x) THEN 0
    ELSE CHOOSE i \in 1..Len(s) :
        s[i] = x /\ \A j \in 1..(i - 1) : s[j] # x

SeqRemoveFirst(s, x) ==
    LET idx == SeqFirstIndex(s, x)
    IN IF idx = 0 THEN s ELSE SeqRemoveAt(s, idx)

RECURSIVE SeqDedupRec(_, _)
SeqDedupRec(s, acc) ==
    IF Len(s) = 0 THEN acc
    ELSE LET h == Head(s)
             t == Tail(s)
         IN IF SeqContains(acc, h)
            THEN SeqDedupRec(t, acc)
            ELSE SeqDedupRec(t, Append(acc, h))

SeqDedup(s) == SeqDedupRec(s, <<>>)

MapPut(f, k, v) ==
    [x \in (DOMAIN f \cup {k}) |-> IF x = k THEN v ELSE f[x]]

MapDel(f, k) ==
    [x \in (DOMAIN f \ {k}) |-> f[x]]

MapGetOr(f, k, def) ==
    IF k \in DOMAIN f THEN f[k] ELSE def

RECURSIVE SumSet(_, _)
SumSet(S, fn) ==
    IF S = {} THEN 0
    ELSE LET x == CHOOSE e \in S : TRUE
         IN fn[x] + SumSet(S \ {x}, fn)

BagCount(s, x) ==
    Cardinality({i \in 1..Len(s) : s[i] = x})

SameBag(s1, s2) ==
    /\ Len(s1) = Len(s2)
    /\ \A x \in Range(s1) \cup Range(s2) : BagCount(s1, x) = BagCount(s2, x)

=============================================================================
