package realtime

import (
	"context"
	"log/slog"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/cluster"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

// Join is called before serving connections. The caller owns the Redis node
// and closes it after Close has drained the socket and room goroutines.
func (s *Server) Join(node *cluster.Node, retention time.Duration) {
	s.node = node
	s.retention = retention
}

// Ready checks the actual registration, so an unreachable coordinator is
// visible before the local lease expires. Existing rooms keep their sockets.
func (s *Server) Ready(ctx context.Context) bool {
	select {
	case <-s.done:
		return false
	default:
	}
	if s.node == nil {
		return true
	}
	if !s.node.Healthy() {
		return false
	}
	_, err := s.node.Address(ctx, s.node.ID)
	return err == nil
}

// A gateway checks only its live waiting connections. There is one unpaired
// waiter across the deployment. No active game needs a Redis polling loop.
func (c *client) watch() {
	tick := time.NewTicker(80 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-tick.C:
			c.input.Lock()
			if c.watching && c.ctx.Err() == nil {
				c.arrive("poll", payload{})
			}
			stop := !c.watching
			if stop {
				c.watchRunning = false
			}
			c.input.Unlock()
			if stop {
				return
			}
		}
	}
}

func (c *client) queueError(code, msg string) {
	c.emit("queue:error", object{"code": code, "message": msg})
}

func (c *client) unavailable() {
	c.queueError("unavailable", "Matchmaking is temporarily unavailable. Please try again.")
}

// Called under the connection's input lock. Never hold a server or room
// lock across a directory lookup, a retry or a peer dial.
func (c *client) arrive(op string, p payload) {
	s := c.server
	t := cluster.Ticket{ID: c.player, Socket: c.id, Stale: c.superseded.Load()}
	if pin := p.Location.pin(); pin != nil && pin.Valid() {
		loc := game.Location{Pin: *pin, Country: p.Location.Country, Region: p.Location.Region}.Rough()
		t.Location = &loc
	}
	var delay time.Duration
	if s.ai.Jobs != nil && op == "queue:join" {
		delay = s.queue.delay()
	}
	switch op {
	case "queue:join":
		op = "join"
	case "session:resume":
		op = "resume"
	case "queue:test_ai":
		op = "ai"
		if s.ai.Jobs == nil {
			op = "disabled"
		}
	}
	if p.SessionID != "" && !gameIDPattern.MatchString(p.SessionID) {
		c.resumeFailed("not_found")
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, 2500*time.Millisecond)
	defer cancel()
	var d cluster.Decision
	for {
		var err error
		d, err = s.node.Decide(ctx, op, t, randomID(), p.SessionID, delay, reconnectGrace)
		if err != nil || d.Action == "unavailable" {
			if c.ctx.Err() != nil {
				return
			}
			// Disconnect to allow the browser to recover a possibly committed
			// reservation. Never fall back to an independent local queue.
			c.cancel()
			return
		}
		if d.Action != "pending" {
			break
		}
		select {
		case <-ctx.Done():
			c.cancel()
			return
		case <-time.After(30 * time.Millisecond):
		}
	}
	switch d.Action {
	case "expired":
		c.watching = false
		c.unavailable()
		return
	case "not_found", "newer_state":
		c.resumeFailed(d.Action)
		return
	case "location_required":
		c.queueError("location_required", "A valid rough IP location is required for matchmaking.")
		return
	case "ai_unavailable":
		c.queueError("ai_unavailable", "AI opponents are not configured.")
		return
	case "superseded":
		c.watching = false
		c.superseded.Store(true)
		if op == "resume" {
			c.resumeFailed("superseded")
		} else {
			c.emit("queue:superseded", object{})
		}
		return
	case "left":
		c.watching = false
		return
	}
	c.superseded.Store(false)
	if op != "poll" {
		c.unlink()
		if r := c.current.Load(); r != nil && r.session.ID() != d.Ticket.Game {
			r.detach(c)
		}
	}
	c.watching = d.Action == "waiting"
	switch d.Action {
	case "waiting":
		if op != "poll" {
			c.status("searching", 1, time.UnixMilli(d.Ticket.Since))
		}
		if !c.watchRunning {
			c.watchRunning = true
			s.wg.Go(c.watch)
		}
	case "create":
		if op == "join" {
			c.status("searching", 1, time.UnixMilli(d.Ticket.Since))
		}
		s.createOwned(c, d, p.ModelFamily)
	case "resume", "attach":
		initial := d.Action == "attach"
		if d.Ticket.Owner == s.node.ID {
			s.attachHere(c, d.Ticket.Game, initial)
		} else if err := c.connectOwner(ctx, d.Ticket, initial); err != nil {
			// A lost route must never create a new game on the ingress node.
			c.cancel()
		}
	default:
		c.unavailable()
	}
}

func (s *Server) attachHere(c *client, id string, initial bool) {
	s.mu.Lock()
	r := s.rooms[id]
	s.mu.Unlock()
	if r == nil {
		c.resumeFailed("not_found")
		return
	}
	r.attach(c, initial)
}

func ticketEntry(t cluster.Ticket, c *client) *entry {
	return &entry{player: t.ID, client: c, socketID: t.Socket, since: time.UnixMilli(t.Since), location: *t.Location}
}

func (s *Server) createOwned(c *client, d cluster.Decision, requested game.ModelFamily) {
	first := ticketEntry(d.Ticket, c)
	var second *entry
	var model game.ModelFamily
	if d.Other != nil {
		second, first = first, ticketEntry(*d.Other, nil)
	} else {
		if s.ai.Jobs == nil {
			_ = s.node.Release(d.Ticket.Game, true, c.player)
			c.unavailable()
			return
		}
		model = chooseModel(requested)
	}
	s.mu.Lock()
	select {
	case <-s.done:
		s.mu.Unlock()
		return
	default:
	}
	r := s.openGameLocked(d.Ticket.Game, first, second, model)
	s.mu.Unlock()
	if r == nil {
		// Invalidate the unpublished reservation for both players.
		_ = s.node.Release(d.Ticket.Game, true, c.player, first.player)
		return
	}
	// The room is not discoverable through Redis until its local owner exists.
	// Publish independently of the joining socket, which may already be gone.
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if err := s.node.Publish(ctx, r.session.ID(), s.retention); err != nil {
		r.session.Close()
		r.mu.Unlock()
		go s.pump(r)
		c.unavailable()
		return
	}
	s.start(r)
}

func (s *Server) releaseGame(r *room, remove bool) {
	ids := make([]game.PlayerID, 0, len(r.players))
	for id := range r.players {
		ids = append(ids, id)
	}
	s.releaseRoute(r.session.ID(), remove, ids)
}

func (s *Server) releaseRoute(id string, remove bool, ids []game.PlayerID) {
	if s.node.Release(id, remove, ids...) == nil {
		return
	}
	// Retry separately from result delivery. Each delete checks the original
	// game ID, so even a late retry cannot interrupt the next round.
	s.wg.Go(func() {
		for delay := 250 * time.Millisecond; delay <= 4*time.Second; delay *= 2 {
			select {
			case <-s.done:
				return
			case <-time.After(delay):
			}
			if !s.node.Healthy() || s.node.Release(id, remove, ids...) == nil {
				return
			}
		}
		slog.Warn("unable to release cluster route, awaiting expiration")
	})
}
