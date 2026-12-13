package realtime

import (
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

func aiPacket(id, model string) string {
	return fmt.Sprintf(`42["queue:test_ai",{"playerId":"%s","location":{"lat":43.66,"lng":-79.35},"modelFamily":"%s"}]`, id, model)
}

func takeJob(t *testing.T, jobs <-chan AIJob, kind game.EventKind) AIJob {
	t.Helper()
	select {
	case j := <-jobs:
		if j.Kind != kind || j.Model != game.Claude || j.Context.Err() != nil || !j.Deadline.After(time.Now()) {
			t.Fatalf("invalid work: %+v", j)
		}
		return j
	default:
		t.Fatalf("missing work %s", kind)
	}
	return AIJob{}
}

func TestImmediateAIAndPrivateWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, jobs := queueServer(t, 6, 4*time.Second)
		defer s.Close()
		s.rules.MinMessagesPerSide = 1
		old := connect(t, s)
		since := join(t, old, "player-a")
		waitFor(time.Second)
		c := connect(t, s)
		c.receive(aiPacket("player-a", "Claude"))
		event(t, old, "queue:superseded")
		id := found(t, c, since)
		if queued(s, "player-a") != nil {
			t.Fatal("AI player still queued")
		}
		old.receive(aiPacket("player-a", "Gemini"))
		event(t, old, "queue:superseded")
		waitFor(s.rules.Countdown)
		turn := event(t, c, "turn:update")
		for i := 1; i <= 2; i++ {
			if turn["currentTurn"] == "player" {
				c.receive(fmt.Sprintf(`421["chat:message",{"sessionId":"%s","text":"hello","clientMessageId":"private"}]`, id))
				synctest.Wait()
				if len(c.out) == 0 || (<-c.out)[:3] != "431" {
					t.Fatal("missing chat receipt")
				}
			} else {
				j := takeJob(t, jobs, game.TurnStarted)
				if j.Turn != i || len(j.Messages) != i-1 || (i == 2 && j.Messages[0] != (Line{game.Human, "hello"})) {
					t.Fatalf("wrong transcript: %+v", j.Messages)
				}
				for _, cmd := range []game.Command{game.SendMessage{Player: "player-a", Text: "invalid"}, game.AIReply{Turn: i + 2, Text: "late"}, game.AIGuess{Failed: true}} {
					if err := j.Submit(cmd); err != game.ErrStaleAI {
						t.Fatalf("accepted unrelated command: %v", err)
					}
				}
				if err := j.Submit(game.AIReply{Turn: i, Text: "hi"}); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				event(t, c, "partner:message")
				if j.Context.Err() == nil {
					t.Fatal("reply work remained active")
				}
			}
			turn = event(t, c, "turn:update")
		}
		var pending *AIJob
		if turn["currentTurn"] == "partner" {
			j := takeJob(t, jobs, game.TurnStarted)
			pending = &j
		}
		c.receive(fmt.Sprintf(`42["round:lock",{"sessionId":"%s"}]`, id))
		synctest.Wait()
		event(t, c, "round:locked")
		if pending != nil && pending.Context.Err() == nil {
			t.Fatal("lock left obsolete chat work active")
		}
		guess := takeJob(t, jobs, game.AIGuessRequested)
		if len(guess.Messages) != 2 {
			t.Fatal("wrong transcript length")
		}
		c.receive(fmt.Sprintf(`42["guess:submit",{"sessionId":"%s","identityGuess":"AI","modelFamilyGuess":"Claude"}]`, id))
		synctest.Wait()
		result := event(t, c, "session:result")
		if result["opponentPending"] != true || result["actual"].(map[string]any)["modelFamily"] != "Claude" {
			t.Fatalf("bad reveal %+v", result)
		}
		if err := guess.Submit(game.AIGuess{Guess: game.Guess{Identity: game.Human}, Explanation: "Local details"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if event(t, c, "opponent:guess")["opponentExplanation"] != "Local details" {
			t.Fatal("lost AI guess")
		}
		waitFor(4 * time.Second)
		if len(c.out) != 0 || s.sessions.Len() != 1 || len(jobs) != 0 {
			t.Fatal("duplicate work or stale fallback")
		}
	})
}

func TestUnavailableAIWorkDoesNotHangGame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServerWithAI(t, 4, make(chan AIJob))
		defer s.Close()
		c := connect(t, s)
		at := float64(time.Now().UnixMilli())
		c.receive(aiPacket("player-a", "ChatGPT"))
		id := found(t, c, at)
		waitFor(s.rules.Countdown)
		if event(t, c, "turn:update")["currentTurn"] == "player" {
			c.receive(fmt.Sprintf(`42["chat:message",{"sessionId":"%s","text":"hello"}]`, id))
			synctest.Wait()
			event(t, c, "turn:update")
		}
		event(t, c, "session:ended")
		if len(c.out) != 0 || s.sessions.Len() != 0 || c.current.Load() != nil {
			t.Fatal("unavailable worker left an active match")
		}
	})
}

func TestQuickReplyAndUnavailableFinalGuess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jobs := make(chan AIJob, 1)
		s := testServerWithAI(t, 4, jobs)
		defer s.Close()
		s.rules.MinMessagesPerSide = 1
		c := connect(t, s)
		at := float64(time.Now().UnixMilli())
		c.receive(aiPacket("player-a", "Claude"))
		id := found(t, c, at)
		waitFor(s.rules.Countdown)
		send := func() {
			c.receive(fmt.Sprintf(`42["chat:message",{"sessionId":"%s","text":"hello"}]`, id))
			synctest.Wait()
		}
		// Either player can start. Schedule a lock on the first eligible AI turn.
		for i := 1; i <= 4; i++ {
			if event(t, c, "turn:update")["currentTurn"] == "player" {
				send()
				continue
			}
			j := takeJob(t, jobs, game.TurnStarted)
			reply := game.AIReply{Turn: j.Turn, Text: "hi"}
			if j.EligibleTurn > 0 {
				reply.LockAfter = time.Second
			}
			if err := j.Submit(reply); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			event(t, c, "partner:message")
			if j.EligibleTurn > 0 {
				break
			}
		}
		if event(t, c, "turn:update")["currentTurn"] != "player" {
			t.Fatal("missing human turn before planned lock")
		}
		send()
		if event(t, c, "turn:update")["currentTurn"] != "paused" || len(jobs) != 0 {
			t.Fatal("fast reply started another AI turn")
		}

		jobs <- AIJob{} // occupy the only worker slot before the guess request
		waitFor(time.Second)
		event(t, c, "round:locked")
		c.receive(fmt.Sprintf(`42["guess:submit",{"sessionId":"%s","identityGuess":"AI","modelFamilyGuess":"Claude"}]`, id))
		synctest.Wait()
		result := event(t, c, "session:result")
		score := result["score"].(map[string]any)
		if result["opponentPending"] != false || result["opponentGuess"] != nil || result["correctIdentity"] != true ||
			score["round"].(map[string]any)["earned"] != float64(1) {
			t.Fatalf("unavailable AI guess changed the human score: %v", result)
		}
	})
}
