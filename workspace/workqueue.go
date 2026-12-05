package workspace

import (
	"container/list"
	"fmt"
	"sync"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

type (
	WorkTicket struct {
		URI      source.URI
		Priority Priority
		owner    *WorkQueue
		run      *workRun
	}
	workRun   struct{ retired bool }
	workEntry struct {
		job            Job
		waiting, ready bool
		run            *workRun
		element        *list.Element
	}
	WorkQueue struct {
		mu                                                   sync.Mutex
		readyCapacity, capacity, readyCount, waiting, cursor int
		ready, overflow                                      [3]list.List
		entries                                              map[source.URI]*workEntry
		wake                                                 chan struct{}
	}
)

func NewWorkQueue(readyCapacity, outstandingCapacity int) (*WorkQueue, error) {
	if readyCapacity <= 0 || outstandingCapacity < readyCapacity {
		return nil, fmt.Errorf("workspace: positive ready capacity within outstanding capacity required")
	}
	return &WorkQueue{readyCapacity: readyCapacity, capacity: outstandingCapacity, entries: map[source.URI]*workEntry{}, wake: make(chan struct{}, 1)}, nil
}
func (q *WorkQueue) Put(job Job) error {
	if job.URI == "" || job.Priority > Background {
		return fmt.Errorf("workspace: invalid job")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	e := q.entries[job.URI]
	if e == nil {
		if len(q.entries) == q.capacity {
			return ErrLimit
		}
		e = &workEntry{job: job}
		q.entries[job.URI] = e
	}
	if e.waiting && job.Priority >= e.job.Priority {
		return nil
	}
	if e.element != nil {
		q.detach(e)
	}
	if !e.waiting {
		e.waiting, q.waiting = true, q.waiting+1
	}
	e.job.Priority = job.Priority
	if e.run == nil {
		q.place(e, false, false)
	}
	q.refill()
	return nil
}
func (q *WorkQueue) Pop() (WorkTicket, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	p, ok := nextPriority(&q.cursor, func(p Priority) bool {
		return q.ready[p].Len() != 0 || q.overflow[p].Len() != 0
	})
	if !ok {
		return WorkTicket{}, false
	}
	el := q.ready[p].Front()
	if el == nil {
		el = q.overflow[p].Front()
	}
	e := el.Value.(*workEntry)
	q.detach(e)
	e.waiting, q.waiting, e.run = false, q.waiting-1, &workRun{}
	t := WorkTicket{e.job.URI, p, q, e.run}
	q.refill()
	return t, true
}
func (q *WorkQueue) Complete(ticket WorkTicket) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	e := q.entries[ticket.URI]
	if ticket.owner != q || ticket.run == nil || e == nil || e.run != ticket.run {
		return false
	}
	accepted := !e.run.retired
	e.run = nil
	if e.waiting {
		q.place(e, false, false)
	} else {
		delete(q.entries, ticket.URI)
	}
	q.refill()
	return accepted
}
func (q *WorkQueue) Remove(uri source.URI) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if e := q.entries[uri]; e != nil {
		if e.element != nil {
			q.detach(e)
		}
		if e.waiting {
			e.waiting, q.waiting = false, q.waiting-1
		}
		if e.run != nil {
			e.run.retired = true
		} else {
			delete(q.entries, uri)
		}
		q.refill()
	}
}
func (q *WorkQueue) Pending(uri source.URI) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.entries[uri] != nil
}
func (q *WorkQueue) Running(uri source.URI) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.entries[uri] != nil && q.entries[uri].run != nil
}
func (q *WorkQueue) Waiting(uri source.URI) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.entries[uri] != nil && q.entries[uri].waiting
}
func (q *WorkQueue) Len() int              { q.mu.Lock(); defer q.mu.Unlock(); return q.readyCount }
func (q *WorkQueue) Backlog() int          { q.mu.Lock(); defer q.mu.Unlock(); return q.waiting - q.readyCount }
func (q *WorkQueue) Wake() <-chan struct{} { return q.wake }

func (q *WorkQueue) detach(e *workEntry) {
	if e.ready {
		q.ready[e.job.Priority].Remove(e.element)
		q.readyCount--
	} else {
		q.overflow[e.job.Priority].Remove(e.element)
	}
	e.element = nil
}
func (q *WorkQueue) place(e *workEntry, ready, front bool) {
	lane := &q.overflow[e.job.Priority]
	if ready {
		lane, q.readyCount = &q.ready[e.job.Priority], q.readyCount+1
	}
	e.ready = ready
	if front {
		e.element = lane.PushFront(e)
	} else {
		e.element = lane.PushBack(e)
	}
}
func (q *WorkQueue) refill() {
	for p := Current; p <= Background; p++ {
		for q.overflow[p].Len() != 0 {
			if q.readyCount == q.readyCapacity {
				displaced := false
				for lower := Background; lower > p; lower-- {
					if el := q.ready[lower].Back(); el != nil {
						d := el.Value.(*workEntry)
						q.detach(d)
						q.place(d, false, true)
						displaced = true
						break
					}
				}
				if !displaced {
					break
				}
			}
			e := q.overflow[p].Front().Value.(*workEntry)
			q.detach(e)
			q.place(e, true, false)
		}
	}
	if q.readyCount != 0 {
		select {
		case q.wake <- struct{}{}:
		default:
		}
	}
}
