package workspace

import (
	"fmt"
	"sync"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

type Priority uint8

const (
	Current Priority = iota
	Related
	Background
)

type (
	Job struct {
		URI      source.URI
		Priority Priority
	}
	jobNode struct {
		job   Job
		links listLink[jobNode]
	}
	Queue struct {
		mu               sync.Mutex
		capacity, cursor int
		lanes            [3]intrusiveList[jobNode, *jobNode]
		pending          map[source.URI]*jobNode
		pool             intrusivePool[jobNode, *jobNode]
	}
)

var turns = [...]Priority{Current, Current, Current, Current, Current, Current, Current, Current, Related, Related, Related, Related, Background}

func (n *jobNode) link() *listLink[jobNode] { return &n.links }

func NewQueue(capacity int) (*Queue, error) {
	if capacity <= 0 {
		return nil, fmt.Errorf("workspace: queue capacity must be positive")
	}
	return &Queue{capacity: capacity, pending: map[source.URI]*jobNode{}}, nil
}
func (q *Queue) Put(job Job) error {
	if job.URI == "" || job.Priority > Background {
		return fmt.Errorf("workspace: invalid job")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if element, exists := q.pending[job.URI]; exists {
		prev := element.job
		if job.Priority >= prev.Priority {
			return nil
		}
		q.lanes[prev.Priority].Remove(element)
		element.job.Priority = job.Priority
		q.lanes[job.Priority].PushBack(element)
		return nil
	} else if len(q.pending) >= q.capacity {
		return ErrLimit
	}
	n := q.pool.Alloc()
	n.job = job
	q.lanes[job.Priority].PushBack(n)
	q.pending[job.URI] = n
	return nil
}
func (q *Queue) Pop() (Job, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	p, ok := nextPriority(&q.cursor, func(p Priority) bool { return q.lanes[p].Len() != 0 })
	if !ok {
		return Job{}, false
	}
	el := q.lanes[p].Front()
	job := el.job
	q.lanes[p].Remove(el)
	delete(q.pending, job.URI)
	q.pool.Release(el)
	return job, true
}
func nextPriority(cursor *int, available func(Priority) bool) (Priority, bool) {
	for range turns {
		p := turns[*cursor]
		if *cursor = (*cursor + 1) % len(turns); available(p) {
			return p, true
		}
	}
	return 0, false
}
func (q *Queue) Remove(uri source.URI) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if el, ok := q.pending[uri]; ok {
		q.lanes[el.job.Priority].Remove(el)
		delete(q.pending, uri)
		q.pool.Release(el)
	}
}
func (q *Queue) Len() int { q.mu.Lock(); defer q.mu.Unlock(); return len(q.pending) }
