package session

import (
	"context"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

// Update is one ordered batch for the internal consumer. Events and AI
// contain private metadata and must never be forwarded directly to clients.
type Update struct {
	Revision   uint64
	Events     []game.Event
	Phase      game.Phase
	Deliveries []Delivery
	AI         *AIWork
}

// AIWork appears only when new work is needed. The owner cancels Context
// when the task ends, the round changes phase or the session shuts down.
type AIWork struct {
	game.AITask
	Context context.Context
}

// Delivery captures a single recipient's view at event time. A later turn
// cannot change a queued update. Only reconnects need a full transcript.
type Delivery struct {
	Player  game.PlayerID
	State   game.State
	Message *game.Message
	Result  *game.Result
}

func deliveryFor(g *game.Game, id game.PlayerID, events []game.Event) (Delivery, bool) {
	d := Delivery{Player: id}
	send := false
	for _, event := range events {
		switch event.Kind {
		case game.ChatStarted, game.TurnStarted, game.ChatLocked, game.GameAborted:
			send = true
		case game.MessageAccepted, game.MessageRetried:
			if event.Kind == game.MessageRetried && event.Player != id {
				continue
			}
			msg, _ := g.MessageFor(id, event.Sequence)
			d.Message = &msg
			send = true
		case game.ResultAvailable, game.OpponentGuessAvailable:
			if event.Player != id {
				continue
			}
			d.Result, _ = g.ResultFor(id)
			send = true
		}
	}
	if send {
		d.State, _ = g.StateFor(id)
	}
	return d, send
}
