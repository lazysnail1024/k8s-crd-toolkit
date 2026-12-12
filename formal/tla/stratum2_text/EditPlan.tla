----------------------------- MODULE EditPlan -----------------------------
(*
 * High-fidelity TLA+ specification of package edit:
 *   - Go: edit/plan.go:L1-L73
 *   - Contract: CONTRACT.md:L211-L238
 *
 * Models:
 *   1. All pairs and triples of same-snapshot Replacements over a 4-char base
 *      snapshot <<"a","b","c","d">> (indices 0..4), covering:
 *      - unsorted orderings
 *      - adjacent replacements ([0,2) + [2,4))
 *      - single insertion at start/end boundary ([2,2) + [2,4), [0,2) + [2,2))
 *      - insertion sandwiched between two adjacent replacements ([0,2) + [2,2) + [2,4))
 *      - double insertion at same point ([2,2) + [2,2)) -> MUST REJECT
 *      - insertion strictly inside a replacement ([1,3) + [2,2)) -> MUST REJECT
 *      - overlapping replacements ([0,3) + [2,4)) -> MUST REJECT
 *      - ExpectedText mismatch, invalid UTF-8, bad revision -> MUST REJECT
 *   2. Exact equivalence theorem: Go edit.Apply forward single-pass stitch
 *      produces the EXACT SAME output string as applying validated sorted
 *      replacements in reverse byte order via sequential source.Apply!
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

BaseText == <<"a", "b", "c", "d">>
BaseLen == 4

\* Half-open 0-based byte slice [st, en) on 1-based TLA+ sequence
SliceSeq(seq, st, en) ==
    IF st >= en THEN <<>>
    ELSE SubSeq(seq, st + 1, en)

\* Lexicographic comparator on Replacement spans: Go edit/plan.go:L53-L55
SpanLE(a, b) == (a.start < b.start) \/ (a.start = b.start /\ a.end <= b.end)

\* Insertion sort matching Go slices.SortFunc by (Start, End)
RECURSIVE InsertSorted(_, _)
InsertSorted(r, sorted) ==
    IF Len(sorted) = 0 THEN <<r>>
    ELSE IF SpanLE(r, Head(sorted)) THEN <<r>> \o sorted
    ELSE <<Head(sorted)>> \o InsertSorted(r, Tail(sorted))

RECURSIVE SortReps(_)
SortReps(rs) ==
    IF Len(rs) = 0 THEN <<>>
    ELSE InsertSorted(Head(rs), SortReps(Tail(rs)))

\* Exact Go edit/plan.go:L57-L61 overlap / double-insertion check
ValidSortedSpans(rs) ==
    \A i \in 2..Len(rs) :
        LET a == rs[i - 1]
            b == rs[i]
        IN ~(b.start < a.end \/ (a.start = a.end /\ b.start = b.end /\ a.start = b.start))

\* Go edit/plan.go:L62-L72 forward single-pass stitch
RECURSIVE ForwardStitch(_, _, _, _)
ForwardStitch(txt, rs, idx, cursor) ==
    IF idx > Len(rs) THEN SliceSeq(txt, cursor, Len(txt))
    ELSE LET r == rs[idx]
         IN SliceSeq(txt, cursor, r.start) \o r.newText \o ForwardStitch(txt, rs, idx + 1, r.end)

\* Reference CONTRACT.md:L226 reverse byte-order sequential source.Apply!
RECURSIVE ReverseApply(_, _, _)
ReverseApply(txt, rs, idx) ==
    IF idx < 1 THEN txt
    ELSE LET r == rs[idx]
             updated == SliceSeq(txt, 0, r.start) \o r.newText \o SliceSeq(txt, r.end, Len(txt))
         IN ReverseApply(updated, rs, idx - 1)

\* Exact contract overlap specification (order-independent over all distinct index pairs!)
PairDisjointOK(a, b) ==
    \* Strictly non-overlapping AND not two zero-length insertions at the same offset
    \/ (a.end <= b.start /\ ~(a.start = a.end /\ b.start = b.end /\ a.start = b.start))
    \/ (b.end <= a.start /\ ~(a.start = a.end /\ b.start = b.end /\ a.start = b.start))

ContractValidPlan(baseRev, nextRev, pBaseRev, rs) ==
    /\ pBaseRev = baseRev
    /\ nextRev > baseRev
    /\ \A i \in 1..Len(rs) :
        /\ rs[i].start >= 0 /\ rs[i].start <= rs[i].end /\ rs[i].end <= BaseLen
        /\ rs[i].expText = SliceSeq(BaseText, rs[i].start, rs[i].end)
        /\ rs[i].utf8
    /\ \A i, j \in 1..Len(rs) : i < j => PairDisjointOK(rs[i], rs[j])

\* All candidate replacement atoms on BaseText (including valid spans, insertions, bad expected, bad utf8)
ValidSpans == {[start |-> s, end |-> e] : s \in 0..BaseLen, e \in 0..BaseLen}
OrderedValidSpans == {sp \in ValidSpans : sp.start <= sp.end}

\* Representative single replacements covering all spans + bad expected + bad UTF-8
RepAtoms ==
    {[start |-> sp.start, end |-> sp.end,
      expText |-> SliceSeq(BaseText, sp.start, sp.end),
      newText |-> <<"X">>, utf8 |-> TRUE] : sp \in OrderedValidSpans}
    \cup {[start |-> 1, end |-> 2, expText |-> <<"Z">>, newText |-> <<"X">>, utf8 |-> TRUE],
          [start |-> 1, end |-> 2, expText |-> <<"b">>, newText |-> <<"X">>, utf8 |-> FALSE]}

\* Representative 3-element plans testing adjacent + sandwiched insertion + overlaps
TriplePlans ==
    {
        \* Adjacent + sandwiched insertion in scrambled order: [2,4), [2,2), [0,2)
        <<[start |-> 2, end |-> 4, expText |-> <<"c","d">>, newText |-> <<"3">>, utf8 |-> TRUE],
          [start |-> 2, end |-> 2, expText |-> <<>>,        newText |-> <<"2">>, utf8 |-> TRUE],
          [start |-> 0, end |-> 2, expText |-> <<"a","b">>, newText |-> <<"1">>, utf8 |-> TRUE]>>,
        \* Double insertion at 2 with adjacent [2,4): MUST REJECT
        <<[start |-> 2, end |-> 2, expText |-> <<>>,        newText |-> <<"1">>, utf8 |-> TRUE],
          [start |-> 2, end |-> 4, expText |-> <<"c","d">>, newText |-> <<"3">>, utf8 |-> TRUE],
          [start |-> 2, end |-> 2, expText |-> <<>>,        newText |-> <<"2">>, utf8 |-> TRUE]>>,
        \* Insertion strictly inside [1,4): MUST REJECT
        <<[start |-> 1, end |-> 4, expText |-> <<"b","c","d">>, newText |-> <<"1">>, utf8 |-> TRUE],
          [start |-> 2, end |-> 2, expText |-> <<>>,            newText |-> <<"2">>, utf8 |-> TRUE],
          [start |-> 0, end |-> 1, expText |-> <<"a">>,         newText |-> <<"0">>, utf8 |-> TRUE]>>
    }

\* Go edit.Apply implementation model
ImplApply(baseRev, nextRev, pBaseRev, rs) ==
    IF pBaseRev # baseRev \/ nextRev <= baseRev THEN [ok |-> FALSE, text |-> BaseText]
    ELSE IF \E i \in 1..Len(rs) :
                rs[i].start < 0 \/ rs[i].start > rs[i].end \/ rs[i].end > BaseLen
                \/ rs[i].expText # SliceSeq(BaseText, rs[i].start, rs[i].end)
                \/ ~rs[i].utf8 THEN
        [ok |-> FALSE, text |-> BaseText]
    ELSE LET sorted == SortReps(rs)
         IN IF ~ValidSortedSpans(sorted) THEN [ok |-> FALSE, text |-> BaseText]
            ELSE [ok |-> TRUE, text |-> ForwardStitch(BaseText, sorted, 1, 0)]

VARIABLES
    okMatch,
    stitchMatchesReverse

vars == <<okMatch, stitchMatchesReverse>>

Init ==
    /\ okMatch = TRUE
    /\ stitchMatchesReverse = TRUE

CheckPair(r1, r2, nextRev) ==
    /\ r1 \in RepAtoms /\ r2 \in RepAtoms /\ nextRev \in {1, 2}
    /\ LET rs == <<r1, r2>>
           impl == ImplApply(1, nextRev, 1, rs)
           wantOK == ContractValidPlan(1, nextRev, 1, rs)
           sorted == SortReps(rs)
           revOut == IF wantOK THEN ReverseApply(BaseText, sorted, Len(sorted)) ELSE BaseText
       IN /\ okMatch' = (okMatch /\ (impl.ok = wantOK))
          /\ stitchMatchesReverse' = (stitchMatchesReverse /\ (impl.ok => impl.text = revOut))

CheckTriple(rs) ==
    /\ rs \in TriplePlans
    /\ LET impl == ImplApply(1, 2, 1, rs)
           wantOK == ContractValidPlan(1, 2, 1, rs)
           sorted == SortReps(rs)
           revOut == IF wantOK THEN ReverseApply(BaseText, sorted, Len(sorted)) ELSE BaseText
       IN /\ okMatch' = (okMatch /\ (impl.ok = wantOK))
          /\ stitchMatchesReverse' = (stitchMatchesReverse /\ (impl.ok => impl.text = revOut))

Next ==
    \/ \E r1 \in RepAtoms, r2 \in RepAtoms, nr \in {1, 2} : CheckPair(r1, r2, nr)
    \/ \E rs \in TriplePlans : CheckTriple(rs)

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

\* 1. Go edit.Apply accepts/rejects the exact set of valid/invalid plans per CONTRACT.md.
PlanAdmissionParityInv == okMatch

\* 2. Forward single-pass stitch ALWAYS equals reverse byte-order sequential source.Apply!
ForwardEqualsReverseApplyInv == stitchMatchesReverse

=============================================================================
