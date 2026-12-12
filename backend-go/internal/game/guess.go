package game

import "regexp"

type AnswerStatus string

const (
	Pending     AnswerStatus = "pending"
	Answered    AnswerStatus = "answered"
	Missed      AnswerStatus = "missed"
	Unavailable AnswerStatus = "unavailable"
	Disabled    AnswerStatus = "disabled"
)

type answer struct {
	status      AnswerStatus
	guess       Guess
	explanation string
}

type SubmitGuess struct {
	Player PlayerID
	Guess  Guess
}

func (c SubmitGuess) apply(g *Game, events []Event) ([]Event, error) {
	i, err := g.human(c.Player)
	if err != nil {
		return events, err
	}
	if g.phase != Guessing {
		return events, ErrWrongPhase
	}
	if g.seats[i].answer.status != Pending {
		return events, ErrAlreadySubmitted
	}
	guess := c.Guess.normalized()
	status := Answered
	// As in the Node server, even a submission without a recognized verdict
	// settles this player's slot. It cannot be retried for a different score.
	if guess.Identity == "" {
		status = Missed
	}
	return g.settle(i, answer{status: status, guess: guess}, events), nil
}

// AIGuess is the normalized provider outcome. Missing or unusable verdicts
// settle as unavailable and never erase the human's result.
type AIGuess struct {
	Guess       Guess
	Explanation string
	Failed      bool
}

var selfReference = regexp.MustCompile(`(?i)\b(the|this|my) prompt\b|\bprompt'?s\b|\bmy (instructions?|guidelines?|rules)\b|\bthese instructions?\b|\b(i was|i am|i'm|im|being|been) (told|instructed)\b|\bas (instructed|told)\b|\binstructed (to|human|me|imitation)\b`)

func (c AIGuess) apply(g *Game, events []Event) ([]Event, error) {
	if g.phase != Guessing || g.ai < 0 || g.seats[g.ai].answer.status != Pending {
		return events, ErrStaleAI
	}
	guess := c.Guess.normalized()
	if c.Failed || guess.Identity == "" {
		return g.settle(g.ai, answer{status: Unavailable}, events), nil
	}
	reason := cleanText(c.Explanation, 240)
	if selfReference.MatchString(reason) {
		reason = ""
	}
	return g.settle(g.ai, answer{status: Answered, guess: guess, explanation: reason}, events), nil
}

func (g *Game) settle(i int, a answer, events []Event) []Event {
	g.seats[i].answer = a
	if i != g.ai {
		events = append(events, Event{Kind: ResultAvailable, At: g.now, Player: g.seats[i].player.ID})
	}
	other := &g.seats[1-i]
	if other.answer.status == Pending {
		return events
	}
	if 1-i != g.ai {
		events = append(events, Event{Kind: OpponentGuessAvailable, At: g.now, Player: other.player.ID})
	}
	g.phase = Completed
	return append(events, Event{Kind: GameCompleted, At: g.now})
}

func (g *Game) expireGuesses(events []Event) []Event {
	// Settle the deadline as one batch. Only players who already received a
	// personal result need a follow-up about the opponent.
	for i := range g.seats {
		s := &g.seats[i]
		if s.answer.status != Pending {
			if i != g.ai {
				events = append(events, Event{Kind: OpponentGuessAvailable, At: g.now, Player: s.player.ID})
			}
		} else if i == g.ai {
			s.answer.status = Unavailable
		} else {
			s.answer.status = Missed
			events = append(events, Event{Kind: ResultAvailable, At: g.now, Player: s.player.ID})
		}
	}
	g.phase = Completed
	return append(events, Event{Kind: GameCompleted, At: g.now})
}
