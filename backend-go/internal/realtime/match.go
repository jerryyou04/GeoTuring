package realtime

import (
	"crypto/rand"
	"regexp"
	"sync"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

var playerPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{8,80}$")

type entry struct {
	client   *client
	location game.Location
	since    int64
}

func (e *entry) status(status string, count int) {
	e.client.emit("queue:status", object{
		"status": status, "connectedProfiles": count, "requiredProfiles": 2,
		"queuedAt": e.since, "serverNow": time.Now().UnixMilli(),
	})
}

func (s *Server) leave(c *client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting != nil && s.waiting.client == c {
		s.waiting = nil
	}
}

func (c *client) resumeFailed(reason string) {
	c.emit("session:resume_failed", object{"reason": reason})
}

// enter implements the minimal two-human rendezvous needed for live games.
// The same opaque player ID used by the existing browser is a resume credential.
// Never use an ID from a gameplay command to select the acting seat.
func (s *Server) enter(c *client, p payload, join bool) {
	if !playerPattern.MatchString(string(p.PlayerID)) || (c.player != "" && c.player != p.PlayerID) {
		if join {
			c.emit("queue:error", object{"code": "invalid_player", "message": "Invalid player ID."})
		} else {
			c.resumeFailed("not_found")
		}
		return
	}
	if c.player == "" {
		c.player = p.PlayerID
	}
	s.mu.Lock()
	select {
	case <-s.done:
		s.mu.Unlock()
		return
	default:
	}
	if s.waiting != nil && s.waiting.client.ctx.Err() != nil {
		s.waiting = nil
	}
	active, ok := s.sessions.Active(c.player)
	sameWaiting := s.waiting != nil && s.waiting.client.player == c.player
	if c.superseded.Load() && (ok || sameWaiting || !join) {
		s.mu.Unlock()
		if join {
			c.emit("queue:superseded", object{})
		} else {
			c.resumeFailed("superseded")
		}
		return
	}
	if ok || !join || p.SessionID != "" {
		id := p.SessionID
		if ok {
			id = active.ID()
		}
		r := s.rooms[id]
		s.mu.Unlock()
		if !ok && sameWaiting {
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
	if sameWaiting {
		prev := s.waiting.client
		if prev != c {
			prev.superseded.Store(true)
			prev.emit("queue:superseded", object{})
			s.waiting.client = c
		}
		s.waiting.status("searching", 1)
		s.mu.Unlock()
		return
	}
	pin := p.Location.pin()
	if pin == nil || !pin.Valid() {
		s.mu.Unlock()
		c.emit("queue:error", object{"code": "location_required", "message": "A valid rough IP location is required for human matchmaking."})
		return
	}
	location := game.Location{Pin: *pin, Region: p.Location.Region, Country: p.Location.Country}
	e := &entry{client: c, since: time.Now().UnixMilli(), location: location.Rough()}
	e.status("searching", 1)
	if s.waiting == nil {
		s.waiting = e
		s.mu.Unlock()
		return
	}
	other := s.waiting
	players := [2]game.Player{
		{ID: other.client.player, Kind: game.Human, Location: &other.location},
		{ID: c.player, Kind: game.Human, Location: &e.location},
	}
	var coin [1]byte
	rand.Read(coin[:])
	setup := game.Setup{ID: randomID(), Players: players, First: players[coin[0]&1].ID, Rules: s.rules}
	match, err := s.sessions.Create(setup)
	if err != nil {
		s.mu.Unlock()
		c.emit("queue:error", object{"code": "unavailable", "message": "Unable to open another round."})
		return
	}
	s.waiting = nil
	r := &room{session: match, players: map[game.PlayerID]*seat{players[0].ID: {client: other.client}, players[1].ID: {client: c}}}
	// Lock this fresh room before publication so creation precedes updates
	// and a concurrent resume cannot overtake the initial attachment.
	r.mu.Lock()
	s.rooms[match.ID()] = r
	s.wg.Add(1)
	s.mu.Unlock()
	for _, entry := range []*entry{other, e} {
		client := entry.client
		client.current.Store(r)
		entry.status("found", 2)
		v, err := match.View(client.ctx, client.player)
		if err == nil {
			client.emit("session:created", created(v.State))
		}
	}
	r.mu.Unlock()
	go s.pump(r)
}

func (s *Server) pump(r *room) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.rooms, r.session.ID())
		s.mu.Unlock()
		r.mu.Lock()
		for _, seat := range r.players {
			if seat.client != nil {
				seat.client.current.CompareAndSwap(r, nil)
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
			r.forward(u)
		}
	}
}

// A seat outlives its current network connection. The revision is the most
// recent batch already represented by a reconnect snapshot.
type seat struct {
	client   *client
	revision uint64
}

type room struct {
	mu      sync.Mutex
	session *session.Session
	players map[game.PlayerID]*seat
}
