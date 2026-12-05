package workspace

import (
	"container/list"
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
	Queue struct {
		mu               sync.Mutex
		capacity, cursor int
		lanes            [3]list.List
		pending          map[source.URI]*list.Element
	}
)

var turns = [...]Priority{Current, Current, Current, Current, Current, Current, Current, Current, Related, Related, Related, Related, Background}

func NewQueue(capacity int) (*Queue, error) {
	if capacity <= 0 {
		return nil, fmt.Errorf("workspace: queue capacity must be positive")
	}
	return &Queue{capacity: capacity, pending: map[source.URI]*list.Element{}}, nil
}
func (q *Queue) Put(job Job) error {
	if job.URI == "" || job.Priority > Background {
		return fmt.Errorf("workspace: invalid job")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if element, exists := q.pending[job.URI]; exists {
		prev := element.Value.(Job)
		if job.Priority >= prev.Priority {
			return nil
		}
		q.lanes[prev.Priority].Remove(element)
	} else if len(q.pending) >= q.capacity {
		return ErrLimit
	}
	q.pending[job.URI] = q.lanes[job.Priority].PushBack(job)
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
	job := el.Value.(Job)
	q.lanes[p].Remove(el)
	delete(q.pending, job.URI)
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
		q.lanes[el.Value.(Job).Priority].Remove(el)
		delete(q.pending, uri)
	}
}
func (q *Queue) Len() int { q.mu.Lock(); defer q.mu.Unlock(); return len(q.pending) }
