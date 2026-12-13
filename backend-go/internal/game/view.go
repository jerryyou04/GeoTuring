package game

import (
	"errors"
	"time"
)

// Perspective is relative to the viewer. Neither socket IDs nor the other
// player's stable ID belong in a transcript or turn update.
type Perspective string

const (
	Self    Perspective = "player"
	Partner Perspective = "partner"
	Paused  Perspective = "paused"
)

type Message struct {
	ID, ClientID string
	Author       Perspective
	Text         string
	SentAt       time.Time
}

type Turn struct {
	Owner  Perspective
	EndsAt time.Time
}

// State is the small, player-relative update sent when a turn changes.
type State struct {
	GameID          string
	Phase           Phase
	AbortReason     Reason
	ChatStartsAt    time.Time
	ChatEndsAt      time.Time
	GuessEndsAt     time.Time
	Turn            Turn
	OwnMessages     int
	PartnerMessages int
	Required        int
	CanLock         bool
}

type View struct {
	State
	Messages []Message
	Result   *Result
}

type Reveal struct {
	Kind     Identity
	Location *Location
	Model    ModelFamily
}

type Result struct {
	Guess               Guess
	Submitted           bool
	Score               Score
	Explanation         string
	Actual              Reveal
	OwnLocation         Location
	OpponentStatus      AnswerStatus
	OpponentGuess       *Guess
	OpponentExplanation string
}

// OpponentDistanceKM uses the same location and rounding as the score
// shown to the other player. AI opponents can also submit human pins.
func (r *Result) OpponentDistanceKM() *int {
	if r.OpponentGuess == nil {
		return nil
	}
	return score(*r.OpponentGuess, Player{Kind: Human, Location: &r.OwnLocation}).DistanceKM
}

// StateFor reports deadlines, counts and turn ownership in constant time.
func (g *Game) StateFor(id PlayerID) (State, error) {
	i, err := g.human(id)
	if err != nil {
		return State{}, err
	}
	return g.stateFor(i), nil
}

func (g *Game) stateFor(i int) State {
	state := State{
		GameID: g.id, Phase: g.phase, AbortReason: g.abortReason,
		ChatStartsAt: g.chatStart, ChatEndsAt: g.chatEnd, GuessEndsAt: g.guessEnd,
		Turn:        Turn{Owner: Paused},
		OwnMessages: g.seats[i].count, PartnerMessages: g.seats[1-i].count,
		Required: g.rules.MinMessagesPerSide,
		CanLock:  g.phase == Chatting && g.ready(),
	}
	if g.phase == Chatting && g.turnOwner >= 0 {
		state.Turn = Turn{Owner: Partner, EndsAt: g.turnEnd}
		if i == g.turnOwner {
			state.Turn.Owner = Self
		}
	}
	return state
}

// View returns a detached, player-specific snapshot suitable for initial
// delivery and reconnection. A pending opponent cannot see an early result.
func (g *Game) View(id PlayerID) (View, error) {
	i, err := g.human(id)
	if err != nil {
		return View{}, err
	}
	view := View{State: g.stateFor(i), Messages: make([]Message, len(g.messages))}
	for index := range g.messages {
		view.Messages[index] = g.messageFor(i, index+1)
	}
	if g.seats[i].answer.status != Pending {
		view.Result = g.resultFor(i)
	}
	return view, nil
}

// ResultFor returns only the private result, without copying the transcript.
// A player who has not settled their guess cannot see a reveal.
func (g *Game) ResultFor(id PlayerID) (*Result, error) {
	i, err := g.human(id)
	if err != nil {
		return nil, err
	}
	if g.seats[i].answer.status == Pending {
		return nil, nil
	}
	return g.resultFor(i), nil
}

// MessageFor returns a single delivery or retry acknowledgement in constant
// time without rebuilding a full transcript.
func (g *Game) MessageFor(id PlayerID, sequence int) (Message, error) {
	i, err := g.human(id)
	if err != nil {
		return Message{}, err
	}
	if sequence < 1 || sequence > len(g.messages) {
		return Message{}, errors.New("game: invalid message sequence")
	}
	return g.messageFor(i, sequence), nil
}

func (g *Game) messageFor(i, sequence int) Message {
	entry := g.messages[sequence-1]
	msg := Message{ID: g.messageID(sequence), Author: Partner, Text: entry.text, SentAt: entry.at}
	if entry.author == i {
		msg.Author = Self
		msg.ClientID = entry.clientID
	}
	return msg
}

func (g *Game) resultFor(i int) *Result {
	me, other := &g.seats[i], &g.seats[1-i]
	actual := other.player
	s := score(me.answer.guess, actual)
	result := &Result{
		Guess:     me.answer.guess.normalized(),
		Submitted: me.answer.status == Answered,
		Score:     s, Explanation: s.explanation(actual),
		Actual:         Reveal{Kind: actual.Kind, Model: actual.Model},
		OwnLocation:    *me.player.Location,
		OpponentStatus: other.answer.status,
	}
	if actual.Location != nil {
		location := *actual.Location
		result.Actual.Location = &location
	}
	if other.answer.status == Answered || other.answer.status == Missed {
		guess := other.answer.guess.normalized()
		result.OpponentGuess = &guess
		result.OpponentExplanation = other.answer.explanation
	}
	return result
}
