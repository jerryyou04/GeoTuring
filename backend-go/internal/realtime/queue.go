package realtime

import (
	"container/list"
	"math/rand/v2"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

// Match the windows in backend/config.js. Pick once, including both endpoints.
const (
	reconnectGrace = 5 * time.Second
	minWait        = 2 * time.Second
	maxWait        = 40 * time.Second
)

func fallbackDelay() time.Duration {
	return minWait + time.Duration(rand.IntN(int((maxWait-minWait)/time.Millisecond)+1))*time.Millisecond
}

// All queue mutations happen under Server.mu. There is at most one live
// waiter because two distinct connected humans are paired immediately.
// Disconnected players have the same grace period, so a FIFO tracks expiry
// in order. The index supports direct recovery without scanning that FIFO.
type matchQueue struct {
	waiting *entry
	held    map[game.PlayerID]*list.Element
	expiry  list.List
	limit   int
	wake    chan struct{}
	delay   func() time.Duration
}

type entry struct {
	client     *client
	socketID   string
	player     game.PlayerID
	location   game.Location
	since      time.Time
	fallbackAt time.Time
	expires    time.Time
}

func newMatchQueue(limit int) matchQueue {
	return matchQueue{
		held: make(map[game.PlayerID]*list.Element), limit: limit,
		wake: make(chan struct{}, 1), delay: fallbackDelay,
	}
}

func (q *matchQueue) clear() {
	q.waiting = nil
	clear(q.held)
	q.expiry.Init()
}

// Coalesce multiple changes. The scheduler always recomputes the earliest
// deadline under the lock, including after a stale timer fires.
func (q *matchQueue) changed() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *matchQueue) disconnect(c *client, now time.Time) {
	e := q.waiting
	if e == nil || e.client != c {
		return
	}
	q.waiting = nil
	// Never pin a connection, its buffers or a previous game during grace.
	e.client = nil
	e.expires = now.Add(reconnectGrace)
	if len(q.held) >= q.limit {
		q.drop(q.expiry.Front())
	}
	q.held[e.player] = q.expiry.PushBack(e)
	q.changed()
}

func (q *matchQueue) drop(el *list.Element) {
	q.expiry.Remove(el)
	delete(q.held, el.Value.(*entry).player)
}

func (q *matchQueue) prune(now time.Time) {
	// Transport cancellation can precede the client's cleanup goroutine.
	if e := q.waiting; e != nil && e.client.ctx.Err() != nil {
		q.disconnect(e.client, now)
	}
	for el := q.expiry.Front(); el != nil; el = q.expiry.Front() {
		if el.Value.(*entry).expires.After(now) {
			break
		}
		q.drop(el)
	}
}

func (q *matchQueue) get(id game.PlayerID) *entry {
	if q.waiting != nil && q.waiting.player == id {
		return q.waiting
	}
	if el := q.held[id]; el != nil {
		return el.Value.(*entry)
	}
	return nil
}

func (q *matchQueue) remove(e *entry) {
	if e == q.waiting {
		q.waiting = nil
		if e.fallbackAt.IsZero() {
			return
		}
	} else if el := q.held[e.player]; el != nil && el.Value == e {
		q.drop(el)
	} else {
		return
	}
	q.changed()
}

func (q *matchQueue) next() time.Time {
	var next time.Time
	if q.waiting != nil {
		next = q.waiting.fallbackAt
	}
	if el := q.expiry.Front(); el != nil {
		if expiry := el.Value.(*entry).expires; next.IsZero() || expiry.Before(next) {
			next = expiry
		}
	}
	return next
}

func (s *Server) runQueue() {
	defer s.wg.Done()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	timer.Stop()
	var tick <-chan time.Time
	for {
		select {
		case <-s.done:
			return
		case <-s.queue.wake:
		case <-tick:
		}

		s.mu.Lock()
		now := time.Now()
		q := &s.queue
		q.prune(now)
		var r *room
		if e := q.waiting; e != nil && !e.fallbackAt.IsZero() && !e.fallbackAt.After(now) {
			q.waiting = nil
			r = s.openLocked(e, nil, chooseModel(""))
		}
		next := q.next()
		s.mu.Unlock()

		if next.IsZero() {
			timer.Stop()
			tick = nil
		} else {
			timer.Reset(time.Until(next))
			tick = timer.C
		}
		if r != nil {
			s.start(r)
		}
	}
}
