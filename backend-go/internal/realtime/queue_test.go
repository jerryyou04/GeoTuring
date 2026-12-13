package realtime

import (
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

func queueServer(t *testing.T, limit int, delay time.Duration) (*Server, chan AIJob) {
	t.Helper()
	jobs := make(chan AIJob, 4)
	s := testServerWithAI(t, limit, jobs)
	s.queue.delay = func() time.Duration { return delay }
	return s, jobs
}

func join(t *testing.T, c *client, id string) float64 {
	t.Helper()
	if !c.receive(joinPacket(id)) {
		t.Fatal("join rejected")
	}
	status := event(t, c, "queue:status")
	if status["status"] != "searching" || status["connectedProfiles"] != float64(1) {
		t.Fatalf("bad search status: %v", status)
	}
	return status["queuedAt"].(float64)
}

func found(t *testing.T, c *client, queuedAt float64) string {
	t.Helper()
	status := event(t, c, "queue:status")
	if status["status"] != "found" || status["connectedProfiles"] != float64(2) || status["queuedAt"] != queuedAt {
		t.Fatalf("bad found status: %v", status)
	}
	created := event(t, c, "session:created")
	if created["modelFamily"] != nil || created["participantType"] != nil {
		t.Fatal("partner identity leaked")
	}
	return created["sessionId"].(string)
}

func waitFor(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// Virtual time controls when the scheduler runs. Use the server lock as
// well, so observations are ordered before subsequent timer mutations.
func queued(s *Server, id game.PlayerID) *entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.queue.get(id); e != nil {
		copy := *e
		return &copy
	}
	return nil
}

func checkHeld(t *testing.T, s *Server, want int) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue.held) != want || s.queue.expiry.Len() != want {
		t.Fatalf("held %d, expiry records %d, want %d", len(s.queue.held), s.queue.expiry.Len(), want)
	}
}

func TestQueueGraceAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServer(t, 6)
		defer s.Close()
		a := connect(t, s)
		since := join(t, a, "player-a")
		a.cancel()
		synctest.Wait()
		held := queued(s, "player-a")
		if held == nil || held.client != nil || held.location.Lat != 43.7 {
			t.Fatal("closed client retained")
		}
		waiting := s.AdminSnapshot().(object)["waiting"].([]object)
		if len(waiting) != 1 || waiting[0]["socketId"] != a.id || waiting[0]["connected"] != false {
			t.Fatal("missing disconnected player in queue snapshot")
		}
		waitFor(reconnectGrace - time.Millisecond)
		replacement := connect(t, s)
		// Rejoining does not require a fresh location or overwrite the one
		// already attached to the original entry.
		replacement.receive(`42["queue:join",{"playerId":"player-a"}]`)
		back := queued(s, "player-a")
		if event(t, replacement, "queue:status")["queuedAt"] != since || back == nil || back.client != replacement || back.location != held.location {
			t.Fatal("lost queue state")
		}
		waitFor(time.Millisecond)
		if queued(s, "player-a") == nil {
			t.Fatal("old grace deadline removed rebound entry")
		}
		replacement.cancel()
		synctest.Wait()
		waitFor(reconnectGrace)
		checkHeld(t, s, 0)
		if queued(s, "player-a") != nil {
			t.Fatal("expired entry leaked")
		}
		fresh := connect(t, s)
		fresh.receive(`42["queue:join",{"playerId":"player-a"}]`)
		if event(t, fresh, "queue:error")["code"] != "location_required" {
			t.Fatal("reused expired location")
		}
		if join(t, fresh, "player-a") == since {
			t.Fatal("reused expired timestamp")
		}
	})
}

func TestDisconnectedPlayersDoNotBlockPairing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServer(t, 5)
		defer s.Close()
		a := connect(t, s)
		join(t, a, "player-a")
		a.cancel()
		// Join before the cleanup goroutine necessarily has the server lock.
		b, c := connect(t, s), connect(t, s)
		before := join(t, b, "player-b")
		after := join(t, c, "player-c")
		if found(t, b, before) != found(t, c, after) {
			t.Fatal("different matches")
		}
		if _, playing := s.sessions.Active("player-a"); playing {
			t.Fatal("offline seat matched")
		}
		waitFor(reconnectGrace)
		if queued(s, "player-a") != nil || s.sessions.Len() != 1 {
			t.Fatal("expiry changed a different game")
		}
	})
}

func TestBoundedGraceRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServer(t, 2)
		defer s.Close()
		for _, id := range []string{"player-a", "player-b", "player-c"} {
			c := connect(t, s)
			join(t, c, id)
			c.cancel()
			synctest.Wait()
			waitFor(time.Second)
		}
		checkHeld(t, s, 2)
		if queued(s, "player-a") != nil {
			t.Fatal("grace cap did not evict oldest entry")
		}
		waitFor(3 * time.Second)
		if queued(s, "player-b") != nil || queued(s, "player-c") == nil {
			t.Fatal("grace deadlines not independent")
		}
		waitFor(time.Second)
		checkHeld(t, s, 0)
	})
}

func TestFallbackSurvivesReconnectAndSupersession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := queueServer(t, 6, 4*time.Second)
		defer s.Close()
		old := connect(t, s)
		since := join(t, old, "player-a")
		at := queued(s, "player-a").fallbackAt
		waitFor(time.Second)
		newer := connect(t, s)
		if join(t, newer, "player-a") != since {
			t.Fatal("takeover reset start")
		}
		event(t, old, "queue:superseded")
		old.receive(aiPacket("player-a", "Claude"))
		event(t, old, "queue:superseded")
		old.cancel()
		newer.cancel()
		synctest.Wait()
		waitFor(time.Second)
		live := connect(t, s)
		if join(t, live, "player-a") != since || !queued(s, "player-a").fallbackAt.Equal(at) {
			t.Fatal("lost original fallback")
		}
		waitFor(time.Until(at) - time.Nanosecond)
		if s.sessions.Len() != 0 || len(live.out) != 0 {
			t.Fatal("premature fallback")
		}
		waitFor(time.Nanosecond)
		found(t, live, since)
		if s.sessions.Len() != 1 || queued(s, "player-a") != nil || live.current.Load().model == "" {
			t.Fatal("fallback failed")
		}
	})
}

func TestConcurrentQueueReclaims(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const count = 100
		s, jobs := queueServer(t, count+1, 3*time.Second)
		defer s.Close()
		first := connect(t, s)
		since := join(t, first, "player-a")
		first.cancel()
		synctest.Wait()
		waitFor(time.Second)

		// Each tab connects independently. Only the final claimant should be
		// matched, even if all the old tabs try to leave or rejoin.
		tabs := make([]*client, count)
		var wg sync.WaitGroup
		for i := range tabs {
			tabs[i] = connect(t, s)
		}
		for _, c := range tabs {
			wg.Go(func() { c.receive(joinPacket("player-a")) })
		}
		wg.Wait()
		winner := queued(s, "player-a")
		if winner == nil || winner.client == nil || winner.client.superseded.Load() || s.sessions.Len() != 0 {
			t.Fatal("no single queue owner")
		}
		checkHeld(t, s, 0)
		for _, c := range tabs {
			if event(t, c, "queue:status")["queuedAt"] != since {
				t.Fatal("a reclaim reset the queue clock")
			}
			if c != winner.client {
				event(t, c, "queue:superseded")
				wg.Go(func() {
					c.receive(`42["queue:leave"]`)
					c.receive(joinPacket("player-a"))
				})
			}
		}
		wg.Wait()
		partner := connect(t, s)
		other := join(t, partner, "player-b")
		if found(t, winner.client, since) != found(t, partner, other) {
			t.Fatal("a stale tab took the winning seat")
		}
		waitFor(3 * time.Second)
		if s.sessions.Len() != 1 || len(jobs) != 0 || queued(s, "player-a") != nil {
			t.Fatal("duplicate match after the original fallback deadline")
		}
	})
}

func TestReturningAfterMissedFallback(t *testing.T) {
	for _, human := range []bool{true, false} {
		t.Run(fmt.Sprintf("waitingHuman=%t", human), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _ := queueServer(t, 5, 2*time.Second)
				defer s.Close()
				a := connect(t, s)
				since := join(t, a, "player-a")
				a.cancel()
				synctest.Wait()
				waitFor(3 * time.Second)
				if s.sessions.Len() != 0 {
					t.Fatal("offline fallback started")
				}
				var b *client
				var other float64
				if human {
					b = connect(t, s)
					other = join(t, b, "player-b")
				}
				back := connect(t, s)
				if join(t, back, "player-a") != since {
					t.Fatal("lost timestamp")
				}
				synctest.Wait()
				id := found(t, back, since)
				if human && found(t, b, other) != id {
					t.Fatal("waiting human lost priority")
				}
				if (back.current.Load().model == "") != human || s.sessions.Len() != 1 {
					t.Fatal("wrong opponent after recovery")
				}
			})
		})
	}
}

func TestHumanPreemptsFallbackAndLeaveCancels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, jobs := queueServer(t, 6, 3*time.Second)
		defer s.Close()
		a, b := connect(t, s), connect(t, s)
		first := join(t, a, "player-a")
		waitFor(3*time.Second - time.Nanosecond)
		second := join(t, b, "player-b")
		id := found(t, a, first)
		if id != found(t, b, second) {
			t.Fatal("human pairing failed")
		}
		waitFor(time.Nanosecond)
		c := connect(t, s)
		join(t, c, "player-c")
		c.receive(`42["queue:leave"]`)
		waitFor(3 * time.Second)
		if s.sessions.Len() != 1 || len(jobs) != 0 || len(c.out) != 0 || queued(s, "player-c") != nil {
			t.Fatal("stale fallback fired")
		}
		event(t, a, "turn:update")
		event(t, b, "turn:update")

		// Both a changed ID and an old session ID must defer to the active game.
		a.receive(aiPacket("different-player", "Gemini"))
		if event(t, a, "session:resumed")["sessionId"] != id {
			t.Fatal("AI request escaped mapped game")
		}
		event(t, a, "turn:update")
		a.receive(`42["queue:join",{"playerId":"player-a","sessionId":"stale"}]`)
		if event(t, a, "session:resumed")["sessionId"] != id {
			t.Fatal("older session displaced active game")
		}
	})
}

func TestUnavailableWorkerAndCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServer(t, 4)
		defer s.Close()
		a := connect(t, s)
		join(t, a, "player-a")
		if !queued(s, "player-a").fallbackAt.IsZero() {
			t.Fatal("human-only queue scheduled bot")
		}
		a.receive(aiPacket("player-a", "Claude"))
		if event(t, a, "queue:error")["code"] != "ai_unavailable" || queued(s, "player-a") != nil {
			t.Fatal("inert AI match")
		}
		// Simulate failed admission while a player waits. Only the newcomer
		// should receive an error. Neither socket gets a false found status.
		since := join(t, a, "player-a")
		s.sessions.Close()
		b := connect(t, s)
		join(t, b, "player-b")
		left := queued(s, "player-a")
		if event(t, b, "queue:error")["code"] != "unavailable" || len(a.out) != 0 || len(b.out) != 0 ||
			left.client != a || float64(left.since.UnixMilli()) != since {
			t.Fatal("admission failure corrupted queue")
		}
	})
}

func TestMatchmakingDelays(t *testing.T) {
	for range 1000 {
		if d := fallbackDelay(); d < 2*time.Second || d > 40*time.Second || d%time.Millisecond != 0 {
			t.Fatalf("bad delay %v", d)
		}
	}
	if reconnectGrace != 5*time.Second {
		t.Fatal("unexpected reconnect window")
	}
	for _, family := range []game.ModelFamily{game.ChatGPT, game.Gemini, game.Claude, game.Grok} {
		if chooseModel(family) != family {
			t.Fatalf("requested %s lost", family)
		}
	}
}
