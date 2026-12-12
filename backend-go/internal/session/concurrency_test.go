package session

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

func TestConcurrentAdmissionAndSubmissions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := manager(t, 32)
		defer m.Close()
		var wg sync.WaitGroup
		var admitted atomic.Int32
		for i := range 32 {
			wg.Go(func() {
				_, err := m.Create(setup(strconv.Itoa(i)))
				switch err {
				case nil:
					admitted.Add(1)
				case ErrPlaying:
				default:
					t.Errorf("admission: %v", err)
				}
			})
		}
		wg.Wait()
		s, ok := m.Active("a")
		if !ok || m.Len() != 1 || admitted.Load() != 1 {
			t.Fatal("players have conflicting owners")
		}
		tick(game.DefaultRules().Countdown)
		update(t, s, game.ChatStarted, game.TurnStarted)
		for range 8 {
			wg.Go(func() {
				err := s.Apply(t.Context(), game.SendMessage{Player: "a", ClientID: "one", Text: "first"})
				if err != nil {
					t.Errorf("retry: %v", err)
				}
			})
		}
		wg.Wait()
		update(t, s, game.MessageAccepted, game.TurnStarted)
		for range 7 {
			update(t, s, game.MessageRetried)
		}
		for _, id := range []game.PlayerID{"b", "a", "b"} {
			apply(t, s, game.SendMessage{Player: id, Text: "next"})
			update(t, s, game.MessageAccepted, game.TurnStarted)
		}
		apply(t, s, game.LockChat{Player: "b"})
		update(t, s, game.ChatLocked)
		var accepted atomic.Int32
		for _, id := range []game.PlayerID{"a", "b"} {
			for range 8 {
				wg.Go(func() {
					err := s.Apply(t.Context(), game.SubmitGuess{Player: id, Guess: game.Guess{Identity: game.Human}})
					switch err {
					case nil:
						accepted.Add(1)
					case game.ErrAlreadySubmitted, game.ErrWrongPhase:
					default:
						t.Errorf("submission: %v", err)
					}
				})
			}
		}
		wg.Wait()
		if accepted.Load() != 2 {
			t.Fatalf("accepted %d submissions", accepted.Load())
		}
		update(t, s, game.ResultAvailable)
		update(t, s, game.ResultAvailable, game.OpponentGuessAvailable, game.GameCompleted)
		if len(s.Updates()) != 0 || len(view(t, s, "b").Messages) != 4 {
			t.Fatal("duplicate message or completion")
		}
	})
}

func TestBackloggedOwnerCatchesUpBeforeExecutingRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := manager(t, 1)
		defer m.Close()
		s := ready(t, m)
		// Pause the owner at a reply handoff. Fill the inbox, cancel the
		// queued callers, then resume after both remaining deadlines.
		handoff := make(chan response)
		s.inbox <- request{ctx: t.Context(), read: true, viewer: "a", reply: handoff}
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		for range inboxSize {
			wg.Go(func() {
				if err := s.Apply(ctx, game.LockChat{Player: "a"}); err != context.Canceled {
					t.Errorf("queued cancellation: %v", err)
				}
			})
		}
		synctest.Wait()
		err := s.Apply(t.Context(), game.LockChat{Player: "b"})
		cancel()
		tick(51 * time.Second)
		<-handoff
		wg.Wait()
		if err != ErrBusy {
			t.Fatalf("full inbox accepted command: %v", err)
		}
		u := update(t, s, game.ChatLocked, game.ResultAvailable, game.ResultAvailable, game.GameCompleted)
		if u.Phase != game.Completed || u.Events[0].Reason != game.TurnExpired ||
			u.AI != nil || u.Deliveries[0].Result.Submitted {
			t.Fatalf("overdue transitions: %+v", u)
		}
		tick(retention - time.Second)
		if m.Len() != 0 {
			t.Fatal("late wakeup extended retention")
		}
	})
}

func independent(id string) game.Setup {
	cfg := setup(id)
	cfg.Rules.Countdown = 0
	cfg.First = game.PlayerID("a" + id)
	cfg.Players[0].ID = cfg.First
	cfg.Players[1].ID = game.PlayerID("b" + id)
	return cfg
}

// Exercise one full round without draining the output queue until completion.
func play(ctx context.Context, s *Session, cfg game.Setup) error {
	for i := range 8 {
		id := cfg.Players[i%2].ID
		if err := s.Apply(ctx, game.SendMessage{Player: id, ClientID: strconv.Itoa(i), Text: "How was your day?"}); err != nil {
			return err
		}
	}
	if err := s.Apply(ctx, game.LockChat{Player: cfg.First}); err != nil {
		return err
	}
	for _, p := range cfg.Players {
		cmd := game.SubmitGuess{Player: p.ID, Guess: game.Guess{Identity: game.Human, Pin: &game.Pin{Lat: 50, Lng: 20}}}
		if err := s.Apply(ctx, cmd); err != nil {
			return err
		}
	}
	v, err := s.View(ctx, cfg.First)
	if err != nil {
		return err
	}
	if len(v.Messages) != 8 || v.GameID != cfg.ID || v.Phase != game.Completed || v.Result == nil || v.Result.Score.Read != 1 {
		return fmt.Errorf("session %s: wrong final state", cfg.ID)
	}
	completions := 0
	for len(s.Updates()) > 0 {
		for _, ev := range (<-s.Updates()).Events {
			if ev.Kind == game.GameCompleted {
				completions++
			}
		}
	}
	if completions != 1 {
		return fmt.Errorf("session %s: %d completions", cfg.ID, completions)
	}
	return nil
}

func TestThousandIndependentRounds(t *testing.T) {
	const count = 1000
	m := manager(t, count)
	defer m.Close()
	// All owners exist before the first message is admitted.
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range count {
		cfg := independent(strconv.Itoa(i))
		s := create(t, m, cfg)
		wg.Go(func() {
			<-start
			if err := play(t.Context(), s, cfg); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	if m.Len() != count {
		t.Fatal("missing retained games")
	}
	m.Close()
	if m.Len() != 0 || len(m.active) != 0 {
		t.Fatal("shutdown left registered games")
	}
}

func TestConcurrentShutdown(t *testing.T) {
	m := manager(t, 64)
	s := create(t, m, independent("first"))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 128 {
		wg.Go(func() {
			<-start
			switch i % 4 {
			case 0:
				if _, err := m.Create(independent(strconv.Itoa(i))); err != nil && err != ErrClosed {
					t.Errorf("create: %v", err)
				}
			case 1:
				if _, err := s.View(t.Context(), "afirst"); err != nil && err != ErrClosed && err != ErrBusy {
					t.Errorf("read: %v", err)
				}
			case 2:
				s.Close()
			case 3:
				m.Close()
			}
		})
	}
	close(start)
	wg.Wait()
	if m.Len() != 0 || len(m.active) != 0 {
		t.Fatal("shutdown raced admission")
	}
}

func BenchmarkManagedRound(b *testing.B) {
	m, err := NewManager(10000, time.Minute)
	if err != nil {
		b.Fatal(err)
	}
	defer m.Close()
	var worker atomic.Int64
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		cfg := independent(strconv.FormatInt(worker.Add(1), 10))
		for pb.Next() {
			s, err := m.Create(cfg)
			if err != nil {
				b.Error(err)
				return
			}
			if err := play(b.Context(), s, cfg); err != nil {
				b.Error(err)
				return
			}
			s.Close()
		}
	})
}
