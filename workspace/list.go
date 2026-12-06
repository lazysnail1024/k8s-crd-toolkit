package workspace

// listLink embeds intrusive doubly-linked pointers in a concrete node type.
type listLink[T any] struct {
	prev, next *T
}

type linkNode[T any] interface {
	*T
	link() *listLink[T]
}

// intrusiveList is a zero-boxing doubly-linked list over concrete node types.
type intrusiveList[T any, P linkNode[T]] struct {
	head, tail P
	n          int
}

func (l *intrusiveList[T, P]) Len() int { return l.n }
func (l *intrusiveList[T, P]) Front() P { return l.head }
func (l *intrusiveList[T, P]) Back() P  { return l.tail }

func (l *intrusiveList[T, P]) PushBack(e P) {
	el := e.link()
	el.prev, el.next = l.tail, nil
	if l.tail != nil {
		l.tail.link().next = e
	} else {
		l.head = e
	}
	l.tail = e
	l.n++
}

func (l *intrusiveList[T, P]) PushFront(e P) {
	el := e.link()
	el.prev, el.next = nil, l.head
	if l.head != nil {
		l.head.link().prev = e
	} else {
		l.tail = e
	}
	l.head = e
	l.n++
}

func (l *intrusiveList[T, P]) Remove(e P) {
	el := e.link()
	if el.prev != nil {
		P(el.prev).link().next = el.next
	} else {
		l.head = el.next
	}
	if el.next != nil {
		P(el.next).link().prev = el.prev
	} else {
		l.tail = el.prev
	}
	el.prev, el.next = nil, nil
	l.n--
}

func (l *intrusiveList[T, P]) MoveToFront(e P) {
	if l.head == e {
		return
	}
	l.Remove(e)
	l.PushFront(e)
}

// intrusivePool recycles concrete list nodes under the owning structure's lock.
type intrusivePool[T any, P linkNode[T]] struct {
	free P
}

func (p *intrusivePool[T, P]) Alloc() P {
	if e := p.free; e != nil {
		p.free = e.link().next
		var zero T
		*e = zero
		return e
	}
	return new(T)
}

func (p *intrusivePool[T, P]) Release(e P) {
	var zero T
	*e = zero
	e.link().next = p.free
	p.free = e
}
