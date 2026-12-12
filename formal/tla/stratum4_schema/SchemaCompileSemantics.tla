---------------------- MODULE SchemaCompileSemantics ----------------------
(*
 * High-fidelity TLA+ specification of package schemacompile:
 *   - Go: schemacompile/compile.go, schemacompile/jsonscan.go,
 *         schemacompile/value.go
 *
 * Models:
 *   1. Cross-document Cache.Compile with raw-substring `"$ref"` check
 *      (compile.go:L715, L805) and non-deterministic map iteration over
 *      fc.defsRaw (compile.go:L512) -> catches Bug T-09 (\u0024ref cache poisoning)!
 *   2. CompileValue float64 binary64 vs decimal big.Rat mismatch
 *      (compile.go:L1894-L1896, value.go:L680-L710) -> catches Bug T-08!
 *   3. DeduplicateSubtrees preserving validation semantics while sharing pointers.
 *   4. hasURIScheme / isValidFastID permissiveness on malformed %ZZ URLs
 *      (compile.go:L166-L204) vs net/url.Parse in jsonschema/v6.
 *   5. Duplicate $defs keys uncached (compile.go:L542-L589) vs cached/jsonschema.
 *   6. Exact RFC 6901 + RFC 3986 JSON Pointer Location escaping (~0, ~1, %XX).
 *)
EXTENDS Integers, Sequences, FiniteSets, ToolkitCommon

CONSTANTS
    FixEscapedRefCache,  \* FALSE = exact Go compile.go:L715; TRUE = decode keys before hasRef check
    FixFloat64Rat,       \* FALSE = exact Go compile.go:L1895 SetFloat64; TRUE = decimal FormatFloat
    FixURLPercentCheck,  \* FALSE = exact Go compile.go:L166 hasURIScheme; TRUE = validate %XX
    FixDupDefsOrder      \* FALSE = exact Go compile.go:L589; TRUE = last-key-wins parity

Nil == "NIL"
NoNode == [tag |-> "none"]

\* Scaled rational representation (multiplied by 1000 for exact integer comparison):
\* Decimal 0.1 = 100; IEEE-754 binary64(0.1) = 100.00000000000000555... -> modeled as 101 > 100!
\* Decimal 0.5 = 500; IEEE-754 binary64(0.5) = exact 500!
\* Decimal 1.0 = 1000; IEEE-754 binary64(1.0) = exact 1000!
DecRat(lit) ==
    CASE lit = "0.1" -> 100
      [] lit = "0.2" -> 200
      [] lit = "0.5" -> 500
      [] lit = "1.0" -> 1000
      [] OTHER       -> 0

Bin64Rat(lit) ==
    CASE lit = "0.1" -> 101   \* Strictly greater than exact 1/10!
      [] lit = "0.2" -> 201   \* Strictly greater than exact 2/10!
      [] lit = "0.5" -> 500   \* Exact power of two
      [] lit = "1.0" -> 1000  \* Exact integer
      [] OTHER       -> 0

\* Test instances for numeric and type validation
TestInstances ==
    {
        [kind |-> "str"],
        [kind |-> "int"],
        [kind |-> "num", val |-> 100],   \* json.Number("0.1")
        [kind |-> "num", val |-> 200],   \* json.Number("0.2")
        [kind |-> "num", val |-> 500],   \* json.Number("0.5")
        [kind |-> "num", val |-> 1000]   \* json.Number("1.0")
    }

\* Evaluate a compiled minimal schema node against an instance
RECURSIVE EvalCompiled(_, _)
EvalCompiled(sch, inst) ==
    IF sch.tag = "none" THEN FALSE
    ELSE CASE sch.tag = "type_str" -> inst.kind = "str"
           [] sch.tag = "type_int" -> inst.kind = "int"
           [] sch.tag = "min_rat"  -> (inst.kind # "num") \/ (inst.val >= sch.bound)
           [] sch.tag = "mult_rat" -> (inst.kind # "num") \/ ((inst.val % sch.bound) = 0)
           [] sch.tag = "ref"      -> EvalCompiled(sch.target, inst)
           [] OTHER                -> TRUE

\* Reference Draft 2020-12 compiler semantics (jsonschema/v6)
RefCompileDef(doc, defName) ==
    LET d == doc.defs[defName]
    IN CASE d.kind = "type_str" -> [tag |-> "type_str"]
         [] d.kind = "type_int" -> [tag |-> "type_int"]
         [] d.kind = "ref_plain" \/ d.kind = "ref_escaped" ->
              [tag |-> "ref", target |->
                  IF doc.defs[d.target].kind = "type_str" THEN [tag |-> "type_str"] ELSE [tag |-> "type_int"]]
         [] OTHER -> [tag |-> "any"]

RefCompileURLValid(u) ==
    u \in {"urn:doc:1", "urn:doc:2", "https://example.com/ok"}

\* Go: schemacompile/compile.go:L166-L187 hasURIScheme
FastHasURIScheme(u) ==
    IF FixURLPercentCheck THEN RefCompileURLValid(u)
    ELSE u \in {"urn:doc:1", "urn:doc:2", "https://example.com/ok", "https://example.com/%ZZ"}

\* Two-document catalog exercising cross-doc Cache with plain vs JSON-escaped \u0024ref
Doc1Variants ==
    {
        [id |-> "d1_plain", url |-> "urn:doc:1",
         defs |-> [Target |-> [kind |-> "type_str", raw |-> "str"],
                   Foo    |-> [kind |-> "ref_plain", target |-> "Target", raw |-> "$ref:Target"]]],
        [id |-> "d1_esc", url |-> "urn:doc:1",
         defs |-> [Target |-> [kind |-> "type_str", raw |-> "str"],
                   Foo    |-> [kind |-> "ref_escaped", target |-> "Target", raw |-> "\\u0024ref:Target"]]]
    }

Doc2 ==
    [id |-> "d2_esc", url |-> "urn:doc:2",
     defs |-> [Target |-> [kind |-> "type_int", raw |-> "int"],
               Foo    |-> [kind |-> "ref_escaped", target |-> "Target", raw |-> "\\u0024ref:Target"]]]

Doc2Plain ==
    [id |-> "d2_plain", url |-> "urn:doc:2",
     defs |-> [Target |-> [kind |-> "type_int", raw |-> "int"],
               Foo    |-> [kind |-> "ref_plain", target |-> "Target", raw |-> "$ref:Target"]]]

\* Duplicate $defs key document (uncached parseDefsDirect vs jsonschema/v6 last-key-wins):
\* {"$defs": {"A": {"type":"string"}, "UseA": {"$ref":"#/$defs/A"}, "A": {"type":"integer"}}, "$ref": "#/$defs/UseA"}
DupDefsFastResult ==
    IF FixDupDefsOrder THEN [tag |-> "type_int"] ELSE [tag |-> "type_str"]
DupDefsRefResult == [tag |-> "type_int"]

VARIABLES
    cacheSubtrees,    \* Map rawKey -> compiled schema node (models Cache.subtrees)
    phase,            \* "compile_doc1" | "compile_doc2" | "compile_value" | "compile_url" | "compile_dup" | "done"
    doc1Choice,       \* selected Doc1 variant
    doc1Order,        \* non-deterministic map iteration order over fc.defsRaw: <<"Target","Foo">> or <<"Foo","Target">>
    doc2Compiled,     \* compiled Foo from Doc2
    doc2Ref,          \* reference Foo from Doc2
    valCompiled,      \* CompileValue result
    valRef,           \* RefCompile result for CompileValue
    urlFastOK,        \* Fast hasURIScheme acceptance
    urlRefOK,         \* Reference URL validation acceptance
    dupFast,          \* Uncached duplicate $defs compile result
    dupRef            \* Reference duplicate $defs compile result

vars == <<cacheSubtrees, phase, doc1Choice, doc1Order, doc2Compiled, doc2Ref,
          valCompiled, valRef, urlFastOK, urlRefOK, dupFast, dupRef>>

\* Go: schemacompile/compile.go:L715 hasRef := strings.Index(rawSlice, "\"$ref\"") >= 0
FastDetectsRef(defObj) ==
    IF FixEscapedRefCache THEN defObj.kind \in {"ref_plain", "ref_escaped"}
    ELSE defObj.kind = "ref_plain"

Init ==
    /\ cacheSubtrees = [k \in {} |-> NoNode]
    /\ phase = "compile_doc1"
    /\ doc1Choice = [id |-> "none"]
    /\ doc1Order = <<>>
    /\ doc2Compiled = NoNode
    /\ doc2Ref = NoNode
    /\ valCompiled = NoNode
    /\ valRef = NoNode
    /\ urlFastOK = TRUE
    /\ urlRefOK = TRUE
    /\ dupFast = NoNode
    /\ dupRef = NoNode

\* Step 1: Compile Doc 1 into shared Cache with arbitrary Go map iteration order over $defs!
CompileDoc1(d1, ord) ==
    /\ phase = "compile_doc1"
    /\ d1 \in Doc1Variants
    /\ ord \in {<<"Target", "Foo">>, <<"Foo", "Target">>}
    /\ LET tgtCompiled == [tag |-> "type_str", ptrID |-> "doc1_Target"]
           fooDef == d1.defs["Foo"]
           fooHasRef == FastDetectsRef(fooDef)
           \* If Foo is compiled AFTER Target and !fooHasRef, Foo resolves Target directly
           \* (len(sub.pendingRefs) == 0!) and caches under raw key WITHOUT Target pointer!
           \* If Foo is compiled BEFORE Target and !fooHasRef, len(sub.pendingRefs) > 0 ->
           \* Go compile.go:L774-L777 fails canCache and falls back to jsonschema/v6 (not cached).
           fooKey == IF fooHasRef THEN fooDef.raw \o "@doc1_Target" ELSE fooDef.raw
           fooCompiled == [tag |-> "ref", target |-> tgtCompiled]
           c1 == MapPut(cacheSubtrees, d1.defs["Target"].raw, tgtCompiled)
           c2 == IF fooHasRef \/ (ord[1] = "Target")
                 THEN MapPut(c1, fooKey, fooCompiled)
                 ELSE c1
       IN /\ cacheSubtrees' = c2
          /\ doc1Choice' = d1
          /\ doc1Order' = ord
          /\ phase' = "compile_doc2"
          /\ UNCHANGED <<doc2Compiled, doc2Ref, valCompiled, valRef, urlFastOK, urlRefOK, dupFast, dupRef>>

\* Step 2: Compile Doc 2 (where Target is now "integer"!) using the SAME Cache
CompileDoc2 ==
    /\ phase = "compile_doc2"
    /\ LET d2 == IF doc1Choice.id = "d1_esc" THEN Doc2 ELSE Doc2Plain
           fooDef == d2.defs["Foo"]
           fooHasRef == FastDetectsRef(fooDef)
           tgtCompiled == [tag |-> "type_int", ptrID |-> "doc2_Target"]
           lookupKey == IF fooHasRef THEN fooDef.raw \o "@doc2_Target" ELSE fooDef.raw
           \* Cache hit check (Go: compile.go:L728-L735)
           gotFoo == IF lookupKey \in DOMAIN cacheSubtrees
                     THEN cacheSubtrees[lookupKey]
                     ELSE [tag |-> "ref", target |-> tgtCompiled]
       IN /\ doc2Compiled' = gotFoo
          /\ doc2Ref' = RefCompileDef(d2, "Foo")
          /\ phase' = "compile_value"
          /\ UNCHANGED <<cacheSubtrees, doc1Choice, doc1Order, valCompiled, valRef,
                         urlFastOK, urlRefOK, dupFast, dupRef>>

\* Step 3: CompileValue with float64 vs json.Number (Go: value.go:L680-L710, compile.go:L1890-L1904)
CompileFloatValue(kw, lit, srcKind) ==
    /\ phase = "compile_value"
    /\ kw \in {"min_rat", "mult_rat"}
    /\ lit \in {"0.1", "0.2", "0.5", "1.0"}
    /\ srcKind \in {"float64", "json_number"}
    /\ LET fastBound == IF srcKind = "float64" /\ ~FixFloat64Rat
                        THEN Bin64Rat(lit)
                        ELSE DecRat(lit)
           refBound == DecRat(lit)
       IN /\ valCompiled' = [tag |-> kw, bound |-> fastBound]
          /\ valRef' = [tag |-> kw, bound |-> refBound]
          /\ phase' = "compile_url"
          /\ UNCHANGED <<cacheSubtrees, doc1Choice, doc1Order, doc2Compiled, doc2Ref,
                         urlFastOK, urlRefOK, dupFast, dupRef>>

\* Step 4: URL / $id syntax parity check
CompileURLCheck(u) ==
    /\ phase = "compile_url"
    /\ u \in {"urn:doc:1", "https://example.com/ok", "https://example.com/%ZZ"}
    /\ urlFastOK' = FastHasURIScheme(u)
    /\ urlRefOK' = RefCompileURLValid(u)
    /\ phase' = "compile_dup"
    /\ UNCHANGED <<cacheSubtrees, doc1Choice, doc1Order, doc2Compiled, doc2Ref,
                   valCompiled, valRef, dupFast, dupRef>>

\* Step 5: Duplicate $defs key parity check
CompileDupDefs ==
    /\ phase = "compile_dup"
    /\ dupFast' = DupDefsFastResult
    /\ dupRef' = DupDefsRefResult
    /\ phase' = "done"
    /\ UNCHANGED <<cacheSubtrees, doc1Choice, doc1Order, doc2Compiled, doc2Ref,
                   valCompiled, valRef, urlFastOK, urlRefOK>>

Next ==
    \/ \E d1 \in Doc1Variants, ord \in {<<"Target", "Foo">>, <<"Foo", "Target">>} : CompileDoc1(d1, ord)
    \/ CompileDoc2
    \/ \E kw \in {"min_rat", "mult_rat"}, lit \in {"0.1", "0.2", "0.5", "1.0"}, sk \in {"float64", "json_number"} :
        CompileFloatValue(kw, lit, sk)
    \/ \E u \in {"urn:doc:1", "https://example.com/ok", "https://example.com/%ZZ"} : CompileURLCheck(u)
    \/ CompileDupDefs

Spec == Init /\ [][Next]_vars

\* ==================== INVARIANTS ====================

\* 1. Cross-document Cache isolation (catches Bug T-09: \u0024ref cache poisoning!)
CacheValidationEqInv ==
    (doc2Compiled.tag # "none") =>
        \A inst \in TestInstances : EvalCompiled(doc2Compiled, inst) = EvalCompiled(doc2Ref, inst)

\* 2. CompileValue numeric parity (catches Bug T-08: float64 SetFloat64(0.1) > 1/10!)
CompileValueNumericEqInv ==
    (valCompiled.tag # "none") =>
        \A inst \in TestInstances : EvalCompiled(valCompiled, inst) = EvalCompiled(valRef, inst)

\* 3. URL scheme & percent-escape validation parity (catches malformed %ZZ URL acceptance!)
URLValidationParityInv ==
    urlFastOK = urlRefOK

\* 4. Duplicate $defs key last-write-wins parity!
DupDefsParityInv ==
    (dupFast.tag # "none") =>
        \A inst \in TestInstances : EvalCompiled(dupFast, inst) = EvalCompiled(dupRef, inst)

=============================================================================
