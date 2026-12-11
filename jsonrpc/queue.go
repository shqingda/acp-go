package jsonrpc

import "sync"

// queue is an unbounded FIFO of inbound messages.
//
// The read loop pushes and never blocks, so it can always deliver responses,
// even while a slow handler holds up the dispatcher. A bounded channel would
// apply backpressure instead, but then a notification handler that makes a
// Call would deadlock: the response it waits for sits behind it in a full
// channel. The cost of the unbounded queue is memory when handlers fall far
// behind the peer.
type queue struct {
	mu     sync.Mutex
	cond   sync.Cond
	items  []*inbound
	closed bool
}

func newQueue() *queue {
	q := &queue{}
	q.cond.L = &q.mu
	return q
}

func (q *queue) push(m *inbound) {
	q.mu.Lock()
	q.items = append(q.items, m)
	q.mu.Unlock()
	q.cond.Signal()
}

// close stops the queue. pop still returns the items already queued.
func (q *queue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.cond.Broadcast()
}

// pop blocks until an item is available, and returns false once the queue is
// closed and empty.
func (q *queue) pop() (*inbound, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.items) == 0 && !q.closed {
		q.cond.Wait()
	}
	if len(q.items) == 0 {
		return nil, false
	}
	m := q.items[0]
	q.items[0] = nil // let the GC reclaim it
	q.items = q.items[1:]
	return m, true
}
