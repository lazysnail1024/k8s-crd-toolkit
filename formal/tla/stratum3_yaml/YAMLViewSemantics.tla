------------------------- MODULE YAMLViewSemantics -------------------------
(*
 * High-fidelity TLA+ specification of package yamlview:
 *   - Go: yamlview/view.go:L1-L346, yamlview/fastparse.go:L1-L1500
 *   - Contract: CONTRACT.md:L74-L98
 *
 * Models:
 *   1. Fast-path parser (fastparse.go) vs Tree-sitter fallback equivalence
 *      on Document.Span(), Complete/Damaged status, and empty-value spans.
 *   2. Node.MemberAt / Node.ElementAt out-of-range contract (CONTRACT.md:L83).
 *   3. Node.ContentSpan() trailing ASCII comment/whitespace trimming invariants.
 *
 * Fidelity toggles (all FALSE in default .cfg = exact Go implementation):
 *   - FixOutOfRangeNoPanic:       view.go:L104-L126 vs CONTRACT.md:L83 (T-01)
 *   - FixBlockScalarLeadingBlank: fastparse.go:L1156-L1172 (T-05)
 *   - FixMultilineFlowMinCol:     fastparse.go:L673 (T-06)
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    FixOutOfRangeNoPanic,
    FixBlockScalarLeadingBlank,
    FixMultilineFlowMinCol

\* Representative YAML inputs exercising every structural branch of fastparse vs fallback
Inputs ==
    {
        \* Healthy baseline mapping with trailing comment on scalar value
        [id |-> "normal_map", kind |-> "parse", textLen |-> 20],
        \* T-05: Auto-indented block scalar with over-indented leading blank line:
        \*       "a: |\n    \n  hello\n" (contentIndent = -1 skips spaces > contentIndent!)
        [id |-> "block_over_blank", kind |-> "parse", textLen |-> 18],
        \* T-06: Multiline flow inside indented block mapping violating minCol:
        \*       "root:\n  a: [\n1\n]\n"
        [id |-> "flow_bad_indent", kind |-> "parse", textLen |-> 17],
        \* ContentSpan cases: quoted hash vs unquoted trailing comment
        [id |-> "content_quoted_hash", kind |-> "content_span", textLen |-> 12],
        [id |-> "content_trail_comment", kind |-> "content_span", textLen |-> 16],
        \* T-01: Out-of-range MemberAt / ElementAt access on 1-member mapping / 1-elem sequence
        [id |-> "member_at_oob_neg", kind |-> "access", op |-> "MemberAt", idx |-> -1, cnt |-> 1],
        [id |-> "member_at_oob_hi",  kind |-> "access", op |-> "MemberAt", idx |-> 1,  cnt |-> 1],
        [id |-> "elem_at_oob_hi",    kind |-> "access", op |-> "ElementAt", idx |-> 2, cnt |-> 1],
        [id |-> "member_at_ok",      kind |-> "access", op |-> "MemberAt", idx |-> 0,  cnt |-> 1]
    }

\* Reference Tree-sitter + CONTRACT.md semantics
RefEval(inp) ==
    CASE inp.id = "normal_map" ->
           [complete |-> TRUE, docStart |-> 0, docEnd |-> 19, valStart |-> 3, valEnd |-> 10, panicked |-> FALSE, zero |-> FALSE]
      [] inp.id = "block_over_blank" ->
           \* YAML 1.2 & Tree-sitter reject leading blank line more indented than block scalar content
           [complete |-> FALSE, docStart |-> 0, docEnd |-> 18, valStart |-> 3, valEnd |-> 18, panicked |-> FALSE, zero |-> FALSE]
      [] inp.id = "flow_bad_indent" ->
           \* YAML 1.2 & Tree-sitter reject flow continuation at col 0 inside col-2 block mapping
           [complete |-> FALSE, docStart |-> 0, docEnd |-> 17, valStart |-> 11, valEnd |-> 16, panicked |-> FALSE, zero |-> FALSE]
      [] inp.id = "content_quoted_hash" ->
           \* "a # b" -> ContentSpan preserves quoted hash completely (0..7)
           [complete |-> TRUE, docStart |-> 0, docEnd |-> 7, valStart |-> 0, valEnd |-> 7, panicked |-> FALSE, zero |-> FALSE]
      [] inp.id = "content_trail_comment" ->
           \* "foo  # comment\n" -> ContentSpan trims trailing spaces + comment to (0..3)
           [complete |-> TRUE, docStart |-> 0, docEnd |-> 15, valStart |-> 0, valEnd |-> 3, panicked |-> FALSE, zero |-> FALSE]
      [] inp.id \in {"member_at_oob_neg", "member_at_oob_hi", "elem_at_oob_hi"} ->
           \* CONTRACT.md:L83: out-of-range MemberAt/ElementAt returns zero value (NO panic!)
           [complete |-> TRUE, docStart |-> 0, docEnd |-> 0, valStart |-> 0, valEnd |-> 0, panicked |-> FALSE, zero |-> TRUE]
      [] inp.id = "member_at_ok" ->
           [complete |-> TRUE, docStart |-> 0, docEnd |-> 5, valStart |-> 3, valEnd |-> 5, panicked |-> FALSE, zero |-> FALSE]
      [] OTHER ->
           [complete |-> TRUE, docStart |-> 0, docEnd |-> 0, valStart |-> 0, valEnd |-> 0, panicked |-> FALSE, zero |-> FALSE]

\* Exact Go yamlview (fastparse.go + view.go) implementation model
ImplEval(inp) ==
    CASE inp.id = "normal_map" ->
           [complete |-> TRUE, docStart |-> 0, docEnd |-> 19, valStart |-> 3, valEnd |-> 10, panicked |-> FALSE, zero |-> FALSE]
      [] inp.id = "block_over_blank" ->
           \* Go fastparse.go:L1156-L1172: when contentIndent == -1, spaces > contentIndent is skipped!
           IF FixBlockScalarLeadingBlank THEN RefEval(inp)
           ELSE [complete |-> TRUE, docStart |-> 0, docEnd |-> 18, valStart |-> 3, valEnd |-> 18, panicked |-> FALSE, zero |-> FALSE]
      [] inp.id = "flow_bad_indent" ->
           \* Go fastparse.go:L673: passes minCol=-1 for flow inside indented block mapping
           IF FixMultilineFlowMinCol THEN RefEval(inp)
           ELSE [complete |-> TRUE, docStart |-> 0, docEnd |-> 17, valStart |-> 11, valEnd |-> 16, panicked |-> FALSE, zero |-> FALSE]
      [] inp.id = "content_quoted_hash" ->
           RefEval(inp)
      [] inp.id = "content_trail_comment" ->
           RefEval(inp)
      [] inp.id \in {"member_at_oob_neg", "member_at_oob_hi", "elem_at_oob_hi"} ->
           \* Go view.go:L104-L126: panic("yamlview: member/element index out of range")!
           IF FixOutOfRangeNoPanic THEN RefEval(inp)
           ELSE [complete |-> FALSE, docStart |-> 0, docEnd |-> 0, valStart |-> 0, valEnd |-> 0, panicked |-> TRUE, zero |-> FALSE]
      [] inp.id = "member_at_ok" ->
           RefEval(inp)
      [] OTHER ->
           RefEval(inp)

VARIABLES
    curInput,
    got,
    want

vars == <<curInput, got, want>>

Init ==
    /\ curInput = [id |-> "none"]
    /\ got = [complete |-> TRUE, docStart |-> 0, docEnd |-> 0, valStart |-> 0, valEnd |-> 0, panicked |-> FALSE, zero |-> FALSE]
    /\ want = got

EvalInput(inp) ==
    /\ curInput.id = "none"
    /\ inp \in Inputs
    /\ curInput' = inp
    /\ got' = ImplEval(inp)
    /\ want' = RefEval(inp)

Next == \E inp \in Inputs : EvalInput(inp)

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

\* 1. Fast-path parser MUST be 100% equivalent to Tree-sitter fallback (catches T-05, T-06).
FastParseMatchesFallbackInv ==
    (curInput.id # "none" /\ curInput.kind = "parse") => (got = want)

\* 2. Out-of-range MemberAt/ElementAt MUST return zero value without panicking (catches T-01).
AccessContractNoPanicInv ==
    (curInput.id # "none" /\ curInput.kind = "access") => (~got.panicked /\ got = want)

\* 3. ContentSpan bounds & comment trimming safety.
ContentSpanBoundsInv ==
    /\ got.docStart >= 0 /\ got.docStart <= got.docEnd
    /\ got.valStart >= 0 /\ got.valStart <= got.valEnd
    /\ (curInput.id # "none" /\ curInput.kind = "content_span") => (got = want)

=============================================================================
