package realtime

import (
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

func (r *room) detach(c *client) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if seat := r.players[c.player]; seat != nil && seat.client == c {
		seat.client = nil
	}
	c.current.CompareAndSwap(r, nil)
}

func (r *room) resume(c *client) {
	r.mu.Lock()
	defer r.mu.Unlock()
	seat := r.players[c.player]
	if seat == nil {
		c.resumeFailed("not_found")
		return
	}
	if c.superseded.Load() {
		c.resumeFailed("superseded")
		return
	}
	v, rev, err := r.session.Snapshot(c.ctx, c.player)
	if err != nil {
		c.resumeFailed("not_found")
		return
	}
	if old := seat.client; old != nil && old != c && old.current.CompareAndSwap(r, nil) {
		old.superseded.Store(true)
		old.emit("session:superseded", object{"sessionId": r.session.ID()})
	}
	seat.client = c
	seat.revision = rev
	c.current.Store(r)
	c.emit("session:resumed", resumed(v))
	if v.Phase == game.Guessing || v.Phase == game.Completed {
		c.emit("round:locked", locked(v.State, "The chat is locked. Make your final read."))
	} else {
		c.emit("turn:update", turn(v.State))
	}
	if v.Result != nil {
		c.emit("session:result", result(v.State, v.Result))
	}
}

// A seat transfer, a command and delivery of the corresponding updates are
// serialized within this room. Socket writes never block this lock.
func (r *room) command(c *client, name, ackID string, p payload) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if seat := r.players[c.player]; seat == nil || seat.client != c || c.current.Load() != r {
		c.reject(name, ackID, p, "session_unavailable", "This chat is no longer active.")
		return
	}
	var err error
	switch name {
	case "chat:message":
		if p.ClientMessageID == "" {
			p.ClientMessageID = randomID()
		}
		var msg game.Message
		msg, err = r.session.SendMessage(c.ctx, game.SendMessage{Player: c.player, Text: p.Text, ClientID: p.ClientMessageID})
		if err == nil {
			c.ack(ackID, object{"ok": true, "sessionId": p.SessionID, "requestId": p.RequestID, "message": message(msg)})
			return
		}
	case "round:lock":
		err = r.session.Apply(c.ctx, game.LockChat{Player: c.player})
	case "guess:submit":
		guess := game.Guess{Identity: p.IdentityGuess, Pin: p.LocationGuess.pin(), Model: p.ModelFamilyGuess}
		err = r.session.Apply(c.ctx, game.SubmitGuess{Player: c.player, Guess: guess})
	}
	switch err {
	case nil, game.ErrAlreadySubmitted:
		return
	case game.ErrNotReady:
		v, e := r.session.View(c.ctx, c.player)
		if e == nil {
			c.emit("guess:error", object{"sessionId": p.SessionID, "code": "not_ready", "message": "More messages are required before guessing.", "required": v.Required, "counts": counts(v.State)})
		}
	case game.ErrNotYourTurn:
		c.reject(name, ackID, p, "not_your_turn", "Wait for your turn before sending a message.")
	case game.ErrInvalidMessage:
		c.reject(name, ackID, p, "invalid_message", "Enter a message before sending.")
	case session.ErrBusy:
		c.reject(name, ackID, p, "busy", "Please try again.")
	case game.ErrWrongPhase:
		if name == "chat:message" {
			c.reject(name, ackID, p, "session_unavailable", "This chat is no longer active.")
			return
		}
		// Late guesses and simultaneous locks must not undo the reveal or make
		// the browser leave its already open guessing window.
		if v, e := r.session.View(c.ctx, c.player); e == nil && (v.Phase == game.Chatting || v.Phase == game.Created) {
			c.reject(name, ackID, p, "not_ready", "Lock the round before submitting a final guess.")
		}
	default:
		c.reject(name, ackID, p, "session_unavailable", "This chat is no longer active.")
	}
}

func (r *room) forward(u session.Update) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range u.Deliveries {
		seat := r.players[d.Player]
		if seat == nil || seat.client == nil || u.Revision <= seat.revision {
			continue
		}
		c := seat.client
		if c.current.Load() != r {
			continue
		}
		seat.revision = u.Revision
		for _, event := range u.Events {
			switch event.Kind {
			case game.MessageAccepted:
				if d.Message != nil && d.Message.Author == game.Partner {
					c.emit("partner:message", object{"sessionId": d.State.GameID, "message": message(*d.Message)})
				}
				// A fast human reply to a planned AI lock pauses the turn
				// without starting another provider request.
				if u.Phase == game.Chatting && d.State.Turn.Owner == game.Paused {
					c.emit("turn:update", turn(d.State))
				}
			case game.TurnStarted:
				if u.Phase == game.Chatting {
					c.emit("turn:update", turn(d.State))
				}
			case game.ChatLocked:
				c.emit("round:locked", locked(d.State, lockText(event, d.Player)))
			case game.GameAborted:
				c.emit("session:ended", object{"sessionId": d.State.GameID, "serverNow": time.Now().UnixMilli(), "message": abortText(event.Reason)})
			case game.ResultAvailable:
				if event.Player == d.Player {
					c.emit("session:result", result(d.State, d.Result))
				}
			case game.OpponentGuessAvailable:
				if event.Player == d.Player {
					c.emit("opponent:guess", opponent(d.State.GameID, d.Result))
				}
			}
		}
	}
}
