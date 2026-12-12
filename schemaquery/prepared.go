package schemaquery

import (
	"context"
	"slices"
	"strconv"

	"github.com/lazysnail1024/k8s-crd-toolkit/schemavalidate"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

// PropertyInfo summarizes an allowed object property at a schema position.
type PropertyInfo struct {
	Name        string
	Type        string
	Description string
	Default     *any
	Deprecated  bool
	Required    bool
	Nodes       []*jsonschema.Schema
}

// Prepared is an immutable, concurrency-safe precomputed index over a compiled
// jsonschema/v6 graph for repeated and incremental queries.
type Prepared struct {
	root  *prepNode
	nodes map[*jsonschema.Schema]*prepNode
}

type finitePropEntry struct {
	name   string
	schema *jsonschema.Schema
}

type prepNode struct {
	id     uint32
	schema *jsonschema.Schema

	unsupportedStrict bool
	boolFalse         bool
	closedAddl        bool
	hasUnions         bool
	typeMask          uint8
	finite            bool
	isPureRef         bool
	isPureSingleUnion bool

	ref         *prepNode
	allOf       []*prepNode
	anyOf       []*prepNode
	oneOf       []*prepNode
	props       map[string]*prepNode
	addlProp    *prepNode
	prefixItems []*prepNode
	items2020   *prepNode
	itemsSchema *prepNode
	itemsTuple  []*prepNode
	addlItems   *prepNode
	requiredSet map[string]struct{}

	// Canonical target after eliding pure-$ref forwarding wrappers.
	canon     *prepNode
	canonHops int

	// Precomputed Ref/AllOf closure (self + all reachable via Ref/AllOf).
	closure            []*prepNode
	closureDepth       []int
	closureMaxDepth    int
	closureCyclic      bool
	closureUnsupported bool
	closureBoolFalse   bool
	closureAnyClosed   bool
	closureHasUnions   bool
	closureTypeMask    uint8
	closureFiniteProps []finitePropEntry

	// Finite property names reachable inside AnyOf/OneOf branches at this level.
	// When excludeKey is not in this set (or not in the current map value),
	// union branch compatibility is invariant to excludeKey.
	unionFiniteProps []string
}

type cursorBranch struct {
	single      *prepNode
	multi       []*prepNode
	unsatisfied bool
}

// Cursor represents the active schema state at a document position, supporting
// incremental stepping without re-traversing from the schema root.
// A Cursor is immutable and safe for concurrent use.
type Cursor struct {
	prep        *Prepared
	value       any
	depth       int
	ambiguous   bool
	hasUnionRaw bool

	hasOneRaw bool
	oneRaw    cursorBranch
	manyRaw   []cursorBranch

	hasOneRes bool
	oneRes    cursorBranch
	manyRes   []cursorBranch
}

type prepCompatKey struct {
	node       *prepNode
	excludeKey string
	hasExclude bool
}

type prepWalk struct {
	ctx              context.Context
	remaining, depth int
	err              error
	valMemo          *schemavalidate.Memo
	compatCache      map[prepCompatKey]bool
}

func newPrepWalk(ctx context.Context, lim Limits) prepWalk {
	if lim.Work == 0 {
		lim.Work = 100000
	}
	if lim.Depth == 0 {
		lim.Depth = 256
	}
	return prepWalk{ctx: ctx, remaining: lim.Work, depth: lim.Depth}
}

func (w *prepWalk) finish() error {
	if w.err != nil {
		return w.err
	}
	return w.ctx.Err()
}

func (w *prepWalk) visit(depth int) bool {
	if w.err != nil {
		return false
	}
	if err := w.ctx.Err(); err != nil {
		w.err = err
		return false
	}
	if w.remaining <= 0 || depth > w.depth {
		w.err = ErrBudget
		return false
	}
	w.remaining--
	return true
}

func (w *prepWalk) visitCost(depth, cost int) bool {
	if w.err != nil {
		return false
	}
	if err := w.ctx.Err(); err != nil {
		w.err = err
		return false
	}
	if cost < 1 {
		cost = 1
	}
	if w.remaining < cost || depth > w.depth {
		w.err = ErrBudget
		return false
	}
	w.remaining -= cost
	return true
}

func (w *prepWalk) validatesSibling(s *jsonschema.Schema, value any) bool {
	if !w.visit(0) {
		return false
	}
	if fastRejectFiniteString(s, value) {
		return false
	}
	var memo *schemavalidate.Memo
	if w.compatCache != nil {
		switch value.(type) {
		case map[string]any, []any:
			if w.valMemo == nil {
				w.valMemo = schemavalidate.NewMemo()
			}
			memo = w.valMemo
		}
	}
	valid := schemavalidate.ValidMemo(s, value, memo)
	if err := w.ctx.Err(); err != nil {
		w.err = err
		return false
	}
	return valid
}

func isPureRefSchema(s *jsonschema.Schema) bool {
	if s.Ref == nil || isUnsupportedNode(s, true) {
		return false
	}
	return s.Bool == nil &&
		s.Types == nil &&
		s.Enum == nil &&
		s.Const == nil &&
		len(s.AllOf) == 0 &&
		len(s.AnyOf) == 0 &&
		len(s.OneOf) == 0 &&
		s.Format == nil &&
		s.MaxProperties == nil &&
		s.MinProperties == nil &&
		len(s.Required) == 0 &&
		len(s.Properties) == 0 &&
		s.AdditionalProperties == nil &&
		len(s.DependentRequired) == 0 &&
		s.MinItems == nil &&
		s.MaxItems == nil &&
		!s.UniqueItems &&
		s.Contains == nil &&
		s.Items == nil &&
		s.AdditionalItems == nil &&
		len(s.PrefixItems) == 0 &&
		s.Items2020 == nil &&
		s.MinLength == nil &&
		s.MaxLength == nil &&
		s.Pattern == nil &&
		s.ContentEncoding == nil &&
		s.ContentMediaType == nil &&
		s.ContentSchema == nil &&
		s.Maximum == nil &&
		s.Minimum == nil &&
		s.ExclusiveMaximum == nil &&
		s.ExclusiveMinimum == nil &&
		s.MultipleOf == nil &&
		len(s.Extensions) == 0 &&
		s.Title == "" &&
		s.Description == "" &&
		s.Default == nil &&
		s.Comment == "" &&
		!s.ReadOnly &&
		!s.WriteOnly &&
		len(s.Examples) == 0 &&
		!s.Deprecated
}

// Prepare indexes a compiled jsonschema/v6 graph for repeated and incremental
// queries. The returned *Prepared is immutable and safe for concurrent use.
func Prepare(root *jsonschema.Schema) *Prepared {
	p := &Prepared{
		nodes: make(map[*jsonschema.Schema]*prepNode),
	}
	if root == nil {
		return p
	}
	var all []*prepNode
	var boolTrueNode, boolFalseNode *prepNode
	getBoolNode := func(v bool) *prepNode {
		if v {
			if boolTrueNode == nil {
				boolTrueNode = &prepNode{
					id:       uint32(len(all) + 1),
					schema:   boolSchemaTrue,
					typeMask: allTypes,
				}
				all = append(all, boolTrueNode)
			}
			return boolTrueNode
		}
		if boolFalseNode == nil {
			boolFalseNode = &prepNode{
				id:        uint32(len(all) + 1),
				schema:    boolSchemaFalse,
				boolFalse: true,
				typeMask:  0,
			}
			all = append(all, boolFalseNode)
		}
		return boolFalseNode
	}

	var index func(s *jsonschema.Schema) *prepNode
	index = func(s *jsonschema.Schema) *prepNode {
		if s == nil {
			return nil
		}
		if pn, ok := p.nodes[s]; ok {
			return pn
		}
		pn := &prepNode{
			id:                uint32(len(all) + 1),
			schema:            s,
			unsupportedStrict: isUnsupportedNode(s, true),
			boolFalse:         s.Bool != nil && !*s.Bool,
			closedAddl:        closedAddl(s),
			hasUnions:         len(s.AnyOf) > 0 || len(s.OneOf) > 0,
			typeMask:          allTypes,
			isPureRef:         isPureRefSchema(s),
		}
		if pn.boolFalse {
			pn.typeMask = 0
		} else if s.Types != nil {
			pn.typeMask = typesToMask(s.Types)
		}
		p.nodes[s] = pn
		all = append(all, pn)

		if len(s.Required) > 0 {
			pn.requiredSet = make(map[string]struct{}, len(s.Required))
			for _, r := range s.Required {
				pn.requiredSet[r] = struct{}{}
			}
		}
		if s.Ref != nil {
			pn.ref = index(s.Ref)
		}
		if len(s.AllOf) > 0 {
			pn.allOf = make([]*prepNode, len(s.AllOf))
			for i, c := range s.AllOf {
				pn.allOf[i] = index(c)
			}
		}
		if len(s.AnyOf) > 0 {
			pn.anyOf = make([]*prepNode, len(s.AnyOf))
			for i, c := range s.AnyOf {
				pn.anyOf[i] = index(c)
			}
		}
		if len(s.OneOf) > 0 {
			pn.oneOf = make([]*prepNode, len(s.OneOf))
			for i, c := range s.OneOf {
				pn.oneOf[i] = index(c)
			}
		}
		if len(s.Properties) > 0 {
			pn.props = make(map[string]*prepNode, len(s.Properties))
			for k, c := range s.Properties {
				pn.props[k] = index(c)
			}
		}
		if add, ok := s.AdditionalProperties.(*jsonschema.Schema); ok && add != nil {
			pn.addlProp = index(add)
		}
		if len(s.PrefixItems) > 0 {
			pn.prefixItems = make([]*prepNode, len(s.PrefixItems))
			for i, c := range s.PrefixItems {
				pn.prefixItems[i] = index(c)
			}
		}
		if s.Items2020 != nil {
			pn.items2020 = index(s.Items2020)
		}
		switch items := s.Items.(type) {
		case *jsonschema.Schema:
			pn.itemsSchema = index(items)
		case []*jsonschema.Schema:
			pn.itemsTuple = make([]*prepNode, len(items))
			for i, c := range items {
				pn.itemsTuple[i] = index(c)
			}
			switch add := s.AdditionalItems.(type) {
			case *jsonschema.Schema:
				pn.addlItems = index(add)
			case bool:
				pn.addlItems = getBoolNode(add)
			}
		}
		return pn
	}

	p.root = index(root)

	// Pass 1: compute finite() over Ref/AllOf/AnyOf/OneOf with cycle protection.
	// State: 0 = unvisited, 1 = visiting, 2 = done.
	finState := make([]uint8, len(all)+1)
	var computeFinite func(pn *prepNode) bool
	computeFinite = func(pn *prepNode) bool {
		if pn == nil {
			return false
		}
		if finState[pn.id] == 2 {
			return pn.finite
		}
		if finState[pn.id] == 1 {
			pn.closureCyclic = true
			return false
		}
		finState[pn.id] = 1
		res := pn.schema.Const != nil || pn.schema.Enum != nil
		if !res && pn.ref != nil && computeFinite(pn.ref) {
			res = true
		}
		if !res {
			for _, c := range pn.allOf {
				if computeFinite(c) {
					res = true
					break
				}
			}
		}
		if !res {
			for _, c := range pn.anyOf {
				if computeFinite(c) {
					res = true
					break
				}
			}
		}
		if !res {
			for _, c := range pn.oneOf {
				if computeFinite(c) {
					res = true
					break
				}
			}
		}
		pn.finite = res
		finState[pn.id] = 2
		return res
	}
	for _, pn := range all {
		computeFinite(pn)
	}

	// Pass 2: compute canonical target (eliding pure-$ref chains) and Ref/AllOf closures.
	for _, pn := range all {
		cur := pn
		hops := 0
		var visited []*prepNode
		cyclic := false
		for cur.isPureRef && cur.ref != nil {
			if slices.Contains(visited, cur) {
				cyclic = true
				break
			}
			visited = append(visited, cur)
			cur = cur.ref
			hops++
		}
		if cyclic {
			pn.canon = pn
			pn.canonHops = 0
			pn.closureCyclic = true
		} else {
			pn.canon = cur
			pn.canonHops = hops
		}
	}

	for _, pn := range all {
		var closure []*prepNode
		var depths []int
		inPath := make(map[*prepNode]bool, 4)
		seen := make(map[*prepNode]bool, 4)
		cyclic := pn.closureCyclic

		var collect func(n *prepNode, d int)
		collect = func(n *prepNode, d int) {
			if n == nil {
				return
			}
			if inPath[n] {
				cyclic = true
				return
			}
			if seen[n] {
				return
			}
			seen[n] = true
			inPath[n] = true
			closure = append(closure, n)
			depths = append(depths, d)
			if n.ref != nil {
				collect(n.ref, d+1)
			}
			for _, c := range n.allOf {
				collect(c, d+1)
			}
			delete(inPath, n)
		}
		collect(pn, 0)

		pn.closure = closure
		pn.closureDepth = depths
		pn.closureCyclic = cyclic
		mask := allTypes
		for i, m := range closure {
			if depths[i] > pn.closureMaxDepth {
				pn.closureMaxDepth = depths[i]
			}
			if m.unsupportedStrict {
				pn.closureUnsupported = true
			}
			if m.boolFalse {
				pn.closureBoolFalse = true
			}
			if m.closedAddl {
				pn.closureAnyClosed = true
			}
			if m.hasUnions {
				pn.closureHasUnions = true
			}
			mask &= m.typeMask
			for k, propNode := range m.props {
				if propNode != nil && propNode.finite {
					pn.closureFiniteProps = append(pn.closureFiniteProps, finitePropEntry{
						name:   k,
						schema: propNode.schema,
					})
				}
			}
		}
		if pn.closureBoolFalse {
			mask = 0
		}
		pn.closureTypeMask = mask
		if len(closure) == 1 && ((len(pn.anyOf) > 0) != (len(pn.oneOf) > 0)) &&
			!pn.unsupportedStrict && !pn.boolFalse && !pn.closedAddl &&
			pn.typeMask == allTypes && len(pn.props) == 0 && pn.addlProp == nil &&
			len(pn.prefixItems) == 0 && pn.items2020 == nil && pn.itemsSchema == nil &&
			len(pn.itemsTuple) == 0 && len(pn.requiredSet) == 0 &&
			pn.schema.Const == nil && pn.schema.Enum == nil &&
			pn.schema.Title == "" && pn.schema.Description == "" &&
			pn.schema.Default == nil && !pn.schema.Deprecated {
			pn.isPureSingleUnion = true
		}
	}

	// Pass 3: compute unionFiniteProps for nodes whose closure contains AnyOf/OneOf,
	// and mark same-level AnyOf/OneOf cycles.
	unionState := make([]uint8, len(all)+1)
	var collectUnionFinites func(pn *prepNode) []string
	collectUnionFinites = func(pn *prepNode) []string {
		if pn == nil {
			return nil
		}
		if unionState[pn.id] == 2 {
			return pn.unionFiniteProps
		}
		if unionState[pn.id] == 1 {
			pn.closureCyclic = true
			return nil
		}
		unionState[pn.id] = 1
		if pn.closureHasUnions {
			var names []string
			addName := func(name string) {
				if !slices.Contains(names, name) {
					names = append(names, name)
				}
			}
			addBranch := func(b *prepNode) {
				if b == nil {
					return
				}
				for _, fp := range b.closureFiniteProps {
					addName(fp.name)
				}
				for _, name := range collectUnionFinites(b) {
					addName(name)
				}
			}
			for _, m := range pn.closure {
				for _, b := range m.anyOf {
					addBranch(b)
				}
				for _, b := range m.oneOf {
					addBranch(b)
				}
			}
			pn.unionFiniteProps = names
		}
		unionState[pn.id] = 2
		return pn.unionFiniteProps
	}
	for _, pn := range all {
		if pn.closureHasUnions {
			collectUnionFinites(pn)
		}
	}

	return p
}

func (b cursorBranch) nodeCount() int {
	if len(b.multi) > 0 {
		return len(b.multi)
	}
	if b.single != nil {
		return 1
	}
	return 0
}

func (b cursorBranch) nodeAt(i int) *prepNode {
	if len(b.multi) > 0 {
		return b.multi[i]
	}
	return b.single
}

func makeBranchSlab(nodes []*prepNode, unsatisfied bool, slab *[]*prepNode) cursorBranch {
	switch len(nodes) {
	case 0:
		return cursorBranch{unsatisfied: unsatisfied}
	case 1:
		return cursorBranch{single: nodes[0], unsatisfied: unsatisfied}
	default:
		out := nodes[:0]
		for _, nd := range nodes {
			if !slices.Contains(out, nd) {
				out = append(out, nd)
			}
		}
		if len(out) == 1 {
			return cursorBranch{single: out[0], unsatisfied: unsatisfied}
		}
		if slab != nil {
			start := len(*slab)
			*slab = append(*slab, out...)
			end := len(*slab)
			return cursorBranch{multi: (*slab)[start:end:end], unsatisfied: unsatisfied}
		}
		cp := make([]*prepNode, len(out))
		copy(cp, out)
		return cursorBranch{multi: cp, unsatisfied: unsatisfied}
	}
}

func makeBranch(nodes []*prepNode, unsatisfied bool) cursorBranch {
	return makeBranchSlab(nodes, unsatisfied, nil)
}

func branchEqual(a, b cursorBranch) bool {
	if a.unsatisfied != b.unsatisfied {
		return false
	}
	na, nb := a.nodeCount(), b.nodeCount()
	if na != nb {
		return false
	}
	if na == 0 {
		return true
	}
	if na == 1 {
		return a.nodeAt(0) == b.nodeAt(0)
	}
	return slices.Equal(a.multi, b.multi)
}

func appendUniqueBranch(dst []cursorBranch, b cursorBranch) []cursorBranch {
	for _, existing := range dst {
		if branchEqual(existing, b) {
			return dst
		}
	}
	return append(dst, b)
}

func (c Cursor) rawCount() int {
	if c.hasOneRaw {
		return 1
	}
	return len(c.manyRaw)
}

func (c Cursor) rawAt(i int) cursorBranch {
	if c.hasOneRaw {
		return c.oneRaw
	}
	return c.manyRaw[i]
}

func (c Cursor) resCount() int {
	if c.hasOneRes {
		return 1
	}
	return len(c.manyRes)
}

func (c Cursor) resAt(i int) cursorBranch {
	if c.hasOneRes {
		return c.oneRes
	}
	return c.manyRes[i]
}

func branchHasUnions(b cursorBranch) bool {
	if b.single != nil {
		return b.single.closureHasUnions
	}
	for _, pn := range b.multi {
		if pn.closureHasUnions {
			return true
		}
	}
	return false
}

func (c Cursor) resSlice(one *[1]cursorBranch) []cursorBranch {
	if c.hasOneRes {
		one[0] = c.oneRes
		return one[:]
	}
	return c.manyRes
}

func (c Cursor) rawSlice(one *[1]cursorBranch) []cursorBranch {
	if c.hasOneRaw {
		one[0] = c.oneRaw
		return one[:]
	}
	return c.manyRaw
}

func (c Cursor) setRaw(branches []cursorBranch) Cursor {
	c.hasUnionRaw = false
	if len(branches) == 1 {
		c.hasOneRaw = true
		c.oneRaw = branches[0]
		c.manyRaw = nil
		c.hasUnionRaw = branchHasUnions(branches[0])
	} else {
		c.hasOneRaw = false
		c.oneRaw = cursorBranch{}
		if len(branches) > 0 {
			cp := make([]cursorBranch, len(branches))
			copy(cp, branches)
			c.manyRaw = cp
			for _, b := range cp {
				if branchHasUnions(b) {
					c.hasUnionRaw = true
					break
				}
			}
		} else {
			c.manyRaw = nil
		}
	}
	return c
}

func (c Cursor) setRes(branches []cursorBranch) Cursor {
	if len(branches) == 1 {
		c.hasOneRes = true
		c.oneRes = branches[0]
		c.manyRes = nil
	} else {
		c.hasOneRes = false
		c.oneRes = cursorBranch{}
		if len(branches) > 0 {
			cp := make([]cursorBranch, len(branches))
			copy(cp, branches)
			c.manyRes = cp
		} else {
			c.manyRes = nil
		}
	}
	return c
}

func (w *prepWalk) prepCompatible(pn *prepNode, value any, excludeKey string, hasExclude bool, depth int) bool {
	if pn == nil {
		return false
	}
	if !w.visit(depth) {
		return false
	}
	if w.compatCache != nil {
		if res, ok := w.compatCache[prepCompatKey{pn, excludeKey, hasExclude}]; ok {
			return res
		}
	}
	res := w.prepCompatibleUncached(pn, value, excludeKey, hasExclude, depth)
	if w.err == nil && w.compatCache != nil {
		w.compatCache[prepCompatKey{pn, excludeKey, hasExclude}] = res
	}
	return res
}

func hasNestedUnions(branches []*prepNode) bool {
	for _, b := range branches {
		if b != nil && b.closureHasUnions {
			return true
		}
	}
	return false
}

func (w *prepWalk) prepCompatibleUncached(pn *prepNode, value any, excludeKey string, hasExclude bool, depth int) bool {
	if pn.closureBoolFalse {
		return false
	}
	if len(pn.closureFiniteProps) > 0 {
		if obj, ok := value.(map[string]any); ok {
			for _, fp := range pn.closureFiniteProps {
				if hasExclude && fp.name == excludeKey {
					continue
				}
				if v, exists := obj[fp.name]; exists {
					if !w.validatesSibling(fp.schema, v) {
						return false
					}
				}
			}
		}
	}
	if pn.closureCyclic {
		w.err = ErrBudget
		return false
	}
	if depth+pn.closureMaxDepth > w.depth {
		w.err = ErrBudget
		return false
	}
	if !pn.closureHasUnions {
		return w.err == nil
	}
	for i, m := range pn.closure {
		if !m.hasUnions {
			continue
		}
		md := depth + pn.closureDepth[i]
		if len(m.anyOf) > 0 {
			if len(m.anyOf) > 2 && w.compatCache == nil && hasNestedUnions(m.anyOf) {
				w.compatCache = make(map[prepCompatKey]bool, 16)
			}
			matched := false
			for _, c := range m.anyOf {
				if w.prepCompatible(c, value, excludeKey, hasExclude, md+1) {
					matched = true
					break
				}
				if w.err != nil {
					return false
				}
			}
			if !matched {
				return false
			}
		}
		if len(m.oneOf) > 0 {
			if len(m.oneOf) > 2 && w.compatCache == nil && hasNestedUnions(m.oneOf) {
				w.compatCache = make(map[prepCompatKey]bool, 16)
			}
			matched := false
			for _, c := range m.oneOf {
				if w.prepCompatible(c, value, excludeKey, hasExclude, md+1) {
					matched = true
					break
				}
				if w.err != nil {
					return false
				}
			}
			if !matched {
				return false
			}
		}
	}
	return w.err == nil
}

// expandNode inspects pn's Ref/AllOf closure and expands any AnyOf/OneOf unions
// compatible with value (excluding excludeKey when hasExclude is true).
// Results are appended to dst.
func (w *prepWalk) expandNode(dst []cursorBranch, pn *prepNode, value any, excludeKey string, hasExclude bool, depth int, amb *bool, allowPureFast bool) []cursorBranch {
	if pn == nil {
		return dst
	}
	if !w.visitCost(depth, len(pn.closure)) {
		return nil
	}
	if pn.closureCyclic {
		w.err = ErrBudget
		return nil
	}
	if depth+pn.closureMaxDepth > w.depth {
		w.err = ErrBudget
		return nil
	}
	if pn.closureUnsupported {
		w.err = ErrUnsupported
		return nil
	}
	if !pn.closureHasUnions {
		return appendUniqueBranch(dst, cursorBranch{single: pn})
	}

	// Fast path for a pure single union wrapper directly present in raw (e.g.
	// root anyOf of N versions): avoid merging pn into every branch via
	// multiSlab; Cursor.Nodes still includes pn from raw. Nested pure single
	// unions (allowPureFast == false) take the general path so inner union
	// nodes remain preserved in Cursor.Nodes.
	if allowPureFast && pn.isPureSingleUnion {
		branches := pn.anyOf
		if len(branches) == 0 {
			branches = pn.oneOf
		}
		if len(branches) > 2 && w.compatCache == nil && hasNestedUnions(branches) {
			w.compatCache = make(map[prepCompatKey]bool, 16)
		}
		var possBuf [32]*prepNode
		poss := possBuf[:0]
		for _, b := range branches {
			if w.prepCompatible(b, value, excludeKey, hasExclude, depth+1) {
				poss = append(poss, b)
			}
			if w.err != nil {
				return nil
			}
		}
		if len(poss) > 1 {
			*amb = true
		}
		if len(poss) == 0 {
			return appendUniqueBranch(dst, cursorBranch{single: pn, unsatisfied: true})
		}
		for _, b := range poss {
			if b.canonHops > 0 && !w.visitCost(depth+1+b.canonHops, b.canonHops) {
				return nil
			}
			target := b.canon
			td := depth + 1 + b.canonHops
			if !target.closureHasUnions {
				if !w.visitCost(td, len(target.closure)) {
					return nil
				}
				if target.closureCyclic || td+target.closureMaxDepth > w.depth {
					w.err = ErrBudget
					return nil
				}
				if target.closureUnsupported {
					w.err = ErrUnsupported
					return nil
				}
				dst = appendUniqueBranch(dst, cursorBranch{single: target})
				continue
			}
			dst = w.expandNode(dst, target, value, excludeKey, hasExclude, td, amb, false)
			if w.err != nil {
				return nil
			}
		}
		return dst
	}

	var curBuf [1]cursorBranch
	curBuf[0] = cursorBranch{single: pn}
	cur := curBuf[:]
	for i, m := range pn.closure {
		if !m.hasUnions {
			continue
		}
		md := depth + pn.closureDepth[i]
		for g := range 2 {
			branches := m.anyOf
			if g == 1 {
				branches = m.oneOf
			}
			if len(branches) == 0 {
				continue
			}
			if len(branches) > 2 && w.compatCache == nil && hasNestedUnions(branches) {
				w.compatCache = make(map[prepCompatKey]bool, 16)
			}
			var possBuf [32]*prepNode
			poss := possBuf[:0]
			for _, b := range branches {
				if w.prepCompatible(b, value, excludeKey, hasExclude, md+1) {
					poss = append(poss, b)
				}
				if w.err != nil {
					return nil
				}
			}
			if len(poss) > 1 {
				*amb = true
			}
			if len(poss) == 0 {
				for idx := range cur {
					cur[idx].unsatisfied = true
				}
				continue
			}
			var subBuf [32]cursorBranch
			subs := subBuf[:0]
			for _, b := range poss {
				if b.canonHops > 0 && !w.visitCost(md+1+b.canonHops, b.canonHops) {
					return nil
				}
				target := b.canon
				td := md + 1 + b.canonHops
				if !target.closureHasUnions {
					if !w.visitCost(td, len(target.closure)) {
						return nil
					}
					if target.closureCyclic || td+target.closureMaxDepth > w.depth {
						w.err = ErrBudget
						return nil
					}
					if target.closureUnsupported {
						w.err = ErrUnsupported
						return nil
					}
					subs = appendUniqueBranch(subs, cursorBranch{single: target})
					continue
				}
				subs = w.expandNode(subs, target, value, excludeKey, hasExclude, td, amb, false)
				if w.err != nil {
					return nil
				}
			}
			next := make([]cursorBranch, 0, len(cur)*len(subs))
			multiSlab := make([]*prepNode, 0, len(cur)*len(subs)*2)
			for _, base := range cur {
				for _, sub := range subs {
					if !w.visit(md) {
						return nil
					}
					merged := mergeBranchesSlab(base, sub, &multiSlab)
					next = appendUniqueBranch(next, merged)
				}
			}
			cur = next
		}
	}
	for _, eb := range cur {
		dst = appendUniqueBranch(dst, eb)
	}
	return dst
}

func mergeBranches(a, b cursorBranch) cursorBranch {
	return mergeBranchesSlab(a, b, nil)
}

func mergeBranchesSlab(a, b cursorBranch, slab *[]*prepNode) cursorBranch {
	unsat := a.unsatisfied || b.unsatisfied
	na, nb := a.nodeCount(), b.nodeCount()
	if na == 0 {
		b.unsatisfied = unsat
		return b
	}
	if nb == 0 {
		a.unsatisfied = unsat
		return a
	}
	if na == 1 && nb == 1 && a.single == b.single {
		return cursorBranch{single: a.single, unsatisfied: unsat}
	}
	var buf [8]*prepNode
	nodes := buf[:0]
	for i := range na {
		nodes = append(nodes, a.nodeAt(i))
	}
	for i := range nb {
		nodes = append(nodes, b.nodeAt(i))
	}
	return makeBranchSlab(nodes, unsat, slab)
}

func (w *prepWalk) expandRawBranches(dst []cursorBranch, raw []cursorBranch, value any, excludeKey string, hasExclude bool, depth int, amb *bool) []cursorBranch {
	if len(raw) == 0 {
		return dst
	}
	for _, b := range raw {
		n := b.nodeCount()
		if n == 0 {
			dst = appendUniqueBranch(dst, b)
			continue
		}
		if n == 1 {
			pn := b.single
			if !b.unsatisfied {
				dst = w.expandNode(dst, pn, value, excludeKey, hasExclude, depth, amb, true)
				if w.err != nil {
					return nil
				}
				continue
			}
			var tmpBuf [32]cursorBranch
			expanded := w.expandNode(tmpBuf[:0], pn, value, excludeKey, hasExclude, depth, amb, true)
			if w.err != nil {
				return nil
			}
			for _, eb := range expanded {
				eb.unsatisfied = true
				dst = appendUniqueBranch(dst, eb)
			}
			continue
		}
		var accBuf [1]cursorBranch
		accBuf[0] = cursorBranch{unsatisfied: b.unsatisfied}
		acc := accBuf[:]
		for j := range n {
			var expBuf [32]cursorBranch
			expanded := w.expandNode(expBuf[:0], b.nodeAt(j), value, excludeKey, hasExclude, depth, amb, true)
			if w.err != nil {
				return nil
			}
			next := make([]cursorBranch, 0, len(acc)*len(expanded))
			multiSlab := make([]*prepNode, 0, len(acc)*len(expanded)*2)
			for _, base := range acc {
				for _, eb := range expanded {
					if !w.visit(depth) {
						return nil
					}
					next = appendUniqueBranch(next, mergeBranchesSlab(base, eb, &multiSlab))
				}
			}
			acc = next
		}
		for _, eb := range acc {
			dst = appendUniqueBranch(dst, eb)
		}
	}
	return dst
}

func (c Cursor) needsReexpandForKey(key string) bool {
	if !c.hasUnionRaw {
		return false
	}
	obj, ok := c.value.(map[string]any)
	if !ok {
		return false
	}
	if _, exists := obj[key]; !exists {
		return false
	}
	rc := c.rawCount()
	for i := range rc {
		b := c.rawAt(i)
		n := b.nodeCount()
		for j := range n {
			pn := b.nodeAt(j)
			if pn.closureHasUnions && slices.Contains(pn.unionFiniteProps, key) {
				return true
			}
		}
	}
	return false
}

// Root returns a Cursor positioned at the root of p for the supplied document value.
func (p *Prepared) Root(ctx context.Context, value any, limits Limits) (Cursor, error) {
	if err := ctx.Err(); err != nil {
		return Cursor{}, err
	}
	if p == nil || p.root == nil {
		w := newPrepWalk(ctx, limits)
		if err := w.finish(); err != nil {
			return Cursor{}, err
		}
		return Cursor{prep: p, value: value}, nil
	}
	w := newPrepWalk(ctx, limits)
	return p.rootWithWalk(&w, value)
}

func (p *Prepared) rootWithWalk(w *prepWalk, value any) (Cursor, error) {
	if p == nil || p.root == nil {
		if err := w.finish(); err != nil {
			return Cursor{}, err
		}
		return Cursor{prep: p, value: value}, nil
	}
	target := p.root.canon
	startDepth := p.root.canonHops
	if p.root.canonHops > 0 && !w.visitCost(startDepth, p.root.canonHops) {
		return Cursor{}, w.finish()
	}
	// Ultra-fast path for non-union root.
	if !target.closureHasUnions && !target.closureCyclic && !target.closureUnsupported {
		if !w.visitCost(startDepth+target.closureMaxDepth, len(target.closure)) {
			return Cursor{}, w.finish()
		}
		b := cursorBranch{single: target}
		return Cursor{
			prep:      p,
			value:     value,
			depth:     startDepth,
			hasOneRaw: true,
			oneRaw:    b,
			hasOneRes: true,
			oneRes:    b,
		}, nil
	}
	amb := false
	var resBuf [32]cursorBranch
	res := w.expandNode(resBuf[:0], target, value, "", false, startDepth, &amb, true)
	if err := w.finish(); err != nil {
		return Cursor{}, err
	}
	c := Cursor{
		prep:        p,
		value:       value,
		depth:       startDepth,
		ambiguous:   amb,
		hasUnionRaw: target.closureHasUnions,
		hasOneRaw:   true,
		oneRaw:      cursorBranch{single: target},
	}
	return c.setRes(res), nil
}

// At navigates from the root of p along path to return a Cursor at that position.
func (p *Prepared) At(ctx context.Context, path []string, value any, limits Limits) (Cursor, error) {
	w := newPrepWalk(ctx, limits)
	return p.atWithWalk(&w, path, value)
}

func (p *Prepared) atWithWalk(w *prepWalk, path []string, value any) (Cursor, error) {
	if len(path) == 0 {
		return p.rootWithWalk(w, value)
	}
	if p == nil || p.root == nil {
		if err := w.finish(); err != nil {
			return Cursor{}, err
		}
		return Cursor{prep: p, value: value}, nil
	}

	target := p.root.canon
	depth := p.root.canonHops
	if p.root.canonHops > 0 && !w.visitCost(depth, p.root.canonHops) {
		return Cursor{}, w.finish()
	}

	var rawA, rawB [32]cursorBranch
	rawA[0] = cursorBranch{single: target}
	curBranches := rawA[:1]
	useA := true
	curVal := value
	amb := false

	for i, seg := range path {
		var expBuf [32]cursorBranch
		var expanded []cursorBranch
		if _, isArr := curVal.([]any); isArr {
			expanded = w.expandRawBranches(expBuf[:0], curBranches, curVal, "", false, depth, &amb)
		} else {
			expanded = w.expandRawBranches(expBuf[:0], curBranches, curVal, seg, true, depth, &amb)
		}
		if w.err != nil {
			return Cursor{}, w.finish()
		}
		var dst []cursorBranch
		if useA {
			dst = rawB[:0]
		} else {
			dst = rawA[:0]
		}
		useA = !useA
		var nextBranches []cursorBranch
		var nextDepth int
		if arr, isArr := curVal.([]any); isArr {
			idx, err := strconv.Atoi(seg)
			if err != nil {
				idx = -1
			}
			nextBranches, nextDepth = stepBranchesItem(w, dst, expanded, idx, depth)
			if idx >= 0 && idx < len(arr) {
				curVal = arr[idx]
			} else {
				curVal = nil
			}
		} else {
			nextBranches, nextDepth = stepBranchesProperty(w, dst, expanded, seg, depth)
			if obj, ok := curVal.(map[string]any); ok {
				curVal = obj[seg]
			} else {
				curVal = nil
			}
		}
		if w.err != nil {
			return Cursor{}, w.finish()
		}
		curBranches = nextBranches
		depth = nextDepth
		if i == len(path)-1 {
			break
		}
	}

	// Final expansion at target position (excludeKey = none).
	var resBuf [32]cursorBranch
	res := w.expandRawBranches(resBuf[:0], curBranches, curVal, "", false, depth, &amb)
	if err := w.finish(); err != nil {
		return Cursor{}, err
	}
	c := Cursor{
		prep:      p,
		value:     curVal,
		depth:     depth,
		ambiguous: amb,
	}
	c = c.setRaw(curBranches)
	return c.setRes(res), nil
}

// Lookup returns the deduplicated active schema nodes at path using the
// precomputed index p.
func (p *Prepared) Lookup(ctx context.Context, path []string, value any, limits Limits) (Result, error) {
	cur, err := p.At(ctx, path, value, limits)
	if err != nil {
		return Result{}, err
	}
	return Result{
		Nodes:     cur.Nodes(),
		Ambiguous: cur.Ambiguous(),
		Complete:  true,
	}, nil
}

// Properties returns all allowed object properties at path in deterministic
// name order along with whether multiple schema alternatives remain active.
func (p *Prepared) Properties(ctx context.Context, path []string, value any, limits Limits) ([]PropertyInfo, bool, error) {
	w := newPrepWalk(ctx, limits)
	cur, err := p.atWithWalk(&w, path, value)
	if err != nil {
		return nil, false, err
	}
	props, err := cur.propertiesWithWalk(&w)
	if err != nil {
		return nil, false, err
	}
	return props, cur.Ambiguous(), nil
}

// Nodes returns the deduplicated compiled schema nodes active at this cursor.
func (c Cursor) Nodes() []*jsonschema.Schema {
	rc := c.resCount()
	if rc == 0 {
		return []*jsonschema.Schema{}
	}
	if !c.hasUnionRaw && rc == 1 && c.oneRes.single != nil && len(c.oneRes.single.closure) == 1 {
		return []*jsonschema.Schema{c.oneRes.single.schema}
	}
	out := make([]*jsonschema.Schema, 0, rc+1)
	var seen map[*jsonschema.Schema]bool
	add := func(s *jsonschema.Schema) {
		if seen == nil {
			if len(out) < 32 {
				if slices.Contains(out, s) {
					return
				}
				out = append(out, s)
				return
			}
			seen = make(map[*jsonschema.Schema]bool, len(out)+16)
			for _, x := range out {
				seen[x] = true
			}
		}
		if seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	if c.hasUnionRaw {
		rawCnt := c.rawCount()
		for i := range rawCnt {
			b := c.rawAt(i)
			n := b.nodeCount()
			for j := range n {
				pn := b.nodeAt(j)
				if pn.isPureSingleUnion {
					add(pn.schema)
				}
			}
		}
	}
	for i := range rc {
		b := c.resAt(i)
		n := b.nodeCount()
		for j := range n {
			pn := b.nodeAt(j)
			for _, m := range pn.closure {
				add(m.schema)
			}
		}
	}
	return out
}

// Ambiguous reports whether multiple union alternatives remained compatible
// along the path to this cursor.
func (c Cursor) Ambiguous() bool {
	return c.ambiguous
}

// Empty reports whether no schema nodes are active at this cursor.
func (c Cursor) Empty() bool {
	rc := c.resCount()
	for i := range rc {
		if c.resAt(i).nodeCount() > 0 {
			return false
		}
	}
	return true
}

func prepChildObj(m *prepNode, key string) *prepNode {
	if c := m.props[key]; c != nil {
		return c
	}
	return m.addlProp
}

func prepChildArr(m *prepNode, i int) *prepNode {
	if i < 0 {
		return nil
	}
	if i < len(m.prefixItems) {
		return m.prefixItems[i]
	}
	if m.items2020 != nil {
		return m.items2020
	}
	if m.itemsSchema != nil {
		return m.itemsSchema
	}
	if len(m.itemsTuple) > 0 {
		if i < len(m.itemsTuple) {
			return m.itemsTuple[i]
		}
		return m.addlItems
	}
	return nil
}

func stepBranchesProperty(w *prepWalk, out []cursorBranch, branches []cursorBranch, key string, depth int) ([]cursorBranch, int) {
	nextDepth := depth + 1
	for _, b := range branches {
		n := b.nodeCount()
		if n == 0 {
			out = appendUniqueBranch(out, b)
			continue
		}
		unsat := b.unsatisfied
		var childBuf [8]*prepNode
		children := childBuf[:0]
		for j := range n {
			pn := b.nodeAt(j)
			if pn.closureBoolFalse {
				unsat = true
			}
			for k, m := range pn.closure {
				if c := prepChildObj(m, key); c != nil {
					if c.canonHops > 0 && !w.visitCost(depth+pn.closureDepth[k]+1+c.canonHops, c.canonHops) {
						return nil, 0
					}
					if d := depth + pn.closureDepth[k] + 1 + c.canonHops; d > nextDepth {
						nextDepth = d
					}
					children = append(children, c.canon)
				} else if m.closedAddl {
					unsat = true
				}
			}
		}
		nb := makeBranch(children, unsat)
		out = appendUniqueBranch(out, nb)
	}
	return out, nextDepth
}

func stepBranchesItem(w *prepWalk, out []cursorBranch, branches []cursorBranch, index int, depth int) ([]cursorBranch, int) {
	nextDepth := depth + 1
	for _, b := range branches {
		n := b.nodeCount()
		if n == 0 {
			out = appendUniqueBranch(out, b)
			continue
		}
		unsat := b.unsatisfied
		var childBuf [8]*prepNode
		children := childBuf[:0]
		for j := range n {
			pn := b.nodeAt(j)
			if pn.closureBoolFalse {
				unsat = true
			}
			for k, m := range pn.closure {
				if c := prepChildArr(m, index); c != nil {
					if c.canonHops > 0 && !w.visitCost(depth+pn.closureDepth[k]+1+c.canonHops, c.canonHops) {
						return nil, 0
					}
					if d := depth + pn.closureDepth[k] + 1 + c.canonHops; d > nextDepth {
						nextDepth = d
					}
					children = append(children, c.canon)
				}
			}
		}
		nb := makeBranch(children, unsat)
		out = appendUniqueBranch(out, nb)
	}
	return out, nextDepth
}

// StepProperty advances the cursor by one object property key without
// re-traversing from the schema root.
func (c Cursor) StepProperty(ctx context.Context, key string, childValue any, limits Limits) (Cursor, error) {
	if err := ctx.Err(); err != nil {
		return Cursor{}, err
	}
	// Ultra-fast zero-allocation path: single resolved node, single-node closure,
	// no unions at parent or child, no exclusion sensitivity.
	if c.hasOneRes && c.oneRes.single != nil && !c.needsReexpandForKey(key) {
		pn := c.oneRes.single
		if len(pn.closure) == 1 && !pn.closureCyclic {
			maxWork := limits.Work
			if maxWork == 0 {
				maxWork = 100000
			}
			maxDepth := limits.Depth
			if maxDepth == 0 {
				maxDepth = 256
			}
			if maxWork > 0 {
				if child := prepChildObj(pn, key); child != nil {
					target := child.canon
					nextDepth := c.depth + 1 + child.canonHops
					if !target.closureHasUnions && !target.closureCyclic && !target.closureUnsupported &&
						nextDepth+target.closureMaxDepth <= maxDepth && maxWork >= child.canonHops+len(target.closure) {
						b := cursorBranch{single: target, unsatisfied: c.oneRes.unsatisfied || pn.boolFalse}
						return Cursor{
							prep:      c.prep,
							value:     childValue,
							depth:     nextDepth,
							ambiguous: c.ambiguous,
							hasOneRaw: true,
							oneRaw:    b,
							hasOneRes: true,
							oneRes:    b,
						}, nil
					}
				} else if c.depth+1 <= maxDepth {
					b := cursorBranch{unsatisfied: c.oneRes.unsatisfied || pn.boolFalse || pn.closedAddl}
					return Cursor{
						prep:      c.prep,
						value:     childValue,
						depth:     c.depth + 1,
						ambiguous: c.ambiguous,
						hasOneRaw: true,
						oneRaw:    b,
						hasOneRes: true,
						oneRes:    b,
					}, nil
				}
			}
		}
	}

	w := newPrepWalk(ctx, limits)
	if w.remaining <= 0 || c.depth+1 > w.depth {
		w.err = ErrBudget
		return Cursor{}, w.finish()
	}
	amb := c.ambiguous
	var oneBuf [1]cursorBranch
	var activeBuf [32]cursorBranch
	var active []cursorBranch
	if c.needsReexpandForKey(key) {
		var rawOne [1]cursorBranch
		active = w.expandRawBranches(activeBuf[:0], c.rawSlice(&rawOne), c.value, key, true, c.depth, &amb)
		if w.err != nil {
			return Cursor{}, w.finish()
		}
	} else {
		active = c.resSlice(&oneBuf)
	}
	var nextRawBuf [32]cursorBranch
	nextRaw, nextDepth := stepBranchesProperty(&w, nextRawBuf[:0], active, key, c.depth)
	if w.err != nil {
		return Cursor{}, w.finish()
	}
	var nextResBuf [32]cursorBranch
	nextRes := w.expandRawBranches(nextResBuf[:0], nextRaw, childValue, "", false, nextDepth, &amb)
	if err := w.finish(); err != nil {
		return Cursor{}, err
	}
	out := Cursor{
		prep:      c.prep,
		value:     childValue,
		depth:     nextDepth,
		ambiguous: amb,
	}
	out = out.setRaw(nextRaw)
	return out.setRes(nextRes), nil
}

// StepItem advances the cursor by one array item index without re-traversing
// from the schema root.
func (c Cursor) StepItem(ctx context.Context, index int, childValue any, limits Limits) (Cursor, error) {
	if err := ctx.Err(); err != nil {
		return Cursor{}, err
	}
	// Ultra-fast zero-allocation path: single resolved node with single-node closure.
	if c.hasOneRes && c.oneRes.single != nil {
		pn := c.oneRes.single
		if len(pn.closure) == 1 && !pn.closureCyclic {
			maxWork := limits.Work
			if maxWork == 0 {
				maxWork = 100000
			}
			maxDepth := limits.Depth
			if maxDepth == 0 {
				maxDepth = 256
			}
			if maxWork > 0 {
				if child := prepChildArr(pn, index); child != nil {
					target := child.canon
					nextDepth := c.depth + 1 + child.canonHops
					if !target.closureHasUnions && !target.closureCyclic && !target.closureUnsupported &&
						nextDepth+target.closureMaxDepth <= maxDepth && maxWork >= child.canonHops+len(target.closure) {
						b := cursorBranch{single: target, unsatisfied: c.oneRes.unsatisfied || pn.boolFalse}
						return Cursor{
							prep:      c.prep,
							value:     childValue,
							depth:     nextDepth,
							ambiguous: c.ambiguous,
							hasOneRaw: true,
							oneRaw:    b,
							hasOneRes: true,
							oneRes:    b,
						}, nil
					}
				} else if c.depth+1 <= maxDepth {
					b := cursorBranch{unsatisfied: c.oneRes.unsatisfied || pn.boolFalse}
					return Cursor{
						prep:      c.prep,
						value:     childValue,
						depth:     c.depth + 1,
						ambiguous: c.ambiguous,
						hasOneRaw: true,
						oneRaw:    b,
						hasOneRes: true,
						oneRes:    b,
					}, nil
				}
			}
		}
	}

	w := newPrepWalk(ctx, limits)
	if w.remaining <= 0 || c.depth+1 > w.depth {
		w.err = ErrBudget
		return Cursor{}, w.finish()
	}
	amb := c.ambiguous
	var oneBuf [1]cursorBranch
	active := c.resSlice(&oneBuf)
	var nextRawBuf [32]cursorBranch
	nextRaw, nextDepth := stepBranchesItem(&w, nextRawBuf[:0], active, index, c.depth)
	if w.err != nil {
		return Cursor{}, w.finish()
	}
	var nextResBuf [32]cursorBranch
	nextRes := w.expandRawBranches(nextResBuf[:0], nextRaw, childValue, "", false, nextDepth, &amb)
	if err := w.finish(); err != nil {
		return Cursor{}, err
	}
	out := Cursor{
		prep:      c.prep,
		value:     childValue,
		depth:     nextDepth,
		ambiguous: amb,
	}
	out = out.setRaw(nextRaw)
	return out.setRes(nextRes), nil
}

// checkZeroPathAllowed checks whether pn is satisfiable at len(path) == 0 for
// AllowsKey (respecting boolFalse, unsupportedStrict, depth, and AnyOf/OneOf).
func (w *prepWalk) checkZeroPathAllowed(pn *prepNode, childVal any, depth int) bool {
	if pn == nil {
		return true
	}
	if !w.visitCost(depth, len(pn.closure)) {
		return false
	}
	if pn.closureCyclic {
		w.err = ErrBudget
		return false
	}
	if depth+pn.closureMaxDepth > w.depth {
		w.err = ErrBudget
		return false
	}
	if pn.closureUnsupported {
		w.err = ErrUnsupported
		return false
	}
	if pn.closureBoolFalse {
		return false
	}
	if !pn.closureHasUnions {
		return true
	}
	for i, m := range pn.closure {
		if !m.hasUnions {
			continue
		}
		md := depth + pn.closureDepth[i]
		for g := range 2 {
			branches := m.anyOf
			if g == 1 {
				branches = m.oneOf
			}
			if len(branches) == 0 {
				continue
			}
			if len(branches) > 2 && w.compatCache == nil && hasNestedUnions(branches) {
				w.compatCache = make(map[prepCompatKey]bool, 16)
			}
			matched := false
			for _, b := range branches {
				if w.prepCompatible(b, childVal, "", false, md+1) && w.checkZeroPathAllowed(b.canon, childVal, md+1+b.canonHops) {
					matched = true
					break
				}
				if w.err != nil {
					return false
				}
			}
			if !matched {
				return false
			}
		}
	}
	return w.err == nil
}

func (w *prepWalk) branchAllowsKey(b cursorBranch, key string, parentVal any, depth int) bool {
	if b.unsatisfied {
		return false
	}
	n := b.nodeCount()
	if n == 0 {
		return true
	}
	arr, isArr := parentVal.([]any)
	var arrIdx int
	if isArr {
		idx, err := strconv.Atoi(key)
		if err != nil {
			arrIdx = -1
		} else {
			arrIdx = idx
		}
	}
	var childVal any
	if isArr {
		if arrIdx >= 0 && arrIdx < len(arr) {
			childVal = arr[arrIdx]
		}
	} else if obj, ok := parentVal.(map[string]any); ok {
		childVal = obj[key]
	}
	for j := range n {
		pn := b.nodeAt(j)
		if pn.closureBoolFalse {
			return false
		}
		for k, m := range pn.closure {
			var child *prepNode
			if isArr {
				child = prepChildArr(m, arrIdx)
			} else {
				child = prepChildObj(m, key)
			}
			if child == nil {
				if !isArr && m.closedAddl {
					return false
				}
				continue
			}
			if child.canonHops > 0 && !w.visitCost(depth+pn.closureDepth[k]+1+child.canonHops, child.canonHops) {
				return false
			}
			if !w.checkZeroPathAllowed(child.canon, childVal, depth+pn.closureDepth[k]+1+child.canonHops) {
				return false
			}
		}
	}
	return w.err == nil
}

// AllowsKey reports whether key is permitted as a child of this cursor.
func (c Cursor) AllowsKey(ctx context.Context, key string, limits Limits) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// Ultra-fast zero-allocation path for single non-union object node.
	if c.hasOneRes && c.oneRes.single != nil && !c.needsReexpandForKey(key) {
		if _, isArr := c.value.([]any); !isArr {
			pn := c.oneRes.single
			if len(pn.closure) == 1 && !pn.closureCyclic {
				maxWork := limits.Work
				if maxWork == 0 {
					maxWork = 100000
				}
				maxDepth := limits.Depth
				if maxDepth == 0 {
					maxDepth = 256
				}
				if maxWork > 0 && c.depth <= maxDepth {
					if c.oneRes.unsatisfied || pn.boolFalse {
						return false, nil
					}
					child := prepChildObj(pn, key)
					if child == nil {
						return !pn.closedAddl, nil
					}
					target := child.canon
					if !target.closureHasUnions && !target.closureCyclic && !target.closureUnsupported &&
						c.depth+1+child.canonHops+target.closureMaxDepth <= maxDepth &&
						maxWork >= 1+child.canonHops+len(target.closure) {
						return !target.closureBoolFalse, nil
					}
				}
			}
		}
	}

	w := newPrepWalk(ctx, limits)
	if !w.visit(c.depth) {
		return false, w.finish()
	}
	if c.needsReexpandForKey(key) {
		amb := c.ambiguous
		var rawOne [1]cursorBranch
		var activeBuf [32]cursorBranch
		active := w.expandRawBranches(activeBuf[:0], c.rawSlice(&rawOne), c.value, key, true, c.depth, &amb)
		if w.err != nil {
			return false, w.finish()
		}
		for _, b := range active {
			if w.branchAllowsKey(b, key, c.value, c.depth) {
				return true, nil
			}
			if w.err != nil {
				return false, w.finish()
			}
		}
		return false, w.finish()
	}
	rc := c.resCount()
	for i := range rc {
		if w.branchAllowsKey(c.resAt(i), key, c.value, c.depth) {
			return true, nil
		}
		if w.err != nil {
			return false, w.finish()
		}
	}
	return false, w.finish()
}

func branchTypeMask(b cursorBranch) uint8 {
	if b.unsatisfied {
		return 0
	}
	mask := allTypes
	n := b.nodeCount()
	for i := range n {
		mask &= b.nodeAt(i).closureTypeMask
	}
	return mask
}

// Type returns the schema type description at this cursor.
func (c Cursor) Type(ctx context.Context, limits Limits) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	maxWork := limits.Work
	if maxWork == 0 {
		maxWork = 100000
	}
	maxDepth := limits.Depth
	if maxDepth == 0 {
		maxDepth = 256
	}
	if maxWork <= 0 || c.depth > maxDepth {
		return "", ErrBudget
	}
	rc := c.resCount()
	if rc == 0 {
		return "unspecified", nil
	}
	var union uint8
	for i := range rc {
		union |= branchTypeMask(c.resAt(i))
	}
	return typeMaskStrings[union], nil
}

// Properties returns all allowed object properties at this cursor in
// deterministic name order, computing types, metadata, required flags, and
// child schema nodes in a single pass.
func (c Cursor) Properties(ctx context.Context, limits Limits) ([]PropertyInfo, error) {
	w := newPrepWalk(ctx, limits)
	return c.propertiesWithWalk(&w)
}

func (c Cursor) propertiesWithWalk(w *prepWalk) ([]PropertyInfo, error) {
	if !w.visit(c.depth) {
		return nil, w.finish()
	}
	if _, isArr := c.value.([]any); isArr {
		return []PropertyInfo{}, nil
	}
	rc := c.resCount()
	if rc == 0 {
		return []PropertyInfo{}, nil
	}

	// Collect candidate property names and required set from active resolved nodes.
	var names []string
	var nameSet map[string]struct{}
	var requiredSet map[string]struct{}

	// Fast path when single branch with single node and single closure member:
	// all keys in pn.props are unique without a dedup map.
	singleFast := rc == 1 && c.oneRes.single != nil && len(c.oneRes.single.closure) == 1 && !c.oneRes.unsatisfied && !c.oneRes.single.boolFalse
	if singleFast {
		pn := c.oneRes.single
		if len(pn.props) == 0 {
			return []PropertyInfo{}, nil
		}
		names = make([]string, 0, len(pn.props))
		for k := range pn.props {
			names = append(names, k)
		}
		requiredSet = pn.requiredSet
	} else {
		nameSet = make(map[string]struct{}, 16)
		for i := range rc {
			b := c.resAt(i)
			n := b.nodeCount()
			for j := range n {
				pn := b.nodeAt(j)
				for _, m := range pn.closure {
					for k := range m.props {
						if _, exists := nameSet[k]; !exists {
							nameSet[k] = struct{}{}
							names = append(names, k)
						}
					}
					if len(m.requiredSet) > 0 {
						if requiredSet == nil {
							requiredSet = make(map[string]struct{}, len(m.requiredSet))
						}
						for r := range m.requiredSet {
							requiredSet[r] = struct{}{}
						}
					}
				}
			}
		}
		if len(names) == 0 {
			return []PropertyInfo{}, nil
		}
	}

	slices.Sort(names)

	objVal, _ := c.value.(map[string]any)
	out := make([]PropertyInfo, 0, len(names))
	// Single slab backing for all PropertyInfo.Nodes slices.
	nodeSlab := make([]*jsonschema.Schema, 0, len(names)*2)

	for _, name := range names {
		var childVal any
		if objVal != nil {
			childVal = objVal[name]
		}

		// Ultra-fast single-node, non-union child path.
		if singleFast && !c.needsReexpandForKey(name) {
			child := c.oneRes.single.props[name]
			target := child.canon
			childDepth := c.depth + 1 + child.canonHops
			if !target.closureHasUnions && !target.closureCyclic && !target.closureUnsupported {
				if !w.visitCost(childDepth+target.closureMaxDepth, child.canonHops+len(target.closure)) {
					return nil, w.finish()
				}
				if target.closureBoolFalse {
					continue
				}
				start := len(nodeSlab)
				var desc string
				var def *any
				deprecated := false
				for _, m := range target.closure {
					s := m.schema
					nodeSlab = append(nodeSlab, s)
					if desc == "" && s.Description != "" {
						desc = s.Description
					}
					if def == nil && s.Default != nil {
						def = s.Default
					}
					if s.Deprecated {
						deprecated = true
					}
				}
				end := len(nodeSlab)
				_, req := requiredSet[name]
				out = append(out, PropertyInfo{
					Name:        name,
					Type:        typeMaskStrings[target.closureTypeMask],
					Description: desc,
					Default:     def,
					Deprecated:  deprecated,
					Required:    req,
					Nodes:       nodeSlab[start:end:end],
				})
				continue
			}
		}

		// General path (handles multi-branch unions, allOf, closedAddl, excludeKey).
		var oneBuf [1]cursorBranch
		var activeBuf [32]cursorBranch
		var active []cursorBranch
		if c.needsReexpandForKey(name) {
			amb := c.ambiguous
			var rawOne [1]cursorBranch
			active = w.expandRawBranches(activeBuf[:0], c.rawSlice(&rawOne), c.value, name, true, c.depth, &amb)
			if w.err != nil {
				return nil, w.finish()
			}
		} else {
			active = c.resSlice(&oneBuf)
		}

		allowed := false
		for _, b := range active {
			if w.branchAllowsKey(b, name, c.value, c.depth) {
				allowed = true
				break
			}
			if w.err != nil {
				return nil, w.finish()
			}
		}
		if !allowed {
			continue
		}

		var steppedBuf [32]cursorBranch
		stepped, nextDepth := stepBranchesProperty(w, steppedBuf[:0], active, name, c.depth)
		if w.err != nil {
			return nil, w.finish()
		}
		amb := c.ambiguous
		var resolvedBuf [32]cursorBranch
		resolved := w.expandRawBranches(resolvedBuf[:0], stepped, childVal, "", false, nextDepth, &amb)
		if w.err != nil {
			return nil, w.finish()
		}

		var unionMask uint8
		start := len(nodeSlab)
		var desc string
		var def *any
		deprecated := false
		for _, sb := range stepped {
			n := sb.nodeCount()
			for j := range n {
				pn := sb.nodeAt(j)
				if pn.isPureSingleUnion && !slices.Contains(nodeSlab[start:], pn.schema) {
					nodeSlab = append(nodeSlab, pn.schema)
				}
			}
		}
		for _, rb := range resolved {
			unionMask |= branchTypeMask(rb)
			n := rb.nodeCount()
			for j := range n {
				pn := rb.nodeAt(j)
				for _, m := range pn.closure {
					s := m.schema
					if !slices.Contains(nodeSlab[start:], s) {
						nodeSlab = append(nodeSlab, s)
						if desc == "" && s.Description != "" {
							desc = s.Description
						}
						if def == nil && s.Default != nil {
							def = s.Default
						}
						if s.Deprecated {
							deprecated = true
						}
					}
				}
			}
		}
		end := len(nodeSlab)
		_, req := requiredSet[name]
		out = append(out, PropertyInfo{
			Name:        name,
			Type:        typeMaskStrings[unionMask],
			Description: desc,
			Default:     def,
			Deprecated:  deprecated,
			Required:    req,
			Nodes:       nodeSlab[start:end:end],
		})
	}
	if err := w.finish(); err != nil {
		return nil, err
	}
	return out, nil
}

// Properties returns all allowed object properties at path in deterministic
// name order along with whether multiple schema alternatives remain active.
// For repeated queries against the same schema, prefer Prepare(root).Properties.
func Properties(ctx context.Context, root *jsonschema.Schema, path []string, value any, limits Limits) ([]PropertyInfo, bool, error) {
	w := newWalk(ctx, limits)
	var ns []*jsonschema.Schema
	amb := false
	var seen seenSet
	w.nodes(root, path, value, 0, &ns, &amb, &seen, false, false)
	if err := w.finish(); err != nil {
		return nil, false, err
	}
	targetVal := value
	for _, seg := range path {
		targetVal = member(targetVal, seg)
	}
	if _, isArr := targetVal.([]any); isArr {
		return []PropertyInfo{}, amb, nil
	}

	nameSet := make(map[string]struct{}, 16)
	var names []string
	var requiredSet map[string]struct{}
	for _, s := range ns {
		for k := range s.Properties {
			if _, exists := nameSet[k]; !exists {
				nameSet[k] = struct{}{}
				names = append(names, k)
			}
		}
		if len(s.Required) > 0 {
			if requiredSet == nil {
				requiredSet = make(map[string]struct{}, len(s.Required))
			}
			for _, r := range s.Required {
				requiredSet[r] = struct{}{}
			}
		}
	}
	if len(names) == 0 {
		return []PropertyInfo{}, amb, nil
	}
	slices.Sort(names)

	childPath := make([]string, len(path)+1)
	copy(childPath, path)
	out := make([]PropertyInfo, 0, len(names))
	nodeSlab := make([]*jsonschema.Schema, 0, len(names)*2)

	for _, name := range names {
		childPath[len(path)] = name
		// Clear path-dependent caches while preserving finiteCache and valMemo.
		if w.compatCache != nil {
			clear(w.compatCache)
		}
		w.checkCache.clear()
		w.typesCache.clear()
		allowed := w.checkPath(root, childPath, value, nil, false, 0, false, false)
		if w.err != nil {
			return nil, false, w.finish()
		}
		if !allowed {
			continue
		}
		mask, ok := w.types(root, childPath, value, 0, false, false)
		if w.err != nil {
			return nil, false, w.finish()
		}
		typeStr := "unspecified"
		if ok {
			typeStr = typeMaskStrings[mask]
		}
		var childNodes []*jsonschema.Schema
		childAmb := false
		var childSeen seenSet
		w.nodes(root, childPath, value, 0, &childNodes, &childAmb, &childSeen, false, false)
		if w.err != nil {
			return nil, false, w.finish()
		}
		start := len(nodeSlab)
		var desc string
		var def *any
		deprecated := false
		for _, s := range childNodes {
			if isPureRefSchema(s) {
				continue
			}
			if !slices.Contains(nodeSlab[start:], s) {
				nodeSlab = append(nodeSlab, s)
				if desc == "" && s.Description != "" {
					desc = s.Description
				}
				if def == nil && s.Default != nil {
					def = s.Default
				}
				if s.Deprecated {
					deprecated = true
				}
			}
		}
		end := len(nodeSlab)
		_, req := requiredSet[name]
		out = append(out, PropertyInfo{
			Name:        name,
			Type:        typeStr,
			Description: desc,
			Default:     def,
			Deprecated:  deprecated,
			Required:    req,
			Nodes:       nodeSlab[start:end:end],
		})
	}
	if err := w.finish(); err != nil {
		return nil, false, err
	}
	return out, amb, nil
}
