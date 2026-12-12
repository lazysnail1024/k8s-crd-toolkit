--------------------- MODULE SchemaValidateSemantics ---------------------
(*
 * High-fidelity TLA+ specification of package schemavalidate:
 *   - Go: schemavalidate/validate.go:L19-L822
 *
 * Models:
 *   - Kleene 3-valued fast evaluator eval(s, v, memo, depth) -> (valid, ok)
 *   - Memo keying: (schemaID, ptr, tagged = 2*len | isSlice) for maps and
 *     non-empty slices; no memoization for primitives or empty slices;
 *     cache written ONLY when ok = TRUE (no cycle/unsupported pollution).
 *   - Depth cutoff maxEvalDepth (scaled 200 -> MaxEvalDepth = 3) falling back
 *     to reference validator (with ref-cycle detection -> invalid).
 *   - Structured DraftVersion-based keyword gating matching validate.go:L406 & L642:
 *       * RefIgnoresSiblings(draft) == draft < 2019 (Draft 0/4/6/7 ignore $ref siblings;
 *         Draft 2019/2020 evaluate siblings)
 *       * UsesDraft2020Items(draft) == draft >= 2020 (Draft 2020 uses prefixItems/items2020;
 *         Draft 0/4/6/7/2019 use legacy items/additionalItems)
 *   - AnyOf 3-valued disjunction (unknown \/ true = true; unknown \/ false = unknown),
 *     OneOf exact-1 short-circuit (>1 -> false, any unknown -> unknown).
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    MaxEvalDepth       \* 3 (scaled from 200)

Nil == "NIL"

\* Structured DraftVersion gating rules (matching Go schemavalidate/validate.go:L406, L642
\* and github.com/santhosh-tekuri/jsonschema/v6 validator.go):
RefIgnoresSiblings(draft) == draft < 2019
UsesDraft2020Items(draft) == draft >= 2020

\* Structured schema catalog parameterized by DraftVersion \in {0, 7, 2019, 2020}:
SchemaDefs ==
    [
        S_LeafStr      |-> [kind |-> "type",   draft |-> 2020, wantType |-> "str"],
        S_LeafInt      |-> [kind |-> "type",   draft |-> 2020, wantType |-> "int"],
        S_Unsup        |-> [kind |-> "unsup",  draft |-> 2020],
        S_Cycle        |-> [kind |-> "cycle",  draft |-> 2020],
        S_ObjShared    |-> [kind |-> "obj",    draft |-> 2020],
        S_AnyOf        |-> [kind |-> "anyOf",  draft |-> 2020],
        S_OneOf        |-> [kind |-> "oneOf",  draft |-> 2020],
        S_OneOfDup     |-> [kind |-> "oneOfD", draft |-> 2020],
        \* $ref + sibling const="only" across all draft tiers (0, 7, 2019, 2020)
        S_Draft0Ref    |-> [kind |-> "refSib", draft |-> 0,    target |-> "S_LeafStr", sibVal |-> "only"],
        S_Draft7Ref    |-> [kind |-> "refSib", draft |-> 7,    target |-> "S_LeafStr", sibVal |-> "only"],
        S_Draft2019Ref |-> [kind |-> "refSib", draft |-> 2019, target |-> "S_LeafStr", sibVal |-> "only"],
        S_Draft2020Ref |-> [kind |-> "refSib", draft |-> 2020, target |-> "S_LeafStr", sibVal |-> "only"],
        \* Array tuple keywords gated by DraftVersion < 2020 vs >= 2020:
        \*   legacy items=[S_LeafStr] + additionalItems=S_LeafInt vs prefixItems=[S_LeafInt] + items2020=S_LeafStr
        S_ArrDraft0    |-> [kind |-> "arr",    draft |-> 0],
        S_ArrDraft2019 |-> [kind |-> "arr",    draft |-> 2019],
        S_ArrDraft2020 |-> [kind |-> "arr",    draft |-> 2020]
    ]

SchemaIDs == DOMAIN SchemaDefs

\* Immutable test document values with explicit pointer identities (ptr=0 for primitives/empty slice)
DocValues ==
    {
        [kind |-> "str", val |-> "only", ptr |-> 0],
        [kind |-> "str", val |-> "other", ptr |-> 0],
        [kind |-> "int", val |-> 1, ptr |-> 0],
        [kind |-> "obj", ptr |-> 10, fields |-> [k |-> [kind |-> "str", val |-> "only", ptr |-> 0]]],
        [kind |-> "obj", ptr |-> 11, fields |-> [k |-> [kind |-> "int", val |-> 1, ptr |-> 0]]],
        [kind |-> "obj", ptr |-> 12, fields |-> [k |-> [kind |-> "str", val |-> "only", ptr |-> 0],
                                                 x |-> [kind |-> "int", val |-> 1, ptr |-> 0]]],
        \* Non-empty arrays and sub-slices sharing ptr=20 with different len!
        [kind |-> "arr", ptr |-> 20, elems |-> <<[kind |-> "str", val |-> "only", ptr |-> 0],
                                                 [kind |-> "int", val |-> 1, ptr |-> 0]>>],
        [kind |-> "arr", ptr |-> 20, elems |-> <<[kind |-> "str", val |-> "only", ptr |-> 0]>>],
        [kind |-> "arr", ptr |-> 21, elems |-> <<[kind |-> "int", val |-> 1, ptr |-> 0],
                                                 [kind |-> "str", val |-> "only", ptr |-> 0]>>],
        \* Empty array (ptr=0 -> never memoized)
        [kind |-> "arr", ptr |-> 0, elems |-> <<>>]
    }

\* Go: schemavalidate/validate.go:L322-L335 memoKey computation
CanMemo(v) ==
    \/ (v.kind = "obj" /\ v.ptr # 0)
    \/ (v.kind = "arr" /\ Len(v.elems) > 0 /\ v.ptr # 0)

MemoKey(sid, v) ==
    IF v.kind = "obj"
    THEN [s |-> sid, ptr |-> v.ptr, tagged |-> 2 * Cardinality(DOMAIN v.fields)]
    ELSE [s |-> sid, ptr |-> v.ptr, tagged |-> 2 * Len(v.elems) + 1]

\* Reference jsonschema/v6 validator with explicit ref-cycle set and DraftVersion keyword gating
RECURSIVE RefEval(_, _, _)
RefEval(sid, v, seen) ==
    IF <<sid, v>> \in seen THEN FALSE \* jsonschema/v6 kind.RefCycle -> invalid
    ELSE LET nxt == seen \cup {<<sid, v>>}
             def == SchemaDefs[sid]
         IN CASE def.kind = "type"   -> v.kind = def.wantType
              [] def.kind = "unsup"  -> (v.kind = "str" /\ v.val = "only")
              [] def.kind = "cycle"  -> RefEval("S_Cycle", v, nxt)
              [] def.kind = "obj"    ->
                   /\ v.kind = "obj"
                   /\ "k" \in DOMAIN v.fields
                   /\ \A fk \in DOMAIN v.fields :
                        IF fk = "k" THEN RefEval("S_LeafStr", v.fields[fk], nxt) ELSE FALSE
              [] def.kind = "anyOf"  ->
                   RefEval("S_Unsup", v, nxt) \/ RefEval("S_ObjShared", v, nxt)
              [] def.kind = "oneOf"  ->
                   (RefEval("S_ObjShared", v, nxt) /\ ~RefEval("S_LeafInt", v, nxt))
                   \/ (~RefEval("S_ObjShared", v, nxt) /\ RefEval("S_LeafInt", v, nxt))
              [] def.kind = "oneOfD" -> FALSE
              [] def.kind = "refSib" ->
                   LET r == RefEval(def.target, v, nxt)
                   IN IF RefIgnoresSiblings(def.draft) THEN r
                      ELSE r /\ (v.kind = "str" /\ v.val = def.sibVal)
              [] def.kind = "arr"    ->
                   /\ v.kind = "arr"
                   /\ IF UsesDraft2020Items(def.draft) THEN
                          \* Draft 2020-12: prefixItems=[S_LeafInt], items2020=S_LeafStr
                          /\ (Len(v.elems) >= 1 => RefEval("S_LeafInt", v.elems[1], nxt))
                          /\ \A i \in 2..Len(v.elems) : RefEval("S_LeafStr", v.elems[i], nxt)
                      ELSE
                          \* Draft < 2020 (including 0, 7, 2019): items=[S_LeafStr], additionalItems=S_LeafInt
                          /\ (Len(v.elems) >= 1 => RefEval("S_LeafStr", v.elems[1], nxt))
                          /\ \A i \in 2..Len(v.elems) : RefEval("S_LeafInt", v.elems[i], nxt)
              [] OTHER -> FALSE

\* Exact Go schemavalidate/validate.go:L305-L690 tri-state evaluator returning [valid, ok, memo]
RECURSIVE FastEval(_, _, _, _)
FastEval(sid, v, memo, depth) ==
    IF depth > MaxEvalDepth THEN [valid |-> FALSE, ok |-> FALSE, memo |-> memo]
    ELSE LET def == SchemaDefs[sid]
         IN IF def.kind = "unsup" THEN [valid |-> FALSE, ok |-> FALSE, memo |-> memo]
            ELSE IF CanMemo(v) /\ MemoKey(sid, v) \in DOMAIN memo THEN
                 [valid |-> memo[MemoKey(sid, v)], ok |-> TRUE, memo |-> memo]
            ELSE LET res ==
                     CASE def.kind = "type" ->
                            [valid |-> v.kind = def.wantType, ok |-> TRUE, memo |-> memo]
                       [] def.kind = "cycle" ->
                            FastEval("S_Cycle", v, memo, depth + 1)
                       [] def.kind = "obj" ->
                            IF v.kind # "obj" \/ "k" \notin DOMAIN v.fields THEN
                                [valid |-> FALSE, ok |-> TRUE, memo |-> memo]
                            ELSE IF DOMAIN v.fields # {"k"} THEN
                                [valid |-> FALSE, ok |-> TRUE, memo |-> memo]
                            ELSE FastEval("S_LeafStr", v.fields["k"], memo, depth + 1)
                       [] def.kind = "anyOf" ->
                            \* Go validate.go:L453-L473 Kleene 3-valued disjunction
                            LET r1 == FastEval("S_Unsup", v, memo, depth + 1)
                            IN IF r1.ok /\ r1.valid THEN r1
                               ELSE LET r2 == FastEval("S_ObjShared", v, r1.memo, depth + 1)
                                    IN IF r2.ok /\ r2.valid THEN [valid |-> TRUE, ok |-> TRUE, memo |-> r2.memo]
                                       ELSE IF ~r1.ok \/ ~r2.ok THEN [valid |-> FALSE, ok |-> FALSE, memo |-> r2.memo]
                                       ELSE [valid |-> FALSE, ok |-> TRUE, memo |-> r2.memo]
                       [] def.kind = "oneOf" ->
                            LET r1 == FastEval("S_ObjShared", v, memo, depth + 1)
                            IN IF ~r1.ok THEN r1
                               ELSE LET r2 == FastEval("S_LeafInt", v, r1.memo, depth + 1)
                                    IN IF ~r2.ok THEN r2
                                       ELSE LET cnt == (IF r1.valid THEN 1 ELSE 0) + (IF r2.valid THEN 1 ELSE 0)
                                            IN [valid |-> cnt = 1, ok |-> TRUE, memo |-> r2.memo]
                       [] def.kind = "oneOfD" ->
                            LET r1 == FastEval("S_ObjShared", v, memo, depth + 1)
                            IN IF ~r1.ok THEN r1
                               ELSE LET r2 == FastEval("S_ObjShared", v, r1.memo, depth + 1)
                                    IN IF ~r2.ok THEN r2
                                       ELSE LET cnt == (IF r1.valid THEN 1 ELSE 0) + (IF r2.valid THEN 1 ELSE 0)
                                            IN [valid |-> cnt = 1, ok |-> TRUE, memo |-> r2.memo]
                       [] def.kind = "refSib" ->
                            LET r1 == FastEval(def.target, v, memo, depth + 1)
                            IN IF ~r1.ok THEN r1
                               ELSE IF RefIgnoresSiblings(def.draft) THEN r1
                               ELSE IF ~r1.valid THEN [valid |-> FALSE, ok |-> TRUE, memo |-> r1.memo]
                               ELSE [valid |-> (v.kind = "str" /\ v.val = def.sibVal), ok |-> TRUE, memo |-> r1.memo]
                       [] def.kind = "arr" ->
                            IF v.kind # "arr" THEN [valid |-> FALSE, ok |-> TRUE, memo |-> memo]
                            ELSE IF UsesDraft2020Items(def.draft) THEN
                                LET r1 == IF Len(v.elems) >= 1
                                          THEN FastEval("S_LeafInt", v.elems[1], memo, depth + 1)
                                          ELSE [valid |-> TRUE, ok |-> TRUE, memo |-> memo]
                                IN IF ~r1.ok \/ ~r1.valid THEN r1
                                   ELSE IF Len(v.elems) >= 2 THEN FastEval("S_LeafStr", v.elems[2], r1.memo, depth + 1)
                                   ELSE r1
                            ELSE
                                LET r1 == IF Len(v.elems) >= 1
                                          THEN FastEval("S_LeafStr", v.elems[1], memo, depth + 1)
                                          ELSE [valid |-> TRUE, ok |-> TRUE, memo |-> memo]
                                IN IF ~r1.ok \/ ~r1.valid THEN r1
                                   ELSE IF Len(v.elems) >= 2 THEN FastEval("S_LeafInt", v.elems[2], r1.memo, depth + 1)
                                   ELSE r1
                       [] OTHER -> [valid |-> FALSE, ok |-> FALSE, memo |-> memo]
                 IN IF CanMemo(v) /\ res.ok
                    THEN [res EXCEPT !.memo = MapPut(res.memo, MemoKey(sid, v), res.valid)]
                    ELSE res

\* Public ValidMemo(sid, v, memo): falls back to RefEval when !ok
ValidMemoCall(sid, v, memo) ==
    LET r == FastEval(sid, v, memo, 0)
    IN IF r.ok THEN [valid |-> r.valid, memo |-> r.memo]
       ELSE [valid |-> RefEval(sid, v, {}), memo |-> r.memo]

VARIABLES
    memo,        \* Shared *Memo across multi-call immutable validation pass
    stepCount,   \* 0..2
    lastGot,     \* BOOLEAN
    lastWant,    \* BOOLEAN
    lastSchema,  \* SchemaID
    lastVal      \* DocValue

vars == <<memo, stepCount, lastGot, lastWant, lastSchema, lastVal>>

Init ==
    /\ memo = [k \in {} |-> FALSE]
    /\ stepCount = 0
    /\ lastGot = TRUE
    /\ lastWant = TRUE
    /\ lastSchema = Nil
    /\ lastVal = [kind |-> "none"]

CallValidMemo(sid, v) ==
    /\ stepCount < 2
    /\ LET r == ValidMemoCall(sid, v, memo)
           w == RefEval(sid, v, {})
       IN /\ memo' = r.memo
          /\ stepCount' = stepCount + 1
          /\ lastGot' = r.valid
          /\ lastWant' = w
          /\ lastSchema' = sid
          /\ lastVal' = v

CallReset ==
    /\ stepCount < 2
    /\ DOMAIN memo # {}
    /\ memo' = [k \in {} |-> FALSE]
    /\ stepCount' = stepCount + 1
    /\ UNCHANGED <<lastGot, lastWant, lastSchema, lastVal>>

Next ==
    \/ \E sid \in SchemaIDs, v \in DocValues : CallValidMemo(sid, v)
    \/ CallReset

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

\* 1. ValidMemo must ALWAYS agree with reference (*jsonschema.Schema).Validate across all drafts and memo states.
ValidMemoMatchesRefInv == lastGot = lastWant

\* 2. Memo NEVER contains entries for cyclic or unsupported schemas (no fallback pollution).
MemoCleanInv ==
    \A k \in DOMAIN memo : k.s \notin {"S_Cycle", "S_Unsup"}

=============================================================================
