package game

import (
	"errors"
	"time"
)

// Commands are trusted domain inputs. The connection layer authenticates the
// sender and maps client requests to human commands only.
type Command interface {
	apply(*Game, []Event) ([]Event, error)
}

var (
	ErrTimeReversed     = errors.New("game: time moved backwards")
	ErrUnknownPlayer    = errors.New("game: unknown human player")
	ErrWrongPhase       = errors.New("game: command unavailable in this phase")
	ErrNotYourTurn      = errors.New("game: not your turn")
	ErrInvalidMessage   = errors.New("game: invalid message")
	ErrNotReady         = errors.New("game: not enough messages to lock")
	ErrAlreadySubmitted = errors.New("game: guess already settled")
	ErrStaleAI          = errors.New("game: obsolete AI outcome")
	ErrInvalidDelay     = errors.New("game: invalid AI lock delay")
)

type EventKind string

const (
	ChatStarted            EventKind = "chat_started"
	TurnStarted            EventKind = "turn_started"
	MessageAccepted        EventKind = "message_accepted"
	MessageRetried         EventKind = "message_retried"
	ChatLocked             EventKind = "chat_locked"
	AIGuessRequested       EventKind = "ai_guess_requested"
	ResultAvailable        EventKind = "result_available"
	OpponentGuessAvailable EventKind = "opponent_guess_available"
	GameCompleted          EventKind = "game_completed"
	GameAborted            EventKind = "game_aborted"
)

type Reason string

const (
	PlayerLocked  Reason = "player_locked"
	TurnExpired   Reason = "turn_expired"
	ChatExpired   Reason = "chat_expired"
	AIUnavailable Reason = "ai_unavailable"
)

// Event is for the game owner, never sent directly to a client. Player is the
// actor for chat events or the recipient for results. Turn identifies a
// particular turn, even if the same player owns a later one. Sequence is a
// one-based transcript index for MessageFor. Retries only need an acknowledgement.
type Event struct {
	Kind     EventKind
	At       time.Time
	Player   PlayerID
	Turn     int
	Sequence int
	Reason   Reason
}

// AITask identifies the outstanding AI decision. A zero value means no work.
// Chat replies must echo Turn. Final guesses use AIGuessRequested.
type AITask struct {
	Kind     EventKind
	Player   PlayerID
	Turn     int
	Deadline time.Time
}

// PendingAI reflects the current state even when one late wakeup crossed
// multiple deadlines or a decision settled without a visible event.
func (g *Game) PendingAI() AITask {
	if g.ai < 0 {
		return AITask{}
	}
	p := g.seats[g.ai].player.ID
	if g.awaitingAI(g.turnNumber) {
		return AITask{Kind: TurnStarted, Player: p, Turn: g.turnNumber, Deadline: g.turnEnd}
	}
	if g.phase == Guessing && g.seats[g.ai].answer.status == Pending {
		return AITask{Kind: AIGuessRequested, Player: p, Deadline: g.guessEnd}
	}
	return AITask{}
}
