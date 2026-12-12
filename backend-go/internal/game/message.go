package game

import (
	"strconv"
	"time"
)

type message struct {
	author   int
	clientID string
	text     string
	at       time.Time
}

type SendMessage struct {
	Player   PlayerID
	ClientID string // optional retry key, scoped to the sender
	Text     string
}

func (c SendMessage) apply(g *Game, events []Event) ([]Event, error) {
	i, err := g.human(c.Player)
	if err != nil {
		return events, err
	}
	text := cleanText(c.Text, g.rules.MaxMessageLength)
	if text == "" {
		return events, ErrInvalidMessage
	}
	clientID := cleanText(c.ClientID, 100)
	seat := &g.seats[i]
	// A lost acknowledgement may be retried after the other player took a
	// turn, after locking, or on a replacement connection.
	if sequence, found := seat.messageIDs[clientID]; found {
		return append(events, Event{Kind: MessageRetried, At: g.now, Player: c.Player, Sequence: sequence}), nil
	}
	if g.phase != Chatting {
		return events, ErrWrongPhase
	}
	if g.turnOwner != i {
		return events, ErrNotYourTurn
	}
	// Server transcript IDs and client retry keys have separate namespaces.
	// A send without a key must never overwrite an earlier retry mapping.
	if clientID != "" {
		if seat.messageIDs == nil {
			seat.messageIDs = make(map[string]int)
		}
		seat.messageIDs[clientID] = len(g.messages) + 1
	}
	events = g.appendMessage(i, clientID, text, events)
	if !g.aiLockAt.IsZero() {
		// The AI already decided to lock. Record a fast human reply without
		// starting a second AI request while that decision is pending.
		g.turnOwner = -1
		g.turnEnd = time.Time{}
		return events, nil
	}
	return g.startTurn(1-i, events), nil
}

func (g *Game) messageID(sequence int) string {
	return g.id + ":" + strconv.Itoa(sequence)
}

func (g *Game) appendMessage(i int, clientID, text string, events []Event) []Event {
	g.seats[i].count++
	g.messages = append(g.messages, message{author: i, clientID: clientID, text: text, at: g.now})
	return append(events, Event{Kind: MessageAccepted, Player: g.seats[i].player.ID, At: g.now, Sequence: len(g.messages)})
}

// AI commands come from the owner, never from a player's socket. Every chat
// outcome must match the turn that caused it, including after a full turn cycle.
func (g *Game) awaitingAI(turn int) bool {
	return g.phase == Chatting && g.ai >= 0 && g.turnOwner == g.ai &&
		g.turnNumber == turn && g.aiLockAt.IsZero()
}

type AIReply struct {
	Turn      int
	Text      string
	LockAfter time.Duration // optional decision to lock during the human's next turn
}

func (c AIReply) apply(g *Game, events []Event) ([]Event, error) {
	if !g.awaitingAI(c.Turn) {
		return events, ErrStaleAI
	}
	text := cleanText(c.Text, g.rules.MaxMessageLength)
	if text == "" {
		return g.abort(AIUnavailable, events), nil
	}
	if c.LockAfter < 0 {
		return events, ErrInvalidDelay
	}
	if c.LockAfter > 0 {
		if !g.ready() {
			return events, ErrNotReady
		}
		g.aiLockAt = g.now.Add(c.LockAfter)
	}
	events = g.appendMessage(g.ai, "", text, events)
	return g.startTurn(1-g.ai, events), nil
}

type AIReplyFailed struct{ Turn int }

func (c AIReplyFailed) apply(g *Game, events []Event) ([]Event, error) {
	if !g.awaitingAI(c.Turn) {
		return events, ErrStaleAI
	}
	return g.abort(AIUnavailable, events), nil
}

// AILock ends a chat instead of taking another ordinary turn. The caller
// supplies any short sign-off and the delay chosen by the AI policy.
type AILock struct {
	Turn    int
	Signoff string
	After   time.Duration
}

func (c AILock) apply(g *Game, events []Event) ([]Event, error) {
	if !g.awaitingAI(c.Turn) {
		return events, ErrStaleAI
	}
	if !g.ready() {
		return events, ErrNotReady
	}
	if c.After < 0 {
		return events, ErrInvalidDelay
	}
	if text := cleanText(c.Signoff, g.rules.MaxMessageLength); text != "" {
		events = g.appendMessage(g.ai, "", text, events)
	}
	if c.After == 0 {
		return g.lock(g.seats[g.ai].player.ID, PlayerLocked, events), nil
	}
	g.aiLockAt = g.now.Add(c.After)
	return events, nil
}
