// Package workspace provides bounded input, scheduling, and resumable discovery primitives.
package workspace

import (
	"errors"
	"fmt"
	"sync"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

var (
	ErrStale   = errors.New("workspace: stale input")
	ErrLimit   = errors.New("workspace: capacity exceeded")
	ErrOverlay = errors.New("workspace: open buffer is authoritative")
)

type (
	DocumentLimits struct{ Entries, FileBytes, OpenBytes int }
	document       struct {
		read uint64
		open *source.Snapshot
	}
	ReadTicket struct {
		owner *Documents
		uri   source.URI
		read  uint64
	}
	Documents struct {
		mu      sync.RWMutex
		limits  DocumentLimits
		serial  uint64
		bytes   int
		entries map[source.URI]document
	}
)

func NewDocuments(limits DocumentLimits) (*Documents, error) {
	if limits.Entries <= 0 || limits.FileBytes <= 0 || limits.OpenBytes <= 0 {
		return nil, fmt.Errorf("workspace: document limits must be positive")
	}
	return &Documents{limits: limits, entries: map[source.URI]document{}}, nil
}
func (d *Documents) next() (uint64, error) {
	if d.serial == ^uint64(0) {
		return 0, ErrLimit
	}
	d.serial++
	return d.serial, nil
}
func (d *Documents) admit(uri source.URI) error {
	if uri == "" {
		return fmt.Errorf("workspace: empty URI")
	}
	if _, ok := d.entries[uri]; !ok && len(d.entries) >= d.limits.Entries {
		return ErrLimit
	}
	return nil
}
func (d *Documents) Open(uri source.URI, text string) (source.Snapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.admit(uri); err != nil {
		return source.Snapshot{}, err
	}
	if d.entries[uri].open != nil {
		return source.Snapshot{}, ErrOverlay
	}
	if len(text) > d.limits.FileBytes || len(text) > d.limits.OpenBytes-d.bytes {
		return source.Snapshot{}, ErrLimit
	}
	next, err := d.next()
	if err != nil {
		return source.Snapshot{}, err
	}
	s, err := source.New(uri, source.Revision(next), text)
	if err == nil {
		d.entries[uri], d.bytes = document{open: &s}, d.bytes+len(text)
	}
	return s, err
}
func (d *Documents) Change(uri source.URI, base source.Revision, changes []source.Change) (source.Snapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	cur := d.entries[uri].open
	if cur == nil || cur.Revision() != base {
		return source.Snapshot{}, ErrStale
	}
	avail, size := min(d.limits.FileBytes, d.limits.OpenBytes-(d.bytes-len(cur.Text()))), len(cur.Text())
	for _, ch := range changes {
		if ch.Range.Start < 0 || ch.Range.End < ch.Range.Start || ch.Range.End > size {
			return source.Snapshot{}, fmt.Errorf("workspace: invalid change range")
		}
		if size -= ch.Range.End - ch.Range.Start; len(ch.Text) > avail-size {
			return source.Snapshot{}, ErrLimit
		}
		size += len(ch.Text)
	}
	next, err := d.next()
	if err != nil {
		return source.Snapshot{}, err
	}
	s, err := cur.Apply(source.Revision(next), changes)
	if err == nil {
		d.bytes += len(s.Text()) - len(cur.Text())
		d.entries[uri] = document{open: &s}
	}
	return s, err
}
func (d *Documents) OpenBytes() int { d.mu.RLock(); defer d.mu.RUnlock(); return d.bytes }
func (d *Documents) Snapshot(uri source.URI) (source.Snapshot, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if s := d.entries[uri].open; s != nil {
		return *s, true
	}
	return source.Snapshot{}, false
}
func (d *Documents) BeginRead(uri source.URI) (ReadTicket, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.admit(uri); err != nil {
		return ReadTicket{}, err
	}
	if d.entries[uri].open != nil {
		return ReadTicket{}, ErrOverlay
	}
	next, err := d.next()
	if err != nil {
		return ReadTicket{}, err
	}
	d.entries[uri] = document{read: next}
	return ReadTicket{d, uri, next}, nil
}
func (d *Documents) PublishRead(ticket ReadTicket, text string) (source.Snapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, exists := d.entries[ticket.uri]
	if ticket.owner != d || !exists || entry.open != nil || ticket.read == 0 || entry.read != ticket.read {
		return source.Snapshot{}, ErrStale
	}
	delete(d.entries, ticket.uri)
	if len(text) > d.limits.FileBytes {
		return source.Snapshot{}, ErrLimit
	}
	return source.New(ticket.uri, source.Revision(ticket.read), text)
}
func (d *Documents) DiscardRead(ticket ReadTicket) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, exists := d.entries[ticket.uri]
	if ticket.owner != d || !exists || entry.open != nil || ticket.read == 0 || entry.read != ticket.read {
		return false
	}
	delete(d.entries, ticket.uri)
	return true
}
func (d *Documents) Invalidate(uri source.URI) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.entries[uri].open == nil {
		delete(d.entries, uri)
	}
}
func (d *Documents) Close(uri source.URI) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry := d.entries[uri]
	if entry.open != nil {
		d.bytes -= len(entry.open.Text())
	}
	delete(d.entries, uri)
	return entry.open != nil
}
