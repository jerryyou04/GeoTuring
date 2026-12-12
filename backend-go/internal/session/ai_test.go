package session

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

func botSetup() game.Setup {
	cfg := setup("ai")
	cfg.Players[1] = game.Player{ID: "bot", Kind: game.AI, Model: game.Claude}
	cfg.First = "bot"
	return cfg
}

func checkWork(t *testing.T, work *AIWork, kind game.EventKind, turn int, canceled bool) {
	t.Helper()
	if work == nil || work.Player != "bot" || work.Kind != kind || work.Turn != turn ||
		(work.Context.Err() != nil) != canceled || work.Deadline.IsZero() {
		t.Fatalf("unexpected work %+v, canceled=%v", work, canceled)
	}
}

func TestAIWorkFollowsTurnAndGuess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := manager(t, 2)
		defer m.Close()
		cfg := botSetup()
		s := create(t, m, cfg)
		if _, ok := m.Active("bot"); ok {
			t.Fatal("AI occupied player index")
		}
		tick(cfg.Rules.Countdown)
		u := update(t, s, game.ChatStarted, game.TurnStarted)
		for _, turn := range []int{1, 3} {
			task := u.AI
			checkWork(t, task, game.TurnStarted, turn, false)
			if len(u.Deliveries) != 1 || task.Deadline != u.Deliveries[0].State.Turn.EndsAt {
				t.Fatal("bad AI turn deadline")
			}
			if err := s.Apply(t.Context(), game.AIReplyFailed{Turn: turn - 2}); err != game.ErrStaleAI {
				t.Fatal("accepted stale work")
			}
			checkWork(t, task, game.TurnStarted, turn, false)
			apply(t, s, game.AIReply{Turn: turn, Text: "hi"})
			checkWork(t, task, game.TurnStarted, turn, true)
			if u := update(t, s, game.MessageAccepted, game.TurnStarted); u.AI != nil {
				t.Fatal("work on human turn")
			}
			apply(t, s, game.SendMessage{Player: "a", Text: "hello"})
			u = update(t, s, game.MessageAccepted, game.TurnStarted)
		}
		// The AI can commit to a lock without posting a signoff. This command
		// has no visible events but still needs to cancel the request and rearm.
		checkWork(t, u.AI, game.TurnStarted, 5, false)
		apply(t, s, game.AILock{Turn: 5, After: time.Second})
		checkWork(t, u.AI, game.TurnStarted, 5, true)
		tick(time.Second)
		u = update(t, s, game.ChatLocked, game.AIGuessRequested)
		checkWork(t, u.AI, game.AIGuessRequested, 0, false)
		if u.AI.Deadline != u.Deliveries[0].State.GuessEndsAt {
			t.Fatal("wrong guess deadline")
		}
		apply(t, s, game.AIGuess{Guess: game.Guess{Identity: game.Human}})
		checkWork(t, u.AI, game.AIGuessRequested, 0, true)
		if view(t, s, "a").Result != nil || len(s.Updates()) != 0 {
			t.Fatal("early AI guess leaked")
		}
		apply(t, s, game.SubmitGuess{Player: "a", Guess: game.Guess{Identity: game.AI, Model: game.Claude}})
		u = update(t, s, game.ResultAvailable, game.GameCompleted)
		if len(u.Deliveries) != 1 || u.Deliveries[0].Result.Score.Round != 1 {
			t.Fatal("lost human result")
		}
	})
}

func TestCancelAIOnTimeoutOrShutdown(t *testing.T) {
	for _, action := range []string{"timeout", "close", "shutdown", "failure"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := manager(t, 2)
				defer m.Close()
				cfg := botSetup()
				s := create(t, m, cfg)
				tick(cfg.Rules.Countdown)
				task := update(t, s, game.ChatStarted, game.TurnStarted).AI
				checkWork(t, task, game.TurnStarted, 1, false)
				switch action {
				case "timeout":
					tick(cfg.Rules.TurnDuration)
				case "close":
					s.Close()
				case "shutdown":
					m.Close()
				case "failure":
					apply(t, s, game.AIReplyFailed{Turn: 1})
					update(t, s, game.GameAborted)
					// Requeue as soon as the abort is visible, without waiting
					// for the old owner to exit.
					next := create(t, m, setup("rematch"))
					<-s.Done()
					if active, ok := m.Active("a"); !ok || active != next {
						t.Fatal("abort cleanup removed the rematch")
					}
					next.Close()
				}
				<-s.Done()
				checkWork(t, task, game.TurnStarted, 1, true)
				if m.Len() != 0 {
					t.Fatal("owner leaked")
				}
				if err := s.Apply(t.Context(), game.AIReply{Turn: 1, Text: "late"}); err != ErrClosed {
					t.Fatal("accepted late response")
				}
			})
		})
	}
}
