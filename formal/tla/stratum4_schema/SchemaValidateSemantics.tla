--------------------- MODULE SchemaValidateSemantics ---------------------
(*
 * High-fidelity TLA+ specification of package schemavalidate:
 *   - Go: schemavalidate/validate.go:L19-L822
 *
 * Models:
 *   - Kleene 3-valued fast evaluator eval(s, v, memo, depth) -> (valid, ok)
 *   - Memo keying: (schemaID, ptr, tagged = 2*len | isSlice) for maps and
 *     non-empty slices; no memoization for primitives or empty slices;
 *     cache written ONLY when ok = TRUE (no cycle pollution).
 *   - Depth cutoff maxEvalDepth (scaled 200 -> MaxEvalDepth = 3) falling back
 *     to reference validator (with ref-cycle detection -> invalid).
 *   - DraftVersion handling: 0 < DraftVersion < 2019 ignores $ref siblings;
 *     DraftVersion = 0 synthetic schemas treated as Draft 2020-12 by
 *     schemavalidate (validate.go:L406, L642) vs Draft-04 by jsonschema/v6!
 *   - AnyOf 3-valued disjunction (unknown + true = true; unknown + false = unknown),
 *     OneOf exact-1 short-circuit (>1 -> false, any unknown -> unknown),
 *     Contains + MinContains=0, PrefixItems + Items2020, AdditionalProperties.
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    MaxEvalDepth,       \* 3 (scaled from 200)
    FixSyntheticDraft0  \* FALSE = exact Go validate.go:L406; TRUE = align synthetic DraftVersion=0

Nil == "NIL"

\* Schema IDs in a bounded graph covering all key constructs:
\*   "S_LeafStr":   type=string
\*   "S_LeafInt":   type=integer
\*   "S_Unsup":     has Format (forces ok=FALSE fallback)
\*   "S_Cycle":     $ref -> "S_Cycle" (self-cycle, triggers depth fallback)
\*   "S_ObjShared": type=object, required={"k"}, properties={k: S_LeafStr}, addl=false
\*   "S_AnyOf":     anyOf=[S_Unsup, S_ObjShared] (tests Kleene unknown \/ true = true!)
\*   "S_OneOf":     oneOf=[S_ObjShared, S_LeafInt]
\*   "S_OneOfDup":  oneOf=[S_ObjShared, S_ObjShared] (2 matches -> false)
\*   "S_Arr":       type=array, prefixItems=[S_LeafStr], items2020=S_LeafInt, contains=S_LeafInt, minContains=0
\*   "S_Draft0Ref": DraftVersion=0, $ref -> "S_LeafStr", minLength=10 (tests DraftVersion==0 vs jsonschema/v6!)
\*   "S_Draft7Ref": DraftVersion=7, $ref -> "S_LeafStr", minLength=10 (ignores sibling minLength!)
SchemaIDs ==
    {"S_LeafStr", "S_LeafInt", "S_Unsup", "S_Cycle", "S_ObjShared",
     "S_AnyOf", "S_OneOf", "S_OneOfDup", "S_Arr", "S_Draft0Ref", "S_Draft7Ref"}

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
        \* Non-empty array and sub-slice sharing ptr=20 with different len!
        [kind |-> "arr", ptr |-> 20, elems |-> <<[kind |-> "str", val |-> "only", ptr |-> 0],
                                                 [kind |-> "int", val |-> 1, ptr |-> 0]>>],
        [kind |-> "arr", ptr |-> 20, elems |-> <<[kind |-> "str", val |-> "only", ptr |-> 0]>>],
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

\* Reference jsonschema/v6 validator with explicit ref-cycle set
RECURSIVE RefEval(_, _, _)
RefEval(sid, v, seen) ==
    IF <<sid, v>> \in seen THEN FALSE \* jsonschema/v6 kind.RefCycle -> invalid
    ELSE LET nxt == seen \cup {<<sid, v>>}
         IN CASE sid = "S_LeafStr" -> v.kind = "str"
              [] sid = "S_LeafInt" -> v.kind = "int"
              [] sid = "S_Unsup"   -> (v.kind = "str" /\ v.val = "only")
              [] sid = "S_Cycle"   -> RefEval("S_Cycle", v, nxt)
              [] sid = "S_ObjShared" ->
                   /\ v.kind = "obj"
                   /\ "k" \in DOMAIN v.fields
                   /\ \A fk \in DOMAIN v.fields :
                        IF fk = "k" THEN RefEval("S_LeafStr", v.fields[fk], nxt) ELSE FALSE
              [] sid = "S_AnyOf" ->
                   RefEval("S_Unsup", v, nxt) \/ RefEval("S_ObjShared", v, nxt)
              [] sid = "S_OneOf" ->
                   (RefEval("S_ObjShared", v, nxt) /\ ~RefEval("S_LeafInt", v, nxt))
                   \/ (~RefEval("S_ObjShared", v, nxt) /\ RefEval("S_LeafInt", v, nxt))
              [] sid = "S_OneOfDup" ->
                   FALSE \* two identical branches match 0 or 2 times, never 1
              [] sid = "S_Arr" ->
                   /\ v.kind = "arr"
                   /\ (Len(v.elems) >= 1 => RefEval("S_LeafStr", v.elems[1], nxt))
                   /\ \A i \in 2..Len(v.elems) : RefEval("S_LeafInt", v.elems[i], nxt)
                   \* contains with minContains=0 always passes regardless of match count!
              [] sid = "S_Draft0Ref" ->
                   \* jsonschema/v6 checks DraftVersion < 2019 (0 < 2019 is TRUE -> ignores sibling const!)
                   RefEval("S_LeafStr", v, nxt)
              [] sid = "S_Draft7Ref" ->
                   RefEval("S_LeafStr", v, nxt)
              [] OTHER -> FALSE

\* Exact Go schemavalidate/validate.go:L305-L509 tri-state evaluator returning [valid, ok, memo]
RECURSIVE FastEval(_, _, _, _)
FastEval(sid, v, memo, depth) ==
    IF depth > MaxEvalDepth THEN [valid |-> FALSE, ok |-> FALSE, memo |-> memo]
    ELSE IF sid = "S_Unsup" THEN [valid |-> FALSE, ok |-> FALSE, memo |-> memo]
    ELSE IF CanMemo(v) /\ MemoKey(sid, v) \in DOMAIN memo THEN
         [valid |-> memo[MemoKey(sid, v)], ok |-> TRUE, memo |-> memo]
    ELSE LET res ==
             CASE sid = "S_LeafStr" ->
                    [valid |-> v.kind = "str", ok |-> TRUE, memo |-> memo]
               [] sid = "S_LeafInt" ->
                    [valid |-> v.kind = "int", ok |-> TRUE, memo |-> memo]
               [] sid = "S_Cycle" ->
                    FastEval("S_Cycle", v, memo, depth + 1)
               [] sid = "S_ObjShared" ->
                    IF v.kind # "obj" \/ "k" \notin DOMAIN v.fields THEN
                        [valid |-> FALSE, ok |-> TRUE, memo |-> memo]
                    ELSE IF DOMAIN v.fields # {"k"} THEN
                        [valid |-> FALSE, ok |-> TRUE, memo |-> memo]
                    ELSE FastEval("S_LeafStr", v.fields["k"], memo, depth + 1)
               [] sid = "S_AnyOf" ->
                    \* Go validate.go:L453-L473 Kleene 3-valued disjunction
                    LET r1 == FastEval("S_Unsup", v, memo, depth + 1)
                    IN IF r1.ok /\ r1.valid THEN r1
                       ELSE LET r2 == FastEval("S_ObjShared", v, r1.memo, depth + 1)
                            IN IF r2.ok /\ r2.valid THEN [valid |-> TRUE, ok |-> TRUE, memo |-> r2.memo]
                               ELSE IF ~r1.ok \/ ~r2.ok THEN [valid |-> FALSE, ok |-> FALSE, memo |-> r2.memo]
                               ELSE [valid |-> FALSE, ok |-> TRUE, memo |-> r2.memo]
               [] sid = "S_OneOf" ->
                    LET r1 == FastEval("S_ObjShared", v, memo, depth + 1)
                    IN IF ~r1.ok THEN r1
                       ELSE LET r2 == FastEval("S_LeafInt", v, r1.memo, depth + 1)
                            IN IF ~r2.ok THEN r2
                               ELSE LET cnt == (IF r1.valid THEN 1 ELSE 0) + (IF r2.valid THEN 1 ELSE 0)
                                    IN [valid |-> cnt = 1, ok |-> TRUE, memo |-> r2.memo]
               [] sid = "S_OneOfDup" ->
                    LET r1 == FastEval("S_ObjShared", v, memo, depth + 1)
                    IN IF ~r1.ok THEN r1
                       ELSE LET r2 == FastEval("S_ObjShared", v, r1.memo, depth + 1)
                            IN IF ~r2.ok THEN r2
                               ELSE LET cnt == (IF r1.valid THEN 1 ELSE 0) + (IF r2.valid THEN 1 ELSE 0)
                                    IN [valid |-> cnt = 1, ok |-> TRUE, memo |-> r2.memo]
               [] sid = "S_Arr" ->
                    IF v.kind # "arr" THEN [valid |-> FALSE, ok |-> TRUE, memo |-> memo]
                    ELSE LET okPrefix == IF Len(v.elems) >= 1
                                         THEN FastEval("S_LeafStr", v.elems[1], memo, depth + 1)
                                         ELSE [valid |-> TRUE, ok |-> TRUE, memo |-> memo]
                         IN IF ~okPrefix.ok \/ ~okPrefix.valid THEN okPrefix
                            ELSE IF Len(v.elems) >= 2 THEN
                                FastEval("S_LeafInt", v.elems[2], okPrefix.memo, depth + 1)
                            ELSE okPrefix
               [] sid = "S_Draft0Ref" ->
                    \* Go validate.go:L406: `if s.DraftVersion > 0 && s.DraftVersion < 2019`
                    \* When FixSyntheticDraft0 = FALSE, DraftVersion=0 evaluates sibling minLength=10!
                    LET r1 == FastEval("S_LeafStr", v, memo, depth + 1)
                    IN IF ~r1.ok THEN r1
                       ELSE IF FixSyntheticDraft0 THEN r1
                       ELSE [valid |-> r1.valid /\ (v.kind = "str" /\ v.val = "only"), ok |-> TRUE, memo |-> r1.memo]
               [] sid = "S_Draft7Ref" ->
                    FastEval("S_LeafStr", v, memo, depth + 1)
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
    stepCount,   \* 0..3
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

\* Execute a ValidMemo call reusing the same Memo across arbitrary (schema, subvalue) pairs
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

\* Reset() clears memo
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

\* 1. ValidMemo must ALWAYS agree with reference (*jsonschema.Schema).Validate!
\*    (Catches DraftVersion=0 synthetic schema divergence when FixSyntheticDraft0=FALSE,
\*     and verifies Memo keying + Kleene 3-valued AnyOf + Cycle fallback across all pairs!)
ValidMemoMatchesRefInv == lastGot = lastWant

\* 2. Memo NEVER contains entries for cyclic or unsupported schemas (no fallback pollution).
MemoCleanInv ==
    \A k \in DOMAIN memo : k.s \notin {"S_Cycle", "S_Unsup"}

=============================================================================
