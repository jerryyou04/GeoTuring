package session

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

type recording struct {
	slot   chan struct{}
	rounds chan Round
}

func (r recording) Reserve() bool {
	select {
	case r.slot <- struct{}{}:
		return true
	default:
		return false
	}
}

func (r recording) Finish(round Round) {
	<-r.slot
	if len(round.Players) > 0 {
		r.rounds <- round
	}
}

func TestRecordOnlySettledRounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := recording{make(chan struct{}, 1), make(chan Round, 2)}
		m, err := NewManagerWithRecorder(4, retention, rec)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		s := ready(t, m)
		apply(t, s, game.LockChat{Player: "a"})
		apply(t, s, game.SubmitGuess{Player: "a", Guess: game.Guess{Identity: game.Human}})
		if len(rec.rounds) != 0 {
			t.Fatal("persisted before the other player settled")
		}
		other := setup("blocked")
		other.Players[0].ID, other.Players[1].ID, other.First = "c", "d", "c"
		if _, err := m.Create(other); err != ErrCapacity {
			t.Fatalf("expected backpressure, got %v", err)
		}
		tick(game.DefaultRules().GuessDuration)
		if len(rec.rounds) != 1 {
			t.Fatal("missing timed-out result")
		}
		r := <-rec.rounds
		if !r.PlayedAt.Equal(time.Now()) || len(r.Players) != 2 || r.Players[0].View.Result.OpponentStatus != game.Missed ||
			r.Players[1].View.Result.Submitted || len(r.Players[0].View.Messages) != 4 {
			t.Fatal("incomplete timeout snapshot")
		}
		r.Players[0].View.Messages[0].Text = "changed"
		if view(t, s, "a").Messages[0].Text != "hello" {
			t.Fatal("archive mutated retained result")
		}
		aborted := create(t, m, setup("abort"))
		tick(game.DefaultRules().Countdown + game.DefaultRules().TurnDuration)
		if len(rec.slot) != 0 || len(rec.rounds) != 0 {
			t.Fatal("aborted round was saved or leaked capacity")
		}
		aborted.Close()
		create(t, m, setup("interrupted"))
		m.Close()
		if len(rec.slot) != 0 || len(rec.rounds) != 0 {
			t.Fatal("shutdown saved or retained an unfinished game")
		}
	})
}
