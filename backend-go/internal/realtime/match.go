package realtime

import (
	"math/rand/v2"
	"regexp"
	"sync"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/geo"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

var playerPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{8,80}$")

func (c *client) status(status string, count int, since time.Time) {
	c.emit("queue:status", object{"status": status, "connectedProfiles": count,
		"requiredProfiles": 2, "queuedAt": since.UnixMilli(), "serverNow": time.Now().UnixMilli()})
}

func (s *Server) leave(c *client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.queue.waiting; e != nil && e.client == c {
		s.queue.remove(e)
	}
}

func (c *client) resumeFailed(reason string) {
	c.emit("session:resume_failed", object{"reason": reason})
}

// The current match takes precedence over every queue request, including
// an explicit AI request or an older retained game ID.
func (s *Server) enter(c *client, p payload, op string) {
	resume := op == "session:resume"
	if c.player != "" && !resume {
		// Queue commands cannot switch the connection to another identity.
		p.PlayerID = c.player
	}
	if !playerPattern.MatchString(string(p.PlayerID)) || (c.player != "" && c.player != p.PlayerID) {
		if resume {
			c.resumeFailed("not_found")
		} else {
			c.emit("queue:error", object{"code": "invalid_player", "message": "Invalid player ID."})
		}
		return
	}
	if c.player == "" {
		c.player = p.PlayerID
	}
	if s.node != nil {
		c.arrive(op, p)
		return
	}

	s.mu.Lock()
	select {
	case <-s.done:
		s.mu.Unlock()
		return
	default:
	}
	now := time.Now()
	s.queue.prune(now)
	active, playing := s.sessions.Active(c.player)
	queued := s.queue.get(c.player)
	if c.superseded.Load() && (playing || queued != nil || resume) {
		s.mu.Unlock()
		if resume {
			c.resumeFailed("superseded")
		} else {
			c.emit("queue:superseded", object{})
		}
		return
	}
	if playing || resume || p.SessionID != "" {
		id := p.SessionID
		if playing {
			id = active.ID()
		}
		r := s.rooms[id]
		s.mu.Unlock()
		if !playing && queued != nil {
			c.resumeFailed("newer_state")
			return
		}
		if r == nil {
			c.resumeFailed("not_found")
			return
		}
		r.resume(c)
		return
	}
	c.superseded.Store(false)
	c.current.Store(nil)
	r := s.joinLocked(c, p, queued, op == "queue:test_ai", now)
	s.mu.Unlock()
	if r != nil {
		s.start(r)
	}
}

// joinLocked serializes replacement, pairing and fallback admission. A
// rejoin keeps the original queue timestamp, location and fallback deadline.
func (s *Server) joinLocked(c *client, p payload, e *entry, wantAI bool, now time.Time) *room {
	q := &s.queue
	if wantAI && s.ai.Jobs == nil {
		if e != nil && e.client == c {
			q.remove(e)
		}
		c.emit("queue:error", object{"code": "ai_unavailable", "message": "AI matches are unavailable."})
		return nil
	}
	if e == nil || wantAI {
		pin := p.Location.pin()
		if pin == nil || !pin.Valid() {
			if e != nil && e.client == c {
				q.remove(e)
			}
			c.emit("queue:error", object{"code": "location_required", "message": "A valid rough IP location is required for matchmaking."})
			return nil
		}
		loc := game.Location{Pin: *pin, Region: p.Location.Region, Country: p.Location.Country}
		if e == nil {
			e = &entry{player: c.player, since: now}
			if s.ai.Jobs != nil && !wantAI {
				e.fallbackAt = now.Add(q.delay())
			}
		}
		e.location = loc.Rough()
	}
	if e.client != nil && e.client != c {
		e.client.superseded.Store(true)
		e.client.emit("queue:superseded", object{})
	}
	q.remove(e)
	e.client = c
	if s.monitor {
		e.socketID = c.id
	}
	e.expires = time.Time{}
	if wantAI {
		return s.openLocked(e, nil, chooseModel(p.ModelFamily))
	}

	c.status("searching", 1, e.since)
	if q.waiting == nil {
		q.waiting = e
		if !e.fallbackAt.IsZero() {
			q.changed()
		}
		return nil
	}
	// A recovered entry gets a waiting human first, even when its original
	// AI deadline elapsed while it was disconnected.
	first := q.waiting
	r := s.openLocked(first, e, "")
	if r != nil {
		q.remove(first)
	}
	return r
}

// Register the session and both attachments atomically. The new room lock
// keeps a reconnect from overtaking creation while start sends the initial
// snapshots outside the server lock.
func (s *Server) openLocked(first, second *entry, model game.ModelFamily) *room {
	return s.openGameLocked(randomID(), first, second, model)
}

func (s *Server) openGameLocked(id string, first, second *entry, model game.ModelFamily) *room {
	players := [2]game.Player{
		{ID: first.player, Kind: game.Human, Location: &first.location},
		{ID: "ai", Kind: game.AI, Model: model},
	}
	requester := first
	if second != nil {
		players[1] = game.Player{ID: second.player, Kind: game.Human, Location: &second.location}
		requester = second
	}
	match, err := s.sessions.Create(game.Setup{ID: id, Players: players, First: players[rand.IntN(2)].ID, Rules: s.rules})
	if err != nil {
		requester.client.emit("queue:error", object{"code": "unavailable", "message": "Unable to open another round."})
		return nil
	}
	r := &room{session: match, players: make(map[game.PlayerID]*seat, 2), model: model}
	if s.monitor {
		r.admin = newLiveRoom(first, second, s.rules)
	}
	if second == nil {
		r.aiKey = randomID() // independent of the browser's session and player IDs
	}
	r.mu.Lock()
	for _, e := range []*entry{first, second} {
		if e == nil {
			continue
		}
		r.players[e.player] = &seat{client: e.client, since: e.since}
		if e.client != nil {
			e.client.current.Store(r)
		}
	}
	s.rooms[match.ID()] = r
	s.wg.Add(1)
	return r
}

func (s *Server) start(r *room) {
	for id, seat := range r.players {
		c := seat.client
		if c == nil {
			continue
		}
		c.status("found", 2, seat.since)
		v, err := r.session.View(c.ctx, id)
		if err == nil {
			if r.admin != nil {
				r.admin.ends = v.ChatEndsAt
			}
			c.emit("session:created", created(v.State))
		}
	}
	r.mu.Unlock()
	go s.pump(r)
}

func (s *Server) pump(r *room) {
	defer s.wg.Done()
	if s.node != nil {
		defer s.releaseGame(r, true)
	}
	defer func() {
		s.mu.Lock()
		delete(s.rooms, r.session.ID())
		s.mu.Unlock()
		r.mu.Lock()
		for _, seat := range r.players {
			if c := seat.client; c != nil && c.current.CompareAndSwap(r, nil) && c.peer {
				// Retention ended. Release the private hop while keeping
				// the browser connected to its original gateway.
				c.offer("1")
			}
		}
		r.mu.Unlock()
	}()
	for {
		select {
		case <-s.done:
			r.session.Close()
			return
		case u, ok := <-r.session.Updates():
			if !ok {
				return
			}
			if s.node != nil && (u.Phase == game.Completed || u.Phase == game.Aborted) {
				s.releaseGame(r, u.Phase == game.Aborted)
			}
			r.forward(u)
			if u.AI != nil {
				s.dispatchAI(r, u.AI, u.Events[len(u.Events)-1].At)
			}
		}
	}
}

// A seat outlives its current network connection. The revision is the most
// recent batch already represented by a reconnect snapshot.
type seat struct {
	attached bool
	pending  [2]*geo.Lookup
	since    time.Time
	client   *client
	revision uint64
}

type room struct {
	admin   *liveRoom
	model   game.ModelFamily
	aiKey   string
	mu      sync.Mutex
	session *session.Session
	players map[game.PlayerID]*seat
}
