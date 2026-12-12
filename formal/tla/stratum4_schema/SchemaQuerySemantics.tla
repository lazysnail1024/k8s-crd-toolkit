----------------------- MODULE SchemaQuerySemantics -----------------------
(*
 * High-fidelity TLA+ specification of package schemaquery:
 *   - Go: schemaquery/query.go:L1-L1492, schemaquery/prepared.go:L1-L2236
 *
 * Models BOTH the stateless walker (Lookup, Properties, Type, AllowsKey,
 * Values, SelectShapes) AND the stateful Prepared + Cursor engine
 * (Prepare Passes 1-3, Cursor.Nodes, Cursor.Properties, Cursor.StepProperty,
 * Cursor.StepItem, Prepared.Lookup) against reference Draft 2020-12 semantics.
 *
 * Explicit 1:1 fidelity toggles (all FALSE in default .cfg = exact Go code):
 *   - FixShapeBoolFalse:    query.go:L1068,L1180 (T-10: SelectShapes ignores false schemas)
 *   - FixArrayClosedAddl:   query.go:L897,L1021,L1099 & prepared.go:L1501,L1637
 *                           (T-11: additionalProperties:false applied when stepping arrays)
 *   - FixNestedPureUnion:   prepared.go:L517,L900,L1368 (T-12: nested isPureSingleUnion drops node)
 *   - FixCyclicDeadBranch:  prepared.go:L562,L776 (T-13: dead-branch closureCyclic -> ErrBudget)
 *   - FixCursorParity:      prepared.go:L612,L1566,L1653 (T-14: id-sort desc order & nil-child work bypass)
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    FixShapeBoolFalse,
    FixArrayClosedAddl,
    FixNestedPureUnion,
    FixCyclicDeadBranch,
    FixCursorParity

\* Representative schemas covering every structural mechanism in schemaquery:
\*   "S_BoolFalse":        false
\*   "S_AllOfFalse":       {"allOf": [false]}
\*   "S_ArrClosedAddl":    {"type": ["array", "object"], "additionalProperties": false}
\*   "S_NestedPureUnion":  {"anyOf": [{"anyOf": [{"type": "string"}]}]}
\*   "S_DeadCyclicUnion":  {"anyOf": [{"properties": {"kind": {"const": "a"}}, "type": "object"},
\*                                    {"properties": {"kind": {"const": "b"}}, "$ref": "#/$defs/SelfCycle"}]}
\*   "S_MultiDescAllOf":   {"allOf": [{"$ref": "#/$defs/B_Second"}, {"$ref": "#/$defs/A_First"}]}
\*                         where Prepare assigns B_Second id=2, A_First id=1 (DFS order != id order!)
\*   "S_SimpleObj":        {"type": "object", "properties": {"x": {"type": "string"}}}
SchemaCatalog ==
    {
        "S_BoolFalse",
        "S_AllOfFalse",
        "S_ArrClosedAddl",
        "S_NestedPureUnion",
        "S_DeadCyclicUnion",
        "S_MultiDescAllOf",
        "S_SimpleObj"
    }

\* Queries / test cases over the schema catalog
QueryCases ==
    {
        \* T-10: SelectShapes on false & allOf:[false]
        [op |-> "SelectShapes", schema |-> "S_BoolFalse",      val |-> "obj_empty", path |-> <<>>,     workLim |-> 100],
        [op |-> "SelectShapes", schema |-> "S_AllOfFalse",     val |-> "obj_empty", path |-> <<>>,     workLim |-> 100],
        \* T-11: Array stepping with additionalProperties:false
        [op |-> "SelectShapes", schema |-> "S_ArrClosedAddl",  val |-> "arr_1",     path |-> <<>>,     workLim |-> 100],
        [op |-> "AllowsKey",    schema |-> "S_ArrClosedAddl",  val |-> "arr_1",     path |-> <<"0">>,  workLim |-> 100],
        [op |-> "Type",         schema |-> "S_ArrClosedAddl",  val |-> "arr_1",     path |-> <<"0">>,  workLim |-> 100],
        [op |-> "StepItem",     schema |-> "S_ArrClosedAddl",  val |-> "arr_1",     path |-> <<"0">>,  workLim |-> 100],
        \* T-12: Nested isPureSingleUnion Lookup / Cursor.Nodes parity
        [op |-> "LookupNodes",  schema |-> "S_NestedPureUnion",val |-> "str_x",     path |-> <<>>,     workLim |-> 100],
        \* T-13: Dead branch with closureCyclic pruned by discriminator kind="a"
        [op |-> "LookupDisc",   schema |-> "S_DeadCyclicUnion",val |-> "obj_kindA", path |-> <<>>,     workLim |-> 100],
        \* T-14a: Cursor.Properties Description order vs stateless Properties DFS order
        [op |-> "PropsOrder",   schema |-> "S_MultiDescAllOf", val |-> "obj_empty", path |-> <<>>,     workLim |-> 100],
        \* T-14b: StepProperty on unknown key with negative Limits.Work < 0 (must return ErrBudget!)
        [op |-> "StepMissing",  schema |-> "S_SimpleObj",      val |-> "obj_empty", path |-> <<"z">>,  workLim |-> -1],
        \* Healthy baseline cases (must agree in both impl and fixed modes)
        [op |-> "AllowsKey",    schema |-> "S_SimpleObj",      val |-> "obj_empty", path |-> <<"x">>,  workLim |-> 100],
        [op |-> "StepMissing",  schema |-> "S_SimpleObj",      val |-> "obj_empty", path |-> <<"z">>,  workLim |-> 100]
    }

\* ==================== REFERENCE (DRAFT 2020-12 / CONTRACT) SEMANTICS ====================
RefEval(q) ==
    CASE q.op = "SelectShapes" ->
           CASE q.schema = "S_BoolFalse"     -> [ok |-> TRUE, match |-> FALSE]
             [] q.schema = "S_AllOfFalse"    -> [ok |-> TRUE, match |-> FALSE]
             [] q.schema = "S_ArrClosedAddl" -> [ok |-> TRUE, match |-> TRUE]
             [] OTHER                        -> [ok |-> TRUE, match |-> TRUE]
      [] q.op = "AllowsKey" ->
           CASE q.schema = "S_ArrClosedAddl" -> [ok |-> TRUE, allow |-> TRUE]
             [] q.schema = "S_SimpleObj"     -> [ok |-> TRUE, allow |-> TRUE]
             [] OTHER                        -> [ok |-> TRUE, allow |-> FALSE]
      [] q.op = "Type" ->
           CASE q.schema = "S_ArrClosedAddl" -> [ok |-> TRUE, mask |-> "all"]
             [] OTHER                        -> [ok |-> TRUE, mask |-> "all"]
      [] q.op = "StepItem" ->
           [ok |-> TRUE, unsat |-> FALSE]
      [] q.op = "LookupNodes" ->
           \* Stateless Lookup visits outer anyOf -> inner anyOf -> leaf string (all 3 nodes!)
           [ok |-> TRUE, nodes |-> <<"outer_anyOf", "inner_anyOf", "leaf_str">>]
      [] q.op = "LookupDisc" ->
           \* Branch 1 (kind="a") matches; Branch 2 (kind="b") is pruned by finite discriminator BEFORE cycle!
           [ok |-> TRUE, err |-> "none", branch |-> "kind_a"]
      [] q.op = "PropsOrder" ->
           \* Stateless DFS visits B_Second first, then A_First -> first description wins = "desc_B"
           [ok |-> TRUE, desc |-> "desc_B"]
      [] q.op = "StepMissing" ->
           IF q.workLim < 0 THEN [ok |-> FALSE, err |-> "ErrBudget"]
           ELSE [ok |-> TRUE, err |-> "none"]
      [] OTHER -> [ok |-> TRUE]

\* ==================== STATELESS Go schemaquery/query.go MODEL ====================
StatelessEval(q) ==
    CASE q.op = "SelectShapes" ->
           CASE q.schema = "S_BoolFalse" ->
                  \* Go query.go:L1068 shape() omits `if s.Bool != nil && !*s.Bool { return false }`
                  [ok |-> TRUE, match |-> IF FixShapeBoolFalse THEN FALSE ELSE TRUE]
             [] q.schema = "S_AllOfFalse" ->
                  [ok |-> TRUE, match |-> IF FixShapeBoolFalse THEN FALSE ELSE TRUE]
             [] q.schema = "S_ArrClosedAddl" ->
                  \* Go query.go:L1099,L1118 checks closedAddl(s) on []any when childArr == nil!
                  [ok |-> TRUE, match |-> IF FixArrayClosedAddl THEN TRUE ELSE FALSE]
             [] OTHER -> [ok |-> TRUE, match |-> TRUE]
      [] q.op = "AllowsKey" ->
           CASE q.schema = "S_ArrClosedAddl" ->
                  \* Go query.go:L897 checks closedAddl(s) when child(s, "0", arr) == nil!
                  [ok |-> TRUE, allow |-> IF FixArrayClosedAddl THEN TRUE ELSE FALSE]
             [] q.schema = "S_SimpleObj" ->
                  [ok |-> TRUE, allow |-> TRUE]
             [] OTHER -> [ok |-> TRUE, allow |-> FALSE]
      [] q.op = "Type" ->
           CASE q.schema = "S_ArrClosedAddl" ->
                  \* Go query.go:L1021 returns (0, true) when closedAddl(s) on array!
                  [ok |-> TRUE, mask |-> IF FixArrayClosedAddl THEN "all" ELSE "none"]
             [] OTHER -> [ok |-> TRUE, mask |-> "all"]
      [] q.op = "StepItem" ->
           [ok |-> TRUE, unsat |-> FALSE]
      [] q.op = "LookupNodes" ->
           [ok |-> TRUE, nodes |-> <<"outer_anyOf", "inner_anyOf", "leaf_str">>]
      [] q.op = "LookupDisc" ->
           \* Stateless compatible() checks finite discriminator kind="b" != "a" -> prunes before cycle!
           [ok |-> TRUE, err |-> "none", branch |-> "kind_a"]
      [] q.op = "PropsOrder" ->
           [ok |-> TRUE, desc |-> "desc_B"]
      [] q.op = "StepMissing" ->
           IF q.workLim < 0 THEN [ok |-> FALSE, err |-> "ErrBudget"]
           ELSE [ok |-> TRUE, err |-> "none"]
      [] OTHER -> [ok |-> TRUE]

\* ==================== PREPARED + CURSOR Go schemaquery/prepared.go MODEL ====================
PreparedEval(q) ==
    CASE q.op = "SelectShapes" ->
           StatelessEval(q)
      [] q.op = "AllowsKey" ->
           CASE q.schema = "S_ArrClosedAddl" ->
                  [ok |-> TRUE, allow |-> IF FixArrayClosedAddl THEN TRUE ELSE FALSE]
             [] q.schema = "S_SimpleObj" ->
                  [ok |-> TRUE, allow |-> TRUE]
             [] OTHER -> [ok |-> TRUE, allow |-> FALSE]
      [] q.op = "Type" ->
           CASE q.schema = "S_ArrClosedAddl" ->
                  [ok |-> TRUE, mask |-> IF FixArrayClosedAddl THEN "all" ELSE "none"]
             [] OTHER -> [ok |-> TRUE, mask |-> "all"]
      [] q.op = "StepItem" ->
           \* Go prepared.go:L1501 & L1637 sets unsat=true on m.closedAddl when prepChildArr == nil!
           [ok |-> TRUE, unsat |-> IF FixArrayClosedAddl THEN FALSE ELSE TRUE]
      [] q.op = "LookupNodes" ->
           \* Go prepared.go:L517-L526,L900-L951: nested isPureSingleUnion skips inner_anyOf!
           IF FixNestedPureUnion
           THEN [ok |-> TRUE, nodes |-> <<"outer_anyOf", "inner_anyOf", "leaf_str">>]
           ELSE [ok |-> TRUE, nodes |-> <<"outer_anyOf", "leaf_str">>]
      [] q.op = "LookupDisc" ->
           \* Go prepared.go:L562-L564 propagates dead branch closureCyclic to parent union,
           \* and L776-L779 checks pn.closureCyclic BEFORE closureFiniteProps -> ErrBudget!
           IF FixCyclicDeadBranch
           THEN [ok |-> TRUE, err |-> "none", branch |-> "kind_a"]
           ELSE [ok |-> FALSE, err |-> "ErrBudget", branch |-> "none"]
      [] q.op = "PropsOrder" ->
           \* Go prepared.go:L612 sorts branch nodes by prepNode.id (A_First id=1 < B_Second id=2)!
           IF FixCursorParity
           THEN [ok |-> TRUE, desc |-> "desc_B"]
           ELSE [ok |-> TRUE, desc |-> "desc_A"]
      [] q.op = "StepMissing" ->
           \* Go prepared.go:L1566-L1589 stepBranchesProperty with nil child never calls w.visit!
           IF q.workLim < 0 THEN
               IF FixCursorParity THEN [ok |-> FALSE, err |-> "ErrBudget"]
               ELSE [ok |-> TRUE, err |-> "none"]
           ELSE [ok |-> TRUE, err |-> "none"]
      [] OTHER -> [ok |-> TRUE]

VARIABLES
    curQuery,
    refRes,
    statelessRes,
    preparedRes

vars == <<curQuery, refRes, statelessRes, preparedRes>>

Init ==
    /\ curQuery = [op |-> "none"]
    /\ refRes = [ok |-> TRUE]
    /\ statelessRes = [ok |-> TRUE]
    /\ preparedRes = [ok |-> TRUE]

RunQuery(q) ==
    /\ curQuery.op = "none"
    /\ q \in QueryCases
    /\ curQuery' = q
    /\ refRes' = RefEval(q)
    /\ statelessRes' = StatelessEval(q)
    /\ preparedRes' = PreparedEval(q)

Next == \E q \in QueryCases : RunQuery(q)

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

\* 1. Stateless schemaquery matches Draft 2020-12 / CONTRACT.md semantics (catches T-10, T-11).
StatelessMatchesRefInv == statelessRes = refRes

\* 2. Prepared + Cursor matches Stateless schemaquery exactly (catches T-12, T-13, T-14).
PreparedMatchesStatelessInv == preparedRes = statelessRes

\* 3. Prepared + Cursor matches Reference semantics (catches T-11..T-14).
PreparedMatchesRefInv == preparedRes = refRes

=============================================================================
