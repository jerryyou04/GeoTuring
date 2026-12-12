// Package game implements one GeoTuring round. A single owner calls the engine
// sequentially, supplying all times, identities and AI decisions. The engine
// performs no I/O and owns no timers or goroutines.
package game

import (
	"errors"
	"time"
)

type Phase string

const (
	Created   Phase = "created"
	Chatting  Phase = "chatting"
	Guessing  Phase = "guessing"
	Completed Phase = "completed"
	Aborted   Phase = "aborted"
)

// Setup is chosen by matchmaking. Injecting the first player keeps both
// random starts and deterministic replays possible.
type Setup struct {
	ID      string
	Players [2]Player
	First   PlayerID
	Rules   Rules
}

type seat struct {
	player     Player
	count      int
	messageIDs map[string]int
	answer     answer
}

// Game owns its inputs and returns copies in views. Do not copy a live Game.
type Game struct {
	id                           string
	rules                        Rules
	seats                        [2]seat
	ai                           int // -1 for two humans
	phase                        Phase
	abortReason                  Reason
	now                          time.Time
	chatStart, chatEnd, guessEnd time.Time
	turnOwner                    int // -1 while waiting for an already committed AI lock
	turnNumber                   int
	turnEnd                      time.Time
	aiLockAt                     time.Time
	messages                     []message
}

func New(setup Setup, now time.Time) (*Game, error) {
	if err := setup.Rules.validate(); err != nil {
		return nil, err
	}
	if setup.ID == "" || setup.Players[0].ID == setup.Players[1].ID {
		return nil, errors.New("game: expected a game ID and two distinct players")
	}
	g := &Game{
		id: setup.ID, rules: setup.Rules, phase: Created, now: now,
		ai: -1, turnOwner: -1, chatStart: now.Add(setup.Rules.Countdown),
	}
	g.chatEnd = g.chatStart.Add(g.rules.ChatDuration)
	for i, input := range setup.Players {
		player, err := normalizePlayer(input)
		if err != nil {
			return nil, err
		}
		if player.Kind == AI {
			if g.ai >= 0 {
				return nil, errors.New("game: expected at least one human")
			}
			g.ai = i
		}
		g.seats[i].player = player
		g.seats[i].answer.status = Pending
		if player.ID == setup.First {
			g.turnOwner = i
		}
	}
	if g.turnOwner < 0 {
		return nil, errors.New("game: first player must occupy a seat")
	}
	return g, nil
}

func (g *Game) Phase() Phase { return g.phase }

func (g *Game) human(id PlayerID) (int, error) {
	for i := range g.seats {
		if i != g.ai && g.seats[i].player.ID == id {
			return i, nil
		}
	}
	return -1, ErrUnknownPlayer
}

// Apply processes due deadlines before the command. Always consume returned
// events, even if the command itself was rejected (e.g. at the exact deadline).
func (g *Game) Apply(now time.Time, cmd Command) ([]Event, error) {
	events, err := g.AdvanceTime(now)
	if err != nil {
		return nil, err
	}
	if cmd == nil {
		return events, errors.New("game: missing command")
	}
	return cmd.apply(g, events)
}

// NextDeadline is the next time the owner should call AdvanceTime. A zero
// time means there is no work left to schedule.
func (g *Game) NextDeadline() time.Time {
	switch g.phase {
	case Created:
		return g.chatStart
	case Chatting:
		deadline := g.chatEnd
		if g.turnOwner >= 0 && g.turnEnd.Before(deadline) {
			deadline = g.turnEnd
		}
		if !g.aiLockAt.IsZero() && g.aiLockAt.Before(deadline) {
			deadline = g.aiLockAt
		}
		return deadline
	case Guessing:
		return g.guessEnd
	default:
		return time.Time{}
	}
}

// AdvanceTime catches up in deadline order. Late or redundant timer wakeups
// cannot extend the round or expire a subsequent turn prematurely.
func (g *Game) AdvanceTime(now time.Time) ([]Event, error) {
	if now.Before(g.now) {
		return nil, ErrTimeReversed
	}
	var events []Event
	for g.phase != Completed && g.phase != Aborted {
		at := g.NextDeadline()
		if at.After(now) {
			break
		}
		g.now = at
		switch g.phase {
		case Created:
			g.phase = Chatting
			events = append(events, Event{Kind: ChatStarted, At: at})
			events = g.startTurn(g.turnOwner, events)
		case Chatting:
			var reason Reason
			switch {
			case at.Equal(g.chatEnd):
				reason = ChatExpired
			case g.turnOwner >= 0 && at.Equal(g.turnEnd):
				reason = TurnExpired
			default: // The only other scheduled deadline is the AI's lock.
				events = g.lock(g.seats[g.ai].player.ID, PlayerLocked, events)
				continue
			}
			if g.ready() {
				events = g.lock("", reason, events)
			} else {
				events = g.abort(reason, events)
			}
		case Guessing:
			events = g.expireGuesses(events)
		}
	}
	g.now = now
	return events, nil
}

func (g *Game) startTurn(i int, events []Event) []Event {
	g.turnOwner = i
	g.turnNumber++
	g.turnEnd = g.now.Add(g.rules.TurnDuration)
	if g.turnEnd.After(g.chatEnd) {
		g.turnEnd = g.chatEnd
	}
	return append(events, Event{Kind: TurnStarted, At: g.now, Player: g.seats[i].player.ID, Turn: g.turnNumber})
}

func (g *Game) ready() bool {
	return g.seats[0].count >= g.rules.MinMessagesPerSide && g.seats[1].count >= g.rules.MinMessagesPerSide
}

type LockChat struct{ Player PlayerID }

func (c LockChat) apply(g *Game, events []Event) ([]Event, error) {
	if _, err := g.human(c.Player); err != nil {
		return events, err
	}
	if g.phase != Chatting {
		return events, ErrWrongPhase
	}
	if !g.ready() {
		return events, ErrNotReady
	}
	return g.lock(c.Player, PlayerLocked, events), nil
}

func (g *Game) stopChat() {
	g.turnOwner = -1
	g.turnEnd = time.Time{}
	g.aiLockAt = time.Time{}
}

func (g *Game) lock(by PlayerID, reason Reason, events []Event) []Event {
	g.stopChat()
	g.phase = Guessing
	g.guessEnd = g.now.Add(g.rules.GuessDuration)
	events = append(events, Event{Kind: ChatLocked, At: g.now, Player: by, Reason: reason})
	if g.ai >= 0 {
		if g.rules.AIGuessEnabled {
			events = append(events, Event{Kind: AIGuessRequested, At: g.now, Player: g.seats[g.ai].player.ID})
		} else {
			g.seats[g.ai].answer.status = Disabled
		}
	}
	return events
}

func (g *Game) abort(reason Reason, events []Event) []Event {
	g.stopChat()
	g.phase = Aborted
	g.abortReason = reason
	return append(events, Event{Kind: GameAborted, At: g.now, Reason: reason})
}
