package realtime

import (
	"context"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

func chooseModel(request game.ModelFamily) game.ModelFamily {
	models := []game.ModelFamily{game.ChatGPT, game.Gemini, game.Claude, game.Grok}
	if slices.Contains(models, request) {
		return request
	}
	return models[rand.IntN(len(models))]
}

// AIJob passes the selected family and anonymous conversation to a worker.
// No player IDs, coordinates, client message IDs or human guesses are included.
type AIJob struct {
	Context  context.Context
	Model    game.ModelFamily
	Kind     game.EventKind
	Turn     int
	Deadline time.Time
	CanLock  bool
	Messages []Line

	match *session.Session
}

type Line struct {
	Author game.Identity
	Text   string
}

// Submit routes only an AI decision to the original game and turn. The
// engine also verifies that the decision is still pending at execution.
func (j AIJob) Submit(cmd game.Command) error {
	switch v := cmd.(type) {
	case game.AIReply:
		if j.Kind != game.TurnStarted || v.Turn != j.Turn {
			return game.ErrStaleAI
		}
	case game.AILock:
		if j.Kind != game.TurnStarted || v.Turn != j.Turn {
			return game.ErrStaleAI
		}
	case game.AIReplyFailed:
		if j.Kind != game.TurnStarted || v.Turn != j.Turn {
			return game.ErrStaleAI
		}
	case game.AIGuess:
		if j.Kind != game.AIGuessRequested {
			return game.ErrStaleAI
		}
	default:
		return game.ErrStaleAI
	}
	return j.match.Apply(j.Context, cmd)
}

// Never block the room pump on provider capacity. Treat a saturated worker
// queue as an unavailable reply or guess, following the engine failure rules.
func (s *Server) dispatchAI(r *room, work *session.AIWork) {
	if work.Context.Err() != nil {
		return
	}
	var human game.PlayerID
	for id := range r.players {
		human = id
	}
	v, err := r.session.View(work.Context, human)
	if err == nil && work.Context.Err() == nil {
		j := AIJob{Context: work.Context, Model: r.model, Kind: work.Kind, Turn: work.Turn,
			Deadline: work.Deadline, CanLock: v.CanLock, match: r.session, Messages: make([]Line, len(v.Messages))}
		for i, m := range v.Messages {
			author := game.Human
			if m.Author == game.Partner {
				author = game.AI
			}
			j.Messages[i] = Line{Author: author, Text: m.Text}
		}
		select {
		case s.ai <- j:
			return
		case <-work.Context.Done():
			return
		default:
		}
	}
	var failure game.Command = game.AIReplyFailed{Turn: work.Turn}
	if work.Kind == game.AIGuessRequested {
		failure = game.AIGuess{Failed: true}
	}
	_ = r.session.Apply(work.Context, failure)
}
