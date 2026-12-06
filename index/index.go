package index

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

type (
	identity struct{ marker byte }
	lookup   struct {
		scope Scope
		key   Key
	}
	uriSet map[source.URI]struct{}
	stored struct {
		scope Scope
		facts Facts
		bytes int
	}
	entry struct {
		uri      source.URI
		scope    Scope
		revision source.Revision
		serial   uint64
		data     *stored
	}
	scopeState struct {
		generation  uint64
		files       map[source.URI]*scopeMember
		first, last *scopeMember
		pending     int
	}
	scopeMember struct {
		uri            source.URI
		file           *entry
		pending        bool
		previous, next *scopeMember
	}
	Index struct {
		mu                        sync.RWMutex
		owner                     *identity
		limits                    Limits
		generation                uint64
		files                     map[source.URI]*entry
		scopes                    map[Scope]*scopeState
		definitions, dependencies map[lookup]uriSet
		symbols, uses, strings    int
	}
)

func New(limits Limits) (*Index, error) {
	if limits.Files <= 0 || limits.Symbols <= 0 || limits.References <= 0 || limits.Bytes <= 0 {
		return nil, fmt.Errorf("index: limits must be positive")
	}
	return &Index{owner: &identity{}, limits: limits, files: map[source.URI]*entry{}, scopes: map[Scope]*scopeState{}, definitions: map[lookup]uriSet{}, dependencies: map[lookup]uriSet{}}, nil
}
func (i *Index) Begin(uri source.URI, scope Scope, revision source.Revision) (Ticket, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.owner == nil || uri == "" {
		return Ticket{}, fmt.Errorf("index: initialized index and nonempty URI required")
	}
	e := i.files[uri]
	if e != nil && revision < e.revision {
		return Ticket{}, fmt.Errorf("%w: revision decreased", ErrStaleTicket)
	}
	bytes := i.strings
	if e == nil {
		if len(i.files) >= i.limits.Files || len(uri) > i.limits.Bytes-bytes {
			return Ticket{}, ErrLimit
		}
		bytes += len(uri)
	} else {
		bytes -= len(e.scope)
	}
	if len(scope) > i.limits.Bytes-bytes {
		return Ticket{}, ErrLimit
	}
	if err := i.advance(); err != nil {
		return Ticket{}, err
	}
	if e == nil {
		e = &entry{uri: source.URI(strings.Clone(string(uri)))}
		i.files[e.uri] = e
	} else if e.scope != scope && (e.data == nil || e.data.scope != e.scope) {
		i.detach(e.scope, e.uri)
	}
	e.scope, e.revision, e.serial, i.strings = Scope(strings.Clone(string(scope))), revision, i.generation, bytes+len(scope)
	i.attach(e.scope, e.uri, true)
	if e.data != nil && e.data.scope != e.scope {
		i.attach(e.data.scope, e.uri, true)
	}
	return Ticket{i.owner, e.uri, e.serial}, nil
}
func (i *Index) Commit(ticket Ticket, facts Facts) (Change, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	e, err := i.ticketEntry(ticket)
	if err != nil {
		return Change{}, err
	}
	bytes, err := i.measure(facts)
	if err != nil {
		return Change{}, err
	}
	if err = validate(facts); err != nil {
		return Change{}, err
	}
	if len(e.scope) > i.limits.Bytes-bytes || !i.fits(e.data, facts, bytes+len(e.scope)) {
		return Change{}, ErrLimit
	}
	if err = i.advance(); err != nil {
		return Change{}, err
	}
	bytes += len(e.scope)
	changed, affected := e.data == nil || e.data.scope != e.scope || !sameMeaning(e.data.facts, facts), uriSet{e.uri: {}}
	if changed {
		i.affected(e.data, affected)
		i.affected(&stored{scope: e.scope, facts: facts}, affected)
	}
	i.forget(e)
	e.data, e.serial = &stored{e.scope, cloneFacts(facts), bytes}, 0
	i.symbols, i.uses, i.strings = i.symbols+len(facts.Symbols), i.uses+useCount(facts), i.strings+bytes
	i.updateLinks(e.data.scope, e.uri, e.data.facts, true)
	i.attach(e.scope, e.uri, false)
	return Change{i.generation, changed, sortedURIs(affected)}, nil
}
func (i *Index) Reuse(ticket Ticket) (Change, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	e, err := i.ticketEntry(ticket)
	if err != nil {
		return Change{}, err
	}
	if e.data == nil || e.data.scope != e.scope {
		return Change{}, ErrNoPrevious
	}
	if err := i.advance(); err != nil {
		return Change{}, err
	}
	e.serial = 0
	i.attach(e.scope, e.uri, false)
	return Change{Generation: i.generation, Affected: []source.URI{e.uri}}, nil
}
func (i *Index) Remove(uri source.URI) (Change, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	e := i.files[uri]
	if e == nil {
		return Change{Generation: i.generation}, nil
	}
	if err := i.advance(); err != nil {
		return Change{}, err
	}
	affected, changed := uriSet{e.uri: {}}, e.data != nil
	i.affected(e.data, affected)
	i.forget(e)
	i.detach(e.scope, e.uri)
	i.strings -= len(e.uri) + len(e.scope)
	delete(i.files, e.uri)
	return Change{i.generation, changed, sortedURIs(affected)}, nil
}
func (i *Index) ticketEntry(ticket Ticket) (*entry, error) {
	e := i.files[ticket.uri]
	if ticket.owner == nil || ticket.owner != i.owner || e == nil || e.serial != ticket.serial {
		return nil, ErrStaleTicket
	}
	return e, nil
}
func (i *Index) advance() error {
	if i.generation == ^uint64(0) {
		return fmt.Errorf("index: generation exhausted")
	}
	i.generation++
	return nil
}
func (i *Index) attach(scope Scope, uri source.URI, pending bool) {
	s := i.scopes[scope]
	if s == nil {
		s = &scopeState{files: map[source.URI]*scopeMember{}}
		i.scopes[scope] = s
	}
	m := s.files[uri]
	if m == nil {
		f := i.files[uri]
		m = &scopeMember{uri: f.uri, file: f, previous: s.last}
		if s.last != nil {
			s.last.next = m
		} else {
			s.first = m
		}
		s.last, s.files[uri] = m, m
	}
	if m.pending != pending {
		if pending {
			s.pending++
		} else {
			s.pending--
		}
	}
	m.pending, s.generation = pending, i.generation
}
func (i *Index) detach(scope Scope, uri source.URI) {
	s := i.scopes[scope]
	if s == nil || s.files[uri] == nil {
		return
	}
	m := s.files[uri]
	if m.pending {
		s.pending--
	}
	if m.previous != nil {
		m.previous.next = m.next
	} else {
		s.first = m.next
	}
	if m.next != nil {
		m.next.previous = m.previous
	} else {
		s.last = m.previous
	}
	m.previous, m.next, s.generation = nil, nil, i.generation
	if delete(s.files, uri); len(s.files) == 0 {
		delete(i.scopes, scope)
	}
}
func (i *Index) updateLinks(scope Scope, uri source.URI, f Facts, addLink bool) {
	op := func(t map[lookup]uriSet, k Key) {
		key := lookup{scope, k}
		if addLink {
			if t[key] == nil {
				t[key] = uriSet{}
			}
			t[key][uri] = struct{}{}
		} else if delete(t[key], uri); len(t[key]) == 0 {
			delete(t, key)
		}
	}
	for _, s := range f.Symbols {
		op(i.definitions, s.Key)
	}
	for _, r := range f.References {
		op(i.dependencies, r.Target)
	}
	for _, k := range f.Dependencies {
		op(i.dependencies, k)
	}
}
func (i *Index) forget(e *entry) {
	if old := e.data; old != nil {
		i.updateLinks(old.scope, e.uri, old.facts, false)
		i.symbols, i.uses, i.strings = i.symbols-len(old.facts.Symbols), i.uses-useCount(old.facts), i.strings-old.bytes
		if old.scope != e.scope {
			i.detach(old.scope, e.uri)
		}
		e.data = nil
	}
}
func (i *Index) affected(data *stored, result uriSet) {
	if data != nil {
		for _, s := range data.facts.Symbols {
			for uri := range i.dependencies[lookup{data.scope, s.Key}] {
				result[uri] = struct{}{}
			}
		}
	}
}
func sortedURIs(set uriSet) []source.URI {
	if len(set) == 0 {
		return []source.URI{}
	}
	out := make([]source.URI, 0, len(set))
	for uri := range set {
		out = append(out, uri)
	}
	if len(out) > 1 {
		slices.Sort(out)
	}
	return out
}
