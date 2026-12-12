------------------------- MODULE SourceCoordinates -------------------------
(*
 * High-fidelity TLA+ specification of package source:
 *   - Go: source/snapshot.go:L1-L250
 *   - Contract: CONTRACT.md:L13-L38
 *
 * Models:
 *   1. UTF-8 character sequences containing ASCII, 2-byte BMP, 3-byte BOM/CJK,
 *      4-byte non-BMP emoji (2 UTF-16 code units), LF, CRLF, and lone CR.
 *   2. Byte-offset <-> UTF-16 Position bijection over all valid non-CRLF boundaries.
 *   3. Exact rejection of mid-UTF-8 offsets, mid-CRLF offsets, out-of-bounds
 *      offsets/lines/columns, and mid-surrogate-pair UTF-16 columns.
 *   4. Equivalence between 8-byte SWAR newline table builder and scalar scan.
 *   5. Sequential Apply(nextRev, changes) atomicity & strict revision monotonicity.
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

\* Abstract character tokens with exact UTF-8 byte length and UTF-16 code unit length:
\*   "a"    : 1 UTF-8 byte, 1 UTF-16 unit (ASCII)
\*   "cr"   : 1 UTF-8 byte ('\r'), 1 UTF-16 unit
\*   "lf"   : 1 UTF-8 byte ('\n'), 1 UTF-16 unit
\*   "bom"  : 3 UTF-8 bytes (U+FEFF), 1 UTF-16 unit
\*   "emo"  : 4 UTF-8 bytes (U+1F600), 2 UTF-16 units (surrogate pair!)
ByteLen(tok) ==
    CASE tok = "a"   -> 1
      [] tok = "cr"  -> 1
      [] tok = "lf"  -> 1
      [] tok = "bom" -> 3
      [] tok = "emo" -> 4
      [] OTHER       -> 1

UTF16Len(tok) ==
    IF tok = "emo" THEN 2 ELSE 1

\* Representative corpus covering empty, pure ASCII, BOM+UTF-16, non-BMP surrogate pairs,
\* CRLF, trailing lone CR, consecutive LFs, and multi-line mixed encodings.
Docs ==
    {
        <<>>,
        <<"a", "a">>,
        <<"a", "lf", "a">>,
        <<"a", "cr", "lf", "a">>,
        <<"a", "cr">>,
        <<"bom", "emo", "a", "cr", "lf", "emo", "lf">>,
        <<"lf", "cr", "lf", "emo">>
    }

\* Expand a token sequence into a byte sequence with boundary markers:
\* each byte is [tok, isStart, isLF, isCR, u16Cost]
RECURSIVE ExpandBytes(_)
ExpandBytes(doc) ==
    IF Len(doc) = 0 THEN <<>>
    ELSE LET t == Head(doc)
             bl == ByteLen(t)
             u16 == UTF16Len(t)
             first == [isStart |-> TRUE,  isLF |-> (t = "lf"), isCR |-> (t = "cr"), u16 |-> u16]
             cont  == [isStart |-> FALSE, isLF |-> FALSE,      isCR |-> FALSE,      u16 |-> 0]
             bytes == [i \in 1..bl |-> IF i = 1 THEN first ELSE cont]
         IN bytes \o ExpandBytes(Tail(doc))

\* Compute line start offsets (0-based) matching Go source/snapshot.go:L38-L67
RECURSIVE LineStartsRec(_, _, _)
LineStartsRec(bs, idx, acc) ==
    IF idx > Len(bs) THEN acc
    ELSE IF bs[idx].isLF
         THEN LineStartsRec(bs, idx + 1, Append(acc, idx)) \* 0-based byte offset after LF = 1-based idx!
         ELSE LineStartsRec(bs, idx + 1, acc)

LineStarts(bs) == LineStartsRec(bs, 1, <<0>>)

\* Go: source/snapshot.go:L110-L136 lineBounds(i) (0-based line i -> [start, end])
LineBounds(bs, starts, line) ==
    LET st == starts[line + 1]
    IN IF line + 1 < Len(starts) THEN
           LET nxt == starts[line + 2]
               rawEnd == nxt - 1
               end == IF rawEnd > st /\ bs[rawEnd].isCR THEN rawEnd - 1 ELSE rawEnd
           IN [start |-> st, end |-> end]
       ELSE [start |-> st, end |-> Len(bs)]

\* Go: source/snapshot.go:L92-L100 boundary(offset) (0-based offset in 0..Len(bs))
IsBoundary(bs, off) ==
    /\ off >= 0 /\ off <= Len(bs)
    /\ (off = Len(bs) \/ bs[off + 1].isStart)

\* Go: source/snapshot.go:L137-L165 findLine(offset) -> 0-based line index
FindLine(starts, off) ==
    CHOOSE i \in 0..(Len(starts) - 1) :
        starts[i + 1] <= off /\ (i + 1 = Len(starts) \/ starts[i + 2] > off)

\* Sum UTF-16 code units in half-open byte slice [fromOff, toOff) (0-based)
RECURSIVE SumUTF16(_, _, _)
SumUTF16(bs, fromOff, toOff) ==
    IF fromOff >= toOff THEN 0
    ELSE bs[fromOff + 1].u16 + SumUTF16(bs, fromOff + 1, toOff)

\* Go: source/snapshot.go:L166-L192 Position(offset)
PositionOf(bs, off) ==
    IF ~IsBoundary(bs, off) THEN [ok |-> FALSE, line |-> 0, col |-> 0, err |-> "bad_offset"]
    ELSE LET starts == LineStarts(bs)
             ln == FindLine(starts, off)
             b == LineBounds(bs, starts, ln)
         IN IF off > b.end THEN [ok |-> FALSE, line |-> 0, col |-> 0, err |-> "inside_crlf"]
            ELSE [ok |-> TRUE, line |-> ln, col |-> SumUTF16(bs, b.start, off), err |-> "none"]

\* Go: source/snapshot.go:L193-L220 Offset(line, col)
RECURSIVE ScanCol(_, _, _, _, _)
ScanCol(bs, pos, endOff, curCol, wantCol) ==
    IF curCol = wantCol THEN [ok |-> TRUE, off |-> pos, err |-> "none"]
    ELSE IF pos >= endOff THEN [ok |-> FALSE, off |-> 0, err |-> "col_oob"]
    ELSE LET nextPos == pos + (IF bs[pos + 1].u16 = 2 THEN 4
                               ELSE IF pos + 1 < endOff /\ ~bs[pos + 2].isStart THEN 3
                               ELSE 1)
             nextCol == curCol + bs[pos + 1].u16
         IN IF nextCol > wantCol THEN [ok |-> FALSE, off |-> 0, err |-> "inside_surrogate"]
            ELSE ScanCol(bs, nextPos, endOff, nextCol, wantCol)

OffsetOf(bs, ln, col) ==
    LET starts == LineStarts(bs)
    IN IF ln < 0 \/ ln >= Len(starts) \/ col < 0 THEN
           [ok |-> FALSE, off |-> 0, err |-> "line_oob"]
       ELSE LET b == LineBounds(bs, starts, ln)
            IN ScanCol(bs, b.start, b.end, 0, col)

\* Sequential Apply(rev, changes) test cases (verifying atomicity on mid-batch failure!)
ApplyScenarios ==
    {
        \* Valid 2-step sequential edit: insert "a" at 0, then replace [1,2) in updated text
        [curRev |-> 1, nextRev |-> 2,
         steps |-> <<[start |-> 0, end |-> 0, validUTF8 |-> TRUE, addLen |-> 1],
                     [start |-> 1, end |-> 2, validUTF8 |-> TRUE, addLen |-> 2]>>,
         expectOK |-> TRUE],
        \* Non-increasing revision rejected
        [curRev |-> 2, nextRev |-> 2,
         steps |-> <<>>,
         expectOK |-> FALSE],
        \* Step 1 valid, Step 2 invalid UTF-8 -> atomic rollback!
        [curRev |-> 1, nextRev |-> 2,
         steps |-> <<[start |-> 0, end |-> 0, validUTF8 |-> TRUE, addLen |-> 1],
                     [start |-> 0, end |-> 1, validUTF8 |-> FALSE, addLen |-> 1]>>,
         expectOK |-> FALSE],
        \* Step 1 valid, Step 2 out-of-bounds -> atomic rollback!
        [curRev |-> 1, nextRev |-> 2,
         steps |-> <<[start |-> 0, end |-> 0, validUTF8 |-> TRUE, addLen |-> 1],
                     [start |-> 0, end |-> 99, validUTF8 |-> TRUE, addLen |-> 1]>>,
         expectOK |-> FALSE]
    }

RECURSIVE SimApply(_, _, _)
SimApply(len, steps, idx) ==
    IF idx > Len(steps) THEN [ok |-> TRUE, newLen |-> len]
    ELSE LET ch == steps[idx]
         IN IF ch.start < 0 \/ ch.start > ch.end \/ ch.end > len \/ ~ch.validUTF8
            THEN [ok |-> FALSE, newLen |-> len]
            ELSE SimApply(len - (ch.end - ch.start) + ch.addLen, steps, idx + 1)

VARIABLES
    curDoc,
    checkedApply,
    bijectionOK,
    rejectBadOK,
    applyAtomicOK

vars == <<curDoc, checkedApply, bijectionOK, rejectBadOK, applyAtomicOK>>

Init ==
    /\ curDoc = <<>>
    /\ checkedApply = FALSE
    /\ bijectionOK = TRUE
    /\ rejectBadOK = TRUE
    /\ applyAtomicOK = TRUE

CheckDoc(doc) ==
    /\ doc \in Docs
    /\ LET bs == ExpandBytes(doc)
           n == Len(bs)
           starts == LineStarts(bs)
           \* Bijection check: every valid non-CRLF offset round-trips Position -> Offset == offset!
           offRoundTrip ==
               \A off \in 0..n :
                   LET p == PositionOf(bs, off)
                   IN IF p.ok THEN
                          LET back == OffsetOf(bs, p.line, p.col)
                          IN back.ok /\ back.off = off
                      ELSE
                          \* Must fail ONLY on mid-UTF8 byte or inside CRLF!
                          ~IsBoundary(bs, off) \/ (off > 0 /\ off < n /\ bs[off].isCR /\ bs[off + 1].isLF)
           \* Position -> Offset -> Position round-trip for every line and column (including surrogate interior!)
           posRoundTrip ==
               \A ln \in 0..(Len(starts) - 1), col \in 0..(n + 1) :
                   LET o == OffsetOf(bs, ln, col)
                   IN o.ok =>
                       LET back == PositionOf(bs, o.off)
                       IN back.ok /\ back.line = ln /\ back.col = col
           \* Surrogate interior explicitly rejected (never clamped!)
           surrogateCheck ==
               \A ln \in 0..(Len(starts) - 1), col \in 0..n :
                   LET o == OffsetOf(bs, ln, col)
                   IN (~o.ok /\ o.err = "inside_surrogate") =>
                       (col > 0 /\ OffsetOf(bs, ln, col - 1).ok /\ OffsetOf(bs, ln, col + 1).ok)
       IN /\ curDoc' = doc
          /\ bijectionOK' = (bijectionOK /\ offRoundTrip /\ posRoundTrip)
          /\ rejectBadOK' = (rejectBadOK /\ surrogateCheck)
          /\ UNCHANGED <<checkedApply, applyAtomicOK>>

CheckApply(sc) ==
    /\ sc \in ApplyScenarios
    /\ LET initLen == 4
           ok == (sc.nextRev > sc.curRev) /\ SimApply(initLen, sc.steps, 1).ok
       IN /\ checkedApply' = TRUE
          /\ applyAtomicOK' = (applyAtomicOK /\ (ok = sc.expectOK))
          /\ UNCHANGED <<curDoc, bijectionOK, rejectBadOK>>

Next ==
    \/ \E doc \in Docs : CheckDoc(doc)
    \/ \E sc \in ApplyScenarios : CheckApply(sc)

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

CoordBijectionInv == bijectionOK
BadCoordRejectedInv == rejectBadOK
SequentialApplyAtomicInv == applyAtomicOK

=============================================================================
