package game

import (
	"testing"
	"time"
)

func TestTurnAndChatExpiry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chat   time.Duration
		reason Reason
	}{
		{"turn", 135 * time.Second, TurnExpired},
		{"chat", 9 * time.Second, ChatExpired},
		{"simultaneous", 25 * time.Second, ChatExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := humans()
			s.Rules.ChatDuration = tc.chat
			g := newGame(t, s)
			start := g.NextDeadline()
			end := start.Add(min(tc.chat, 25*time.Second))
			advance(t, g, end.Add(-1), ChatStarted, TurnStarted)
			if !g.NextDeadline().Equal(end) {
				t.Fatal("wrong deadline")
			}
			events, err := g.Apply(end, SendMessage{Player: "a", Text: "too late"})
			checkKinds(t, events, GameAborted)
			if err != ErrWrongPhase || events[0].Reason != tc.reason || view(t, g, "a").Result != nil ||
				g.Phase() != Aborted || !g.NextDeadline().IsZero() {
				t.Fatalf("bad abort: %v %v", events, err)
			}
			advance(t, g, end.Add(time.Hour))
			reject(t, g, end.Add(time.Hour), SubmitGuess{Player: "a"}, ErrWrongPhase)

			g, at := readyGame(t, s)
			end = minTime(at.Add(25*time.Second), start.Add(tc.chat))
			advance(t, g, end.Add(-1))
			events = advance(t, g, end, ChatLocked)
			if events[0].Reason != tc.reason || g.Phase() != Guessing ||
				!g.NextDeadline().Equal(end.Add(25*time.Second)) {
				t.Fatalf("bad auto-lock: %+v", events)
			}
			apply(t, g, end, SubmitGuess{Player: "b", Guess: Guess{Identity: Human}}, ResultAvailable)
			events, err = g.Apply(g.NextDeadline(), SubmitGuess{Player: "a", Guess: Guess{Identity: Human}})
			checkKinds(t, events, ResultAvailable, OpponentGuessAvailable, GameCompleted)
			a, b := view(t, g, "a").Result, view(t, g, "b").Result
			if err != ErrWrongPhase || a.Submitted || a.Score.Read != 0 || a.Score.Round != 0 ||
				b.OpponentStatus != Missed || b.OpponentGuess == nil || b.Score.Read != 1 {
				t.Fatalf("late guess accepted or other result lost: %+v %+v", a, b)
			}
		})
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func TestWakeupsAreIdempotentAndCannotExtendDeadlines(t *testing.T) {
	g, at := readyGame(t, humans())
	advance(t, g, at.Add(21*time.Second)) // the first turn's original timer
	if g.Phase() != Chatting {
		t.Fatal("old wakeup expired a new turn")
	}
	end := g.NextDeadline()
	events := advance(t, g, at.Add(time.Hour), ChatLocked, ResultAvailable, ResultAvailable, GameCompleted)
	if !events[0].At.Equal(end) || !events[3].At.Equal(end.Add(25*time.Second)) {
		t.Fatal("late wakeup shifted deadlines")
	}
	for _, p := range []PlayerID{"a", "b"} {
		result := view(t, g, p).Result
		if result.Submitted || result.OpponentStatus != Missed || result.Score.Read != 0 || result.Score.Round != 0 {
			t.Fatal("timeout did not settle both guesses")
		}
	}
	advance(t, g, at.Add(time.Hour))
}

func TestRejectedCommandStillReturnsElapsedEvents(t *testing.T) {
	g := newGame(t, humans())
	at := g.NextDeadline()
	events, err := g.Apply(at, nil)
	if err == nil {
		t.Fatal("missing command accepted")
	}
	checkKinds(t, events, ChatStarted, TurnStarted)
	// The caller has already received these events, even though Apply failed.
	advance(t, g, at)
	apply(t, g, at, SendMessage{Player: "a", Text: "hello"}, MessageAccepted, TurnStarted)
}
