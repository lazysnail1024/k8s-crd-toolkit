package workspace

import (
	"fmt"
	"sync"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

type (
	WorkTicket struct {
		URI      source.URI
		Priority Priority
		owner    *WorkQueue
		run      uint64
	}
	workEntry struct {
		job                    Job
		waiting, ready, inLane bool
		retired                bool
		run                    uint64
		links                  listLink[workEntry]
	}
	WorkQueue struct {
		mu                                                   sync.Mutex
		readyCapacity, capacity, readyCount, waiting, cursor int
		nextRun                                              uint64
		ready, overflow                                      [3]intrusiveList[workEntry, *workEntry]
		entries                                              map[source.URI]*workEntry
		pool                                                 intrusivePool[workEntry, *workEntry]
		wake                                                 chan struct{}
	}
)

func (e *workEntry) link() *listLink[workEntry] { return &e.links }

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
		e = q.pool.Alloc()
		e.job = job
		q.entries[job.URI] = e
	}
	if e.waiting && job.Priority >= e.job.Priority {
		return nil
	}
	if e.inLane {
		q.detach(e)
	}
	if !e.waiting {
		e.waiting, q.waiting = true, q.waiting+1
	}
	e.job.Priority = job.Priority
	if e.run == 0 {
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
	e := q.ready[p].Front()
	if e == nil {
		e = q.overflow[p].Front()
	}
	q.detach(e)
	q.nextRun++
	e.waiting, q.waiting, e.run, e.retired = false, q.waiting-1, q.nextRun, false
	t := WorkTicket{e.job.URI, p, q, e.run}
	q.refill()
	return t, true
}
func (q *WorkQueue) Complete(ticket WorkTicket) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	e := q.entries[ticket.URI]
	if ticket.owner != q || ticket.run == 0 || e == nil || e.run != ticket.run {
		return false
	}
	accepted := !e.retired
	e.run, e.retired = 0, false
	if e.waiting {
		q.place(e, false, false)
	} else {
		delete(q.entries, ticket.URI)
		q.pool.Release(e)
	}
	q.refill()
	return accepted
}
func (q *WorkQueue) Remove(uri source.URI) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if e := q.entries[uri]; e != nil {
		if e.inLane {
			q.detach(e)
		}
		if e.waiting {
			e.waiting, q.waiting = false, q.waiting-1
		}
		if e.run != 0 {
			e.retired = true
		} else {
			delete(q.entries, uri)
			q.pool.Release(e)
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
	return q.entries[uri] != nil && q.entries[uri].run != 0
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
		q.ready[e.job.Priority].Remove(e)
		q.readyCount--
	} else {
		q.overflow[e.job.Priority].Remove(e)
	}
	e.inLane = false
}
func (q *WorkQueue) place(e *workEntry, ready, front bool) {
	lane := &q.overflow[e.job.Priority]
	if ready {
		lane, q.readyCount = &q.ready[e.job.Priority], q.readyCount+1
	}
	e.ready = ready
	e.inLane = true
	if front {
		lane.PushFront(e)
	} else {
		lane.PushBack(e)
	}
}
func (q *WorkQueue) refill() {
	for p := Current; p <= Background; p++ {
		for q.overflow[p].Len() != 0 {
			if q.readyCount == q.readyCapacity {
				displaced := false
				for lower := Background; lower > p; lower-- {
					if d := q.ready[lower].Back(); d != nil {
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
			e := q.overflow[p].Front()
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
