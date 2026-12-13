package realtime

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

func connect(t *testing.T, s *Server) *client {
	t.Helper()
	c := s.register(nil)
	if c == nil || !c.receive("40") || !strings.HasPrefix(<-c.out, "40") {
		t.Fatal("connect failed")
	}
	event(t, c, "connected")
	return c
}

func event(t *testing.T, c *client, want string) object {
	t.Helper()
	select {
	case packet := <-c.out:
		var fields []json.RawMessage
		var name string
		var out object
		if !strings.HasPrefix(packet, "42[") || json.Unmarshal([]byte(packet[2:]), &fields) != nil || len(fields) != 2 ||
			json.Unmarshal(fields[0], &name) != nil || name != want || json.Unmarshal(fields[1], &out) != nil {
			t.Fatalf("wanted %s, got %s", want, packet)
		}
		return out
	default:
		t.Fatalf("missing %s", want)
	}
	return nil
}

func joinPacket(id string) string {
	return fmt.Sprintf(`42["queue:join",{"playerId":"%s","location":{"lat":43.658,"lng":-79.35,"country":"Canada"}}]`, id)
}

func TestQueueTransferLeaveAndAbort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServer(t, 5)
		defer s.Close()
		s.rules.TurnDuration = time.Second
		old, a, b := connect(t, s), connect(t, s), connect(t, s)
		old.receive(joinPacket("player-a"))
		event(t, old, "queue:status")
		if e := queued(s, "player-a"); e == nil || e.location.Lat != 43.7 || e.location.Lng != -79.3 {
			t.Fatal("queue kept precise coordinates")
		}
		a.receive(joinPacket("player-a"))
		event(t, a, "queue:status")
		event(t, old, "queue:superseded")
		old.receive(joinPacket("player-a"))
		event(t, old, "queue:superseded")
		old.receive(`42["queue:leave"]`)
		if e := queued(s, "player-a"); e == nil || e.client != a {
			t.Fatal("stale leave removed replacement")
		}
		a.receive(`42["queue:leave"]`)
		if queued(s, "player-a") != nil {
			t.Fatal("leave failed")
		}
		a.receive(joinPacket("player-a"))
		b.receive(joinPacket("player-b"))
		for _, c := range []*client{a, b} {
			event(t, c, "queue:status")
			if event(t, c, "queue:status")["status"] != "found" {
				t.Fatal("missing pair")
			}
			event(t, c, "session:created")
		}
		time.Sleep(s.rules.Countdown + s.rules.TurnDuration)
		synctest.Wait()
		for _, c := range []*client{a, b} {
			event(t, c, "turn:update")
			event(t, c, "session:ended")
			if c.current.Load() != nil || len(c.out) > 0 {
				t.Fatal("abort retained a seat or reveal")
			}
		}
		if len(s.rooms) != 0 || s.sessions.Len() != 0 {
			t.Fatal("abort retained room")
		}
	})
}

func TestAutomaticLockAndPrivateTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServer(t, 4)
		defer s.Close()
		s.rules.Countdown = time.Second
		s.rules.TurnDuration = time.Second
		s.rules.GuessDuration = time.Second
		a, b := connect(t, s), connect(t, s)
		a.receive(joinPacket("player-a"))
		b.receive(joinPacket("player-b"))
		r := a.current.Load()
		id := r.session.ID()
		for _, c := range []*client{a, b} {
			event(t, c, "queue:status")
			event(t, c, "queue:status")
			event(t, c, "session:created")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		first := event(t, a, "turn:update")
		second := event(t, b, "turn:update")
		if first["currentTurn"] == second["currentTurn"] {
			t.Fatal("inconsistent turn perspectives")
		}
		if first["currentTurn"] == "partner" {
			a, b = b, a
		}
		for i := range 4 {
			if !a.receive(fmt.Sprintf(`42%d["chat:message",{"sessionId":"%s","clientMessageId":"key%d","text":"hello"}]`, i, id, i)) {
				t.Fatal("send failed")
			}
			synctest.Wait()
			if raw := <-a.out; !strings.HasPrefix(raw, fmt.Sprintf("43%d[", i)) || !strings.Contains(raw, `"ok":true`) {
				t.Fatalf("bad ACK %s", raw)
			}
			event(t, a, "turn:update")
			event(t, b, "partner:message")
			event(t, b, "turn:update")
			a, b = b, a
		}
		a.receive(fmt.Sprintf(`42["session:resume",{"playerId":"%s","sessionId":"%s"}]`, a.player, id))
		event(t, a, "session:resumed")
		event(t, a, "turn:update")
		// Simulate a batch which was waiting for the room lock while the snapshot
		// was sent. It must not reset the newly resumed player's turn.
		r.forward(session.Update{Revision: 1, Phase: game.Chatting, Events: []game.Event{{Kind: game.TurnStarted}}, Deliveries: []session.Delivery{{Player: a.player}}})
		if len(a.out) != 0 {
			t.Fatal("old turn replayed")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		event(t, a, "round:locked")
		event(t, b, "round:locked")
		a.receive(fmt.Sprintf(`42["guess:submit",{"sessionId":"%s","identityGuess":"Human","locationGuess":{"lat":0}}]`, id))
		synctest.Wait()
		early := event(t, a, "session:result")
		if early["opponentPending"] != true || early["distanceKm"] != nil || len(b.out) != 0 {
			t.Fatal("early guess leaked or incomplete pin scored")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		fill := event(t, a, "opponent:guess")
		last := event(t, b, "session:result")
		if fill["opponentGuess"].(map[string]any)["submitted"] != false || last["opponentPending"] != false {
			t.Fatal("wrong timeout result")
		}
	})
}

func TestParallelPairingAndShutdown(t *testing.T) {
	const count = 200
	s := testServer(t, count)
	clients := make([]*client, count)
	for i := range clients {
		clients[i] = connect(t, s)
	}
	var wg sync.WaitGroup
	refresh := func() {
		for range 4 {
			if _, err := json.Marshal(s.AdminSnapshot()); err != nil {
				t.Error(err)
			}
		}
	}
	wg.Go(refresh)
	for i, c := range clients {
		wg.Go(func() {
			if !c.receive(joinPacket(fmt.Sprintf("player-%d", i))) {
				t.Error("join failed")
			}
		})
	}
	wg.Wait()
	if s.sessions.Len() != count/2 {
		t.Fatalf("wrong session count %d", s.sessions.Len())
	}
	if rooms := s.AdminSnapshot().(object)["rooms"].([]object); len(rooms) != count/2 {
		t.Fatalf("monitor saw %d rooms", len(rooms))
	}
	wg.Go(refresh)
	for _, c := range clients {
		r := c.current.Load()
		if match, ok := s.sessions.Active(c.player); !ok || r == nil || r.session != match {
			t.Fatal("mixed player attachment")
		}
		wg.Go(func() { c.cancel() })
	}
	s.Close()
	wg.Wait()
	if len(s.clients) != 0 || len(s.rooms) != 0 || s.sessions.Len() != 0 {
		t.Fatal("shutdown leaked state")
	}
}
