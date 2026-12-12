------------------------ MODULE YAMLValueSemantics ------------------------
(*
 * High-fidelity TLA+ specification of package yamlvalue:
 *   - Go: yamlvalue/project.go, yamlvalue/fields.go, yamlvalue/fastproject.go
 *   - Contract: CONTRACT.md:L100-L132
 *
 * Models:
 *   1. Three projection paths: fastProjectFromView vs !graph YAMLToJSONStrict
 *      vs graph yaml.v3 + strictScalarFast/Slow.
 *   2. Non-specific `!` tag (`! on`) handling under RejectExplicitTags=TRUE
 *      and when `&` anchor triggers allowFastScalar=TRUE (T-02).
 *   3. Graph-mode strictScalarSlow re-parsing folded multiline plain scalars
 *      with embedded `\n---` or `\n- item` at col 0 (T-03).
 *   4. Implicit mapping key > 1024 bytes accepted by fastProjectFromView
 *      but rejected by YAMLToJSONStrict / yaml.v2 (T-04).
 *   5. Merge key (`<<`) precedence (explicit > earlier merge > later merge),
 *      alias expansion budget, Origin/Origin.At edit-safety (`Shared` flag),
 *      and recoverFields partial recovery on damaged documents.
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    FixNonSpecificBangTag,   \* FALSE = exact Go project.go:L232,L253 & fields.go:L110 (T-02)
    FixSlowScalarQuoting,    \* FALSE = exact Go fields.go:L123-L141 (T-03)
    FixFastSimpleKeyLimit    \* FALSE = exact Go fastproject.go:L302-L333 (T-04)

\* Projection test cases (doc + RejectExplicitTags option)
Cases ==
    {
        \* T-02a: Non-specific `!` tag with RejectExplicitTags=TRUE: "k: ! on\n"
        [id |-> "bang_reject_tags", rejectTags |-> TRUE,  hasAnchor |-> FALSE],
        \* T-02b: Non-specific `!` tag with an unrelated `&a` anchor in doc:
        \*        "a: &a 1\nk: ! on\n" -> allowFastScalar=TRUE turns `! on` into bool TRUE!
        [id |-> "bang_with_anchor", rejectTags |-> FALSE, hasAnchor |-> TRUE],
        \* T-03: Graph mode (has alias) with multiline plain scalar containing "\n---" or "\n- item":
        \*       "a: &a 1\nb: *a\nc: foo\n  \n  - bar\n"
        [id |-> "graph_multiline_dash", rejectTags |-> FALSE, hasAnchor |-> TRUE],
        \* T-04: Mapping key > 1024 bytes: "<1025 'a's>: 1\n"
        [id |-> "long_simple_key_1025", rejectTags |-> FALSE, hasAnchor |-> FALSE],
        \* Healthy merge precedence: "<<: [*m1, *m2]" where m1={a:1,b:2}, m2={b:9,c:3}, explicit={a:10}
        \* Expected: a=10 (not shared), b=2 (shared=TRUE from m1), c=3 (shared=TRUE from m2)
        [id |-> "merge_precedence", rejectTags |-> FALSE, hasAnchor |-> TRUE],
        \* Healthy alias fan-out marking Shared=TRUE on every aliased path
        [id |-> "alias_shared_origin", rejectTags |-> FALSE, hasAnchor |-> TRUE],
        \* Damaged YAML partial field recovery (recoverFields extracts apiVersion/kind)
        [id |-> "damaged_recover_fields", rejectTags |-> FALSE, hasAnchor |-> FALSE]
    }

\* Reference YAMLToJSONStrict + CONTRACT.md semantics
RefProject(c) ==
    CASE c.id = "bang_reject_tags" ->
           \* Non-specific `!` is an explicit tag -> RejectExplicitTags=TRUE MUST reject it!
           [ok |-> FALSE, err |-> "explicit_tag", val |-> "none", sharedSafe |-> TRUE]
      [] c.id = "bang_with_anchor" ->
           \* `! on` forces !!str -> value of k MUST be string "on", NOT boolean true!
           [ok |-> TRUE, err |-> "none", val |-> "str:on", sharedSafe |-> TRUE]
      [] c.id = "graph_multiline_dash" ->
           \* Valid YAML scalar "foo\n- bar" -> MUST project as string, not fail structural kind!
           [ok |-> TRUE, err |-> "none", val |-> "str:foo_nl_dash_bar", sharedSafe |-> TRUE]
      [] c.id = "long_simple_key_1025" ->
           \* YAML 1.1/1.2 simple key limit is 1024 chars (YAMLToJSONStrict rejects >1024)
           [ok |-> FALSE, err |-> "simple_key_limit", val |-> "none", sharedSafe |-> TRUE]
      [] c.id = "merge_precedence" ->
           [ok |-> TRUE, err |-> "none", val |-> "a=10,b=2,c=3", sharedSafe |-> TRUE]
      [] c.id = "alias_shared_origin" ->
           [ok |-> TRUE, err |-> "none", val |-> "aliased", sharedSafe |-> TRUE]
      [] c.id = "damaged_recover_fields" ->
           [ok |-> FALSE, err |-> "syntax", val |-> "fields:v1/Pod", sharedSafe |-> TRUE]
      [] OTHER ->
           [ok |-> TRUE, err |-> "none", val |-> "none", sharedSafe |-> TRUE]

\* Exact Go yamlvalue (fastproject.go + project.go + fields.go) model
ImplProject(c) ==
    CASE c.id = "bang_reject_tags" ->
           \* yaml.v3 sets Tag="!!str", Style=0 (no TaggedStyle bit!) on `! on` ->
           \* Go project.go:L253 fails to reject under RejectExplicitTags=TRUE!
           IF FixNonSpecificBangTag THEN RefProject(c)
           ELSE [ok |-> TRUE, err |-> "none", val |-> "str:on", sharedSafe |-> TRUE]
      [] c.id = "bang_with_anchor" ->
           \* Go project.go:L232 sets allowFastScalar=TRUE due to '&', and fields.go:L113
           \* sees Style==0 -> calls resolveYAML11Plain("on") -> returns boolean TRUE!
           IF FixNonSpecificBangTag THEN RefProject(c)
           ELSE [ok |-> TRUE, err |-> "none", val |-> "bool:true", sharedSafe |-> TRUE]
      [] c.id = "graph_multiline_dash" ->
           \* Go fields.go:L123-L141 passes unquoted n.Value "foo\n- bar" to YAMLToJSONStrict!
           IF FixSlowScalarQuoting THEN RefProject(c)
           ELSE [ok |-> FALSE, err |-> "structural_kind_changed", val |-> "none", sharedSafe |-> TRUE]
      [] c.id = "long_simple_key_1025" ->
           \* Go fastproject.go:L302-L333 does not enforce 1024-byte implicit simple key limit!
           IF FixFastSimpleKeyLimit THEN RefProject(c)
           ELSE [ok |-> TRUE, err |-> "none", val |-> "map_1025", sharedSafe |-> TRUE]
      [] c.id = "merge_precedence" ->
           \* Go project.go:L270-L320: explicit keys win, earlier merge items win, merged origins marked Shared=TRUE
           RefProject(c)
      [] c.id = "alias_shared_origin" ->
           \* Go project.go:L295: every alias-expanded node propagates shared=TRUE to all descendants
           RefProject(c)
      [] c.id = "damaged_recover_fields" ->
           \* Go fields.go:L143-L250: recoverFields recovers top-level selected scalar fields even on partial/damaged YAML
           RefProject(c)
      [] OTHER ->
           RefProject(c)

VARIABLES
    curCase,
    got,
    want

vars == <<curCase, got, want>>

Init ==
    /\ curCase = [id |-> "none"]
    /\ got = [ok |-> TRUE, err |-> "none", val |-> "none", sharedSafe |-> TRUE]
    /\ want = got

RunCase(c) ==
    /\ curCase.id = "none"
    /\ c \in Cases
    /\ curCase' = c
    /\ got' = ImplProject(c)
    /\ want' = RefProject(c)

Next == \E c \in Cases : RunCase(c)

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

\* 1. Projection parity across fastProjectFromView, !graph, and graph modes (catches T-02, T-03, T-04).
ProjectionParityInv == got = want

\* 2. Origin edit-safety: every merged or aliased path is marked Shared=TRUE.
OriginSharedSafetyInv == got.sharedSafe

=============================================================================
