package game

import (
	"errors"
	"time"
)

// Rules are copied into each game. Timing and AI policy are supplied by the
// caller, so replaying a game never depends on the environment.
type Rules struct {
	Countdown          time.Duration
	ChatDuration       time.Duration
	TurnDuration       time.Duration
	GuessDuration      time.Duration
	MinMessagesPerSide int
	MaxMessageLength   int // UTF-16 code units, matching the browser
	AIGuessEnabled     bool
}

func DefaultRules() Rules {
	return Rules{
		Countdown:          1800 * time.Millisecond,
		ChatDuration:       135 * time.Second,
		TurnDuration:       25 * time.Second,
		GuessDuration:      25 * time.Second,
		MinMessagesPerSide: 2,
		MaxMessageLength:   400,
		AIGuessEnabled:     true,
	}
}

func (r Rules) validate() error {
	if r.Countdown < 0 || r.ChatDuration <= 0 || r.TurnDuration <= 0 ||
		r.GuessDuration <= 0 || r.MinMessagesPerSide <= 0 || r.MaxMessageLength <= 0 {
		return errors.New("game: invalid duration or message limit")
	}
	return nil
}
