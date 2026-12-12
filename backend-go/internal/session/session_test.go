package session

import (
	"context"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

const retention = 30 * time.Second

func setup(id string) game.Setup {
	return game.Setup{ID: id, First: "a", Rules: game.DefaultRules(), Players: [2]game.Player{
		{ID: "a", Kind: game.Human, Location: &game.Location{Pin: game.Pin{Lat: 43.66, Lng: -79.35}}},
		{ID: "b", Kind: game.Human, Location: &game.Location{Pin: game.Pin{Lat: 48.8566, Lng: 2.3522}}},
	}}
}

func manager(t testing.TB, limit int) *Manager {
	t.Helper()
	m, err := NewManager(limit, retention)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func create(t testing.TB, m *Manager, config game.Setup) *Session {
	t.Helper()
	s, err := m.Create(config)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func view(t testing.TB, s *Session, id game.PlayerID) game.View {
	t.Helper()
	v, err := s.View(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func apply(t testing.TB, s *Session, c game.Command) {
	t.Helper()
	if err := s.Apply(t.Context(), c); err != nil {
		t.Fatalf("%T: %v", c, err)
	}
}

func update(t testing.TB, s *Session, kinds ...game.EventKind) Update {
	t.Helper()
	select {
	case batch, ok := <-s.Updates():
		if !ok || len(batch.Events) != len(kinds) {
			t.Fatalf("wanted %v, got %+v", kinds, batch)
		}
		for i, e := range batch.Events {
			if e.Kind != kinds[i] {
				t.Fatalf("wanted %v, got %+v", kinds, batch)
			}
		}
		return batch
	default:
		t.Fatalf("no update, expected %v", kinds)
	}
	return Update{}
}

func tick(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func ready(t *testing.T, m *Manager) *Session {
	t.Helper()
	cfg := setup("match")
	s := create(t, m, cfg)
	tick(cfg.Rules.Countdown)
	update(t, s, game.ChatStarted, game.TurnStarted)
	for i := range 4 {
		p := cfg.Players[i%2]
		apply(t, s, game.SendMessage{Player: p.ID, ClientID: strconv.Itoa(i), Text: "hello"})
		update(t, s, game.MessageAccepted, game.TurnStarted)
	}
	return s
}

func TestAdmissionAndClose(t *testing.T) {
	if _, err := NewManager(0, time.Second); err == nil {
		t.Fatal("invalid limit")
	}
	if _, err := NewManager(1, 0); err == nil {
		t.Fatal("invalid retention")
	}
	m := manager(t, 1)
	defer m.Close()
	if _, err := m.Create(game.Setup{}); err == nil || m.Len() != 0 {
		t.Fatal("invalid game registered")
	}
	s := create(t, m, setup("one"))
	if got, ok := m.Lookup(s.ID()); !ok || got != s || m.Len() != 1 {
		t.Fatal("missing game")
	}
	if _, err := m.Create(setup("one")); err != ErrDuplicate {
		t.Fatalf("duplicate: %v", err)
	}
	next := setup("two")
	next.First = "c"
	next.Players[0].ID = "c"
	if _, err := m.Create(next); err != ErrPlaying {
		t.Fatalf("player collision: %v", err)
	}
	if _, ok := m.Active("c"); ok {
		t.Fatal("partial registration")
	}
	next.Players[1].ID = "d"
	if _, err := m.Create(next); err != ErrCapacity {
		t.Fatalf("limit: %v", err)
	}
	if _, err := s.View(t.Context(), "other"); err != game.ErrUnknownPlayer {
		t.Fatalf("private view: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Apply(ctx, game.LockChat{Player: "a"}); err != context.Canceled {
		t.Fatalf("cancel: %v", err)
	}
	s.Close()
	s.Close()
	if _, ok := m.Active("a"); ok || m.Len() != 0 {
		t.Fatal("closed game remains indexed")
	}
	replacement := create(t, m, setup("one"))
	if err := s.Apply(t.Context(), game.LockChat{Player: "a"}); err != ErrClosed {
		t.Fatalf("stale session: %v", err)
	}
	if _, err := s.View(t.Context(), "a"); err != ErrClosed {
		t.Fatalf("stale read: %v", err)
	}
	m.Close()
	<-replacement.Done()
	if _, err := m.Create(next); err != ErrClosed || m.Len() != 0 {
		t.Fatalf("closed registry: %v", err)
	}
}

func TestPrivateUpdatesAndRetention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := manager(t, 2)
		defer m.Close()
		s := ready(t, m)
		apply(t, s, game.LockChat{Player: "b"})
		update(t, s, game.ChatLocked)
		pin := &game.Pin{Lat: 48.9, Lng: 2.4}
		apply(t, s, game.SubmitGuess{Player: "a", Guess: game.Guess{Identity: game.Human, Pin: pin}})
		pin.Lat = 0
		u := update(t, s, game.ResultAvailable)
		if len(u.Deliveries) != 1 || u.Deliveries[0].Player != "a" || u.Deliveries[0].Result.OpponentStatus != game.Pending || view(t, s, "b").Result != nil {
			t.Fatalf("private result leaked: %+v", u)
		}
		u.Deliveries[0].Result.Guess.Pin.Lat = -1
		apply(t, s, game.SubmitGuess{Player: "b", Guess: game.Guess{Identity: game.AI}})
		u = update(t, s, game.ResultAvailable, game.OpponentGuessAvailable, game.GameCompleted)
		if u.Phase != game.Completed || len(u.Deliveries) != 2 || u.Deliveries[1].Result.OpponentGuess.Pin.Lat != 48.9 {
			t.Fatal("bad completion")
		}
		if err := s.Apply(t.Context(), game.LockChat{Player: "a"}); err != game.ErrWrongPhase {
			t.Fatalf("writable after completion: %v", err)
		}
		if _, ok := m.Active("a"); ok {
			t.Fatal("player cannot rematch")
		}
		cfg := setup("new")
		cfg.Rules.TurnDuration = time.Minute
		newer := create(t, m, cfg)
		tick(retention - time.Nanosecond)
		if old, ok := m.Lookup("match"); !ok || view(t, old, "a").Result.Score.Round != 1 {
			t.Fatal("lost retained result")
		}
		tick(time.Nanosecond)
		if _, ok := m.Lookup("match"); ok || m.Len() != 1 {
			t.Fatal("expired result still registered")
		}
		if active, ok := m.Active("a"); !ok || active != newer {
			t.Fatal("old game erased newer mapping")
		}
		if _, ok := <-s.Updates(); ok {
			t.Fatal("extra completion")
		}
	})
}

func TestTimersAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := manager(t, 1)
		defer m.Close()
		cfg := setup("one")
		s := create(t, m, cfg)
		cmd := game.SendMessage{Player: "a", Text: "hey", ClientID: "key"}
		if err := s.Apply(t.Context(), cmd); err != game.ErrWrongPhase {
			t.Fatalf("early send: %v", err)
		}
		tick(cfg.Rules.Countdown)
		u := update(t, s, game.ChatStarted, game.TurnStarted)
		firstEnd := u.Deliveries[0].State.Turn.EndsAt
		tick(time.Second)
		apply(t, s, cmd)
		apply(t, s, cmd)
		u = update(t, s, game.MessageAccepted, game.TurnStarted)
		a, b := u.Deliveries[0], u.Deliveries[1]
		if a.Message.ClientID != "key" || b.Message.ClientID != "" || b.Message.Author != game.Partner ||
			a.State.Turn.Owner != game.Partner || b.State.Turn.Owner != game.Self {
			t.Fatal("bad delivery perspective")
		}
		retry := update(t, s, game.MessageRetried)
		if len(retry.Deliveries) != 1 || retry.Deliveries[0].Player != "a" || *retry.Deliveries[0].Message != *a.Message {
			t.Fatal("retry rebroadcast")
		}
		tick(time.Until(firstEnd))
		if v := view(t, s, "b"); v.Phase != game.Chatting || len(v.Messages) != 1 {
			t.Fatal("old deadline fired")
		}
		tick(time.Second)
		u = update(t, s, game.GameAborted)
		if u.Events[0].Reason != game.TurnExpired || m.Len() != 0 {
			t.Fatal("expired game retained")
		}
		if _, ok := <-s.Updates(); ok {
			t.Fatal("abort sent twice")
		}
	})
}

func TestBackpressurePreservesDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := manager(t, 1)
		defer m.Close()
		s := ready(t, m)
		retry := game.SendMessage{Player: "a", ClientID: "0", Text: "hello"}
		for range updateLimit {
			apply(t, s, retry)
		}
		if err := s.Apply(t.Context(), game.LockChat{Player: "a"}); err != ErrBusy {
			t.Fatalf("expected overload, got %v", err)
		}
		if view(t, s, "a").Phase != game.Chatting {
			t.Fatal("rejected command ran")
		}
		tick(25 * time.Second)
		if view(t, s, "a").Phase != game.Guessing {
			t.Fatal("queue blocked lock")
		}
		tick(25 * time.Second)
		if v := view(t, s, "a"); v.Phase != game.Completed || v.Result.Submitted {
			t.Fatal("queue blocked completion")
		}
		tick(retention)
		if m.Len() != 0 {
			t.Fatal("full queue blocked cleanup")
		}
		for range updateLimit {
			update(t, s, game.MessageRetried)
		}
		update(t, s, game.ChatLocked)
		update(t, s, game.ResultAvailable, game.ResultAvailable, game.GameCompleted)
	})
}
