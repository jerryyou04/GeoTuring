package game

import (
	"reflect"
	"testing"
	"time"
)

func TestPendingAIFollowsCurrentState(t *testing.T) {
	human := newGame(t, humans())
	if human.PendingAI() != (AITask{}) {
		t.Fatal("human match requested AI work")
	}
	s := withAI()
	s.First = "b"
	g, at := readyGame(t, s)
	chat := AITask{Kind: TurnStarted, Player: "b", Turn: 5, Deadline: g.NextDeadline()}
	if g.PendingAI() != chat {
		t.Fatal("missing chat request")
	}
	apply(t, g, at, AILock{Turn: 5, After: time.Second})
	if g.PendingAI() != (AITask{}) {
		t.Fatal("duplicate work during committed lock")
	}
	advance(t, g, g.NextDeadline(), ChatLocked, AIGuessRequested)
	guess := AITask{Kind: AIGuessRequested, Player: "b", Deadline: g.NextDeadline()}
	apply(t, g, at.Add(2*time.Second), SubmitGuess{Player: "a", Guess: Guess{Identity: AI}}, ResultAvailable)
	if g.PendingAI() != guess {
		t.Fatal("human submission lost the pending AI guess")
	}
	advance(t, g, g.NextDeadline(), OpponentGuessAvailable, GameCompleted)
	if g.PendingAI() != (AITask{}) {
		t.Fatal("completed game requested AI work")
	}
}

func TestAIChatOutcomeBelongsToOneTurn(t *testing.T) {
	s := withAI()
	s.First = "b"
	g := newGame(t, s)
	at := g.NextDeadline()
	advance(t, g, at, ChatStarted, TurnStarted)
	reject(t, g, at, SendMessage{Player: "b", Text: "spoof"}, ErrUnknownPlayer)
	reject(t, g, at, AILock{Turn: 1}, ErrNotReady)
	reject(t, g, at, AIReply{Turn: 1, Text: "early", LockAfter: time.Second}, ErrNotReady)
	reject(t, g, at, AIReply{Turn: 1, Text: "invalid", LockAfter: -1}, ErrInvalidDelay)
	apply(t, g, at, AIReply{Turn: 1, Text: "hello"}, MessageAccepted, TurnStarted)
	apply(t, g, at, SendMessage{Player: "a", Text: "hi"}, MessageAccepted, TurnStarted)
	reject(t, g, at, AIReplyFailed{Turn: 1}, ErrStaleAI)
	reject(t, g, at, AILock{Turn: 1}, ErrStaleAI)
	reject(t, g, at, AIReply{Turn: 1, Text: "stale"}, ErrStaleAI)
	if _, err := g.View("b"); err != ErrUnknownPlayer {
		t.Fatal("bot seat accessible to player")
	}
	apply(t, g, at, AIReply{Turn: 3, Text: " "}, GameAborted)
	if v := view(t, g, "a"); v.AbortReason != AIUnavailable || v.Result != nil || len(v.Messages) != 2 {
		t.Fatalf("bad failure: %+v", v)
	}

	g, at = readyGame(t, s)
	apply(t, g, at, AIReplyFailed{Turn: 5}, GameAborted)
	if view(t, g, "a").Result != nil {
		t.Fatal("failed chat scored")
	}
}

func TestDelayedAILock(t *testing.T) {
	s := withAI()
	s.First = "b"
	g, at := readyGame(t, s)
	reject(t, g, at, AILock{Turn: 5, After: -1, Signoff: "invalid"}, ErrInvalidDelay)
	apply(t, g, at, AIReply{Turn: 5, Text: "last word", LockAfter: 2 * time.Second}, MessageAccepted, TurnStarted)
	apply(t, g, at.Add(time.Second), SendMessage{Player: "a", Text: "wait"}, MessageAccepted)
	if v := view(t, g, "a"); v.Turn.Owner != Paused || len(v.Messages) != 6 || !g.NextDeadline().Equal(at.Add(2*time.Second)) {
		t.Fatalf("pending lock started another turn: %+v", v)
	}
	at = g.NextDeadline()
	advance(t, g, at, ChatLocked, AIGuessRequested)
	reject(t, g, at, AIReplyFailed{Turn: 5}, ErrStaleAI)
	reject(t, g, at, AIReply{Turn: 5, Text: "late"}, ErrStaleAI)

	g, at = readyGame(t, s)
	apply(t, g, at, AILock{Turn: 5, Signoff: "bye", After: time.Second}, MessageAccepted)
	reject(t, g, at, AIReply{Turn: 5, Text: "late"}, ErrStaleAI)
	advance(t, g, at.Add(time.Second), ChatLocked, AIGuessRequested)
	if v := view(t, g, "a"); len(v.Messages) != 5 || v.Messages[4].Text != "bye" {
		t.Fatal("lost signoff")
	}

	g, at = readyGame(t, s)
	apply(t, g, at, AILock{Turn: 5}, ChatLocked, AIGuessRequested)
}

func TestHumanLockSupersedesPendingAILock(t *testing.T) {
	s := withAI()
	s.First = "b"
	g, at := readyGame(t, s)
	apply(t, g, at, AILock{Turn: 5, After: 2 * time.Second})
	wakeup := g.NextDeadline()
	apply(t, g, at.Add(time.Second), LockChat{Player: "a"}, ChatLocked, AIGuessRequested)
	end := g.NextDeadline()
	advance(t, g, wakeup)
	if g.Phase() != Guessing || !g.NextDeadline().Equal(end) {
		t.Fatal("superseded AI lock changed the guessing window")
	}
}

func TestUnrevealedPartnerIsAnonymous(t *testing.T) {
	human, bot := humans(), withAI()
	// Change the partner's ID and switch seat order as well as the kind.
	bot.Players[1].ID = "private-bot-id"
	bot.Players[0], bot.Players[1] = bot.Players[1], bot.Players[0]
	h, ai := newGame(t, human), newGame(t, bot)
	check := func() {
		t.Helper()
		a, b := view(t, h, "a"), view(t, ai, "a")
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("partner metadata leaked: human %+v, AI %+v", a, b)
		}
		for _, g := range []*Game{h, ai} {
			if state, err := g.StateFor("a"); err != nil || state != a.State {
				t.Fatalf("turn update diverged from reconnect view: %+v %v", state, err)
			}
		}
	}
	check()
	at := h.NextDeadline()
	for _, g := range []*Game{h, ai} {
		advance(t, g, at, ChatStarted, TurnStarted)
	}
	check()
	for turn := 1; turn <= 4; turn++ {
		at = at.Add(time.Second)
		if turn%2 == 1 {
			for _, g := range []*Game{h, ai} {
				apply(t, g, at, SendMessage{Player: "a", Text: "hello"}, MessageAccepted, TurnStarted)
			}
		} else {
			apply(t, h, at, SendMessage{Player: "b", Text: "hi"}, MessageAccepted, TurnStarted)
			apply(t, ai, at, AIReply{Turn: turn, Text: "hi"}, MessageAccepted, TurnStarted)
		}
		check()
	}
	apply(t, h, at, LockChat{Player: "a"}, ChatLocked)
	apply(t, ai, at, LockChat{Player: "a"}, ChatLocked, AIGuessRequested)
	check()
	apply(t, h, at, SubmitGuess{Player: "b", Guess: Guess{Identity: AI}}, ResultAvailable)
	apply(t, ai, at, AIGuess{Guess: Guess{Identity: Human}})
	check()
}

func TestAIRevealOrderingAndFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer AIGuess
		status AnswerStatus
		reason string
	}{
		{"success", AIGuess{Guess: Guess{Identity: Human, Pin: &Pin{42, 0}}, Explanation: "  Local knowledge.  "}, Answered, "Local knowledge."},
		{"self reference", AIGuess{Guess: Guess{Identity: AI, Model: Claude}, Explanation: "As instructed, I think it was me."}, Answered, ""},
		{"invalid", AIGuess{Guess: Guess{Identity: "unknown"}}, Unavailable, ""},
		{"provider error", AIGuess{Failed: true, Guess: Guess{Identity: Human}, Explanation: "private"}, Unavailable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var first *Result
			for _, aiFirst := range []bool{true, false} {
				g, at := readyGame(t, withAI())
				apply(t, g, at, LockChat{Player: "a"}, ChatLocked, AIGuessRequested)
				human := SubmitGuess{Player: "a", Guess: Guess{Identity: AI, Model: Claude}}
				if aiFirst {
					apply(t, g, at, tc.answer)
					if view(t, g, "a").Result != nil {
						t.Fatal("early AI guess exposed")
					}
					reject(t, g, at, tc.answer, ErrStaleAI)
					apply(t, g, at, human, ResultAvailable, GameCompleted)
				} else {
					apply(t, g, at, human, ResultAvailable)
					if r := view(t, g, "a").Result; r.OpponentStatus != Pending || r.OpponentGuess != nil {
						t.Fatal("expected pending AI")
					}
					apply(t, g, at, tc.answer, OpponentGuessAvailable, GameCompleted)
				}
				got := view(t, g, "a").Result
				if got.Score.Read != 1 || got.Score.Round != 1 || got.Actual.Model != Claude || got.OpponentStatus != tc.status ||
					got.OpponentExplanation != tc.reason || (got.OpponentGuess != nil) != (tc.status == Answered) {
					t.Fatalf("bad AI result: %+v", got)
				}
				if first != nil && !reflect.DeepEqual(first, got) {
					t.Fatal("answer order changed outcome")
				}
				first = got
			}
		})
	}
}

func TestMissingAndDisabledAIGuesses(t *testing.T) {
	g, at := readyGame(t, withAI())
	apply(t, g, at, LockChat{Player: "a"}, ChatLocked, AIGuessRequested)
	apply(t, g, at, SubmitGuess{Player: "a", Guess: Guess{Identity: AI, Model: Grok}}, ResultAvailable)
	end := g.NextDeadline()
	events, err := g.Apply(end, AIGuess{Guess: Guess{Identity: Human}})
	checkKinds(t, events, OpponentGuessAvailable, GameCompleted)
	if r := view(t, g, "a").Result; err != ErrStaleAI || r.OpponentStatus != Unavailable || r.Score.Read != 1 || r.Score.Round != 0 {
		t.Fatalf("late AI outcome: %+v %v", r, err)
	}

	g, at = readyGame(t, withAI())
	apply(t, g, at, LockChat{Player: "a"}, ChatLocked, AIGuessRequested)
	advance(t, g, g.NextDeadline(), ResultAvailable, GameCompleted)
	if r := view(t, g, "a").Result; r.OpponentStatus != Unavailable || r.Submitted {
		t.Fatal("unanswered AI round")
	}

	s := withAI()
	s.Rules.AIGuessEnabled = false
	g, at = readyGame(t, s)
	apply(t, g, at, LockChat{Player: "a"}, ChatLocked)
	reject(t, g, at, AIGuess{Guess: Guess{Identity: Human}}, ErrStaleAI)
	apply(t, g, at, SubmitGuess{Player: "a", Guess: Guess{Identity: AI}}, ResultAvailable, GameCompleted)
	if r := view(t, g, "a").Result; r.OpponentStatus != Disabled || r.Score.Read != 1 {
		t.Fatal("disabled AI guess prevented completion")
	}
}
