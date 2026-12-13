package realtime

import (
	"slices"
	"strconv"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

// AIProgress is private to the monitor. Worker errors use a fixed description
// so configuration, prompts and provider bodies cannot enter a snapshot.
type AIProgress struct {
	State, Source, Model, Text string
	Delay, Target              time.Duration
}

func (j AIJob) Report(p AIProgress) {
	if j.progress != nil {
		j.progress(p)
	}
}

type liveSeat struct {
	socket, label string
	location      game.Location
	submitted     bool
}

// Allocated only when the admin endpoints are configured. All fields are
// protected by room.mu. Transcript records are immutable after append.
type liveRoom struct {
	created, ends, updated time.Time
	people                 map[game.PlayerID]*liveSeat
	order                  []game.PlayerID
	messages               []object
	ai                     AIProgress
}

func newLiveRoom(first, second *entry, rules game.Rules) *liveRoom {
	now := time.Now()
	a := &liveRoom{created: now, ends: now.Add(rules.Countdown + rules.ChatDuration), updated: now,
		people: make(map[game.PlayerID]*liveSeat, 2), ai: AIProgress{State: "idle"}}
	for i, e := range []*entry{first, second} {
		if e == nil {
			continue
		}
		label := "Player"
		if second != nil {
			label += " " + strconv.Itoa(i+1)
		}
		a.order = append(a.order, e.player)
		a.people[e.player] = &liveSeat{socket: e.socketID, label: label, location: e.location}
	}
	return a
}

func (a *liveRoom) update(u session.Update) {
	for _, e := range u.Events {
		switch e.Kind {
		case game.ResultAvailable:
			if p := a.people[e.Player]; p != nil {
				p.submitted = true
			}
		case game.ChatLocked:
			if a.ai.State == "generating" || a.ai.State == "typing" {
				a.ai = AIProgress{State: "idle"}
				a.updated = e.At
			}
		case game.GameAborted:
			if e.Reason == game.AIUnavailable {
				a.ai.State = "failed"
				a.updated = e.At
			}
		case game.MessageAccepted:
			if len(u.Deliveries) == 0 || u.Deliveries[0].Message == nil {
				continue
			}
			m := u.Deliveries[0].Message
			msg := object{"id": m.ID, "sentAt": m.SentAt.UnixMilli(), "text": m.Text, "ai": nil}
			if p := a.people[e.Player]; p != nil {
				msg["author"], msg["authorLabel"] = p.socket, p.label
			} else {
				msg["author"], msg["authorLabel"] = "partner", "AI"
				a.ai.State, a.ai.Text, a.updated = "sent", m.Text, e.At
				msg["ai"] = object{"source": a.ai.Source, "failed": false, "error": nil, "model": a.ai.Model,
					"typingDelayMs": a.ai.Delay.Milliseconds(), "targetTypingMs": a.ai.Target.Milliseconds()}
			}
			a.messages = append(a.messages, msg)
		}
	}
}

func (a *liveRoom) status() object {
	p := a.ai
	out := object{"state": p.State, "responseText": nil, "source": nil, "failed": p.State == "failed", "error": nil,
		"model": nil, "delayMs": nil, "updatedAt": a.updated.UnixMilli()}
	if p.Text != "" {
		out["responseText"] = p.Text
	}
	if p.Model != "" {
		out["model"] = p.Model
	}
	if p.Source != "" {
		out["source"] = p.Source
	}
	if p.State == "failed" {
		out["error"] = "AI reply unavailable"
	}
	if p.State == "typing" || p.State == "sent" {
		out["delayMs"] = p.Delay.Milliseconds()
	}
	return out
}

func adminLocation(l game.Location) object {
	return object{"lat": l.Lat, "lng": l.Lng, "region": l.Region, "country": l.Country, "source": "ip"}
}

func (r *room) snapshot() object {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.admin
	participants := make([]object, 0, 2)
	for _, id := range a.order {
		p := a.people[id]
		c := r.players[id].client
		participants = append(participants, object{"label": p.label, "type": "Human", "socketId": p.socket,
			"location": adminLocation(p.location), "submitted": p.submitted,
			"disconnected": c == nil || c.ctx.Err() != nil || c.current.Load() != r})
	}
	room := object{"id": r.session.ID(), "mode": "human", "createdAt": a.created.UnixMilli(), "chatEndsAt": a.ends.UnixMilli(),
		"aiResponseStatus": nil, "messages": append([]object{}, a.messages...)}
	if r.model != "" {
		room["mode"] = "ai"
		room["aiResponseStatus"] = a.status()
		participants = append(participants, object{"label": "AI", "type": "AI", "socketId": nil, "modelFamily": r.model, "submitted": false, "disconnected": false})
	}
	room["participants"] = participants
	return room
}

type roomSnapshot struct {
	GeneratedAt int64    `json:"generatedAt"`
	Waiting     []object `json:"waiting"`
	Rooms       []object `json:"rooms"`
	Instances   int      `json:"instances,omitempty"`
}

// AdminSnapshot takes a short registry snapshot before accessing any room.
// No room lock, JSON encoding or game-owner call runs under the registry lock.
func (s *Server) AdminSnapshot() roomSnapshot {
	s.mu.Lock()
	rooms := make([]*room, 0, len(s.rooms))
	for _, r := range s.rooms {
		if r.admin != nil {
			rooms = append(rooms, r)
		}
	}
	waiting := make([]entry, 0, len(s.queue.held)+1)
	if s.monitor {
		if e := s.queue.waiting; e != nil {
			waiting = append(waiting, *e)
		}
		for el := s.queue.expiry.Front(); el != nil; el = el.Next() {
			waiting = append(waiting, *el.Value.(*entry))
		}
	}
	s.mu.Unlock()
	slices.SortFunc(rooms, func(a, b *room) int { return a.admin.created.Compare(b.admin.created) })
	slices.SortFunc(waiting, func(a, b entry) int { return a.since.Compare(b.since) })
	queue := make([]object, 0, len(waiting))
	for _, e := range waiting {
		queue = append(queue, object{"socketId": e.socketID, "connected": e.client != nil && e.client.ctx.Err() == nil,
			"queuedAt": e.since.UnixMilli(), "location": adminLocation(e.location)})
	}
	live := make([]object, 0, len(rooms))
	for _, r := range rooms {
		live = append(live, r.snapshot())
	}
	return roomSnapshot{GeneratedAt: time.Now().UnixMilli(), Waiting: queue, Rooms: live}
}
