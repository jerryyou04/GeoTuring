package cluster

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

func testNode(t *testing.T, r *miniredis.Miniredis) *Node {
	t.Helper()
	n, err := Open(t.Context(), config.Cluster{RedisURL: "redis://" + r.Addr(), AdvertiseURL: "http://localhost:3001", Secret: strings.Repeat("x", 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Close)
	return n
}

func TestAtomicPairing(t *testing.T) {
	r := miniredis.RunT(t)
	nodes := []*Node{testNode(t, r), testNode(t, r), testNode(t, r)}
	const count = 64
	var wg sync.WaitGroup
	matches := make(chan Decision, count)
	for i := range count {
		wg.Go(func() {
			n := nodes[i%len(nodes)]
			id := fmt.Sprintf("player-%d", i)
			d, err := n.Decide(t.Context(), "join", Ticket{ID: game.PlayerID(id), Socket: id, Location: &game.Location{Country: "Canada"}}, "round-"+id, "", 0, time.Second)
			if err != nil {
				t.Error(err)
				return
			}
			switch d.Action {
			case "create":
				if err := n.Publish(t.Context(), d.Ticket.Game, time.Minute); err != nil {
					t.Error(err)
				}
				matches <- d
			case "waiting":
			default:
				t.Error(d.Action)
			}
		})
	}
	wg.Wait()
	close(matches)
	seen := map[game.PlayerID]bool{}
	for d := range matches {
		if d.Other == nil || d.Other.Owner != d.Ticket.Owner {
			t.Fatal("missing partner")
		}
		for _, seat := range []Ticket{d.Ticket, *d.Other} {
			if seen[seat.ID] {
				t.Fatal("paired twice")
			}
			seen[seat.ID] = true
			route, err := nodes[0].Decide(t.Context(), "resume", Ticket{ID: seat.ID}, "", "", 0, time.Second)
			if err != nil || route.Action != "resume" || route.Ticket.Game != d.Ticket.Game || route.Ticket.Owner != d.Ticket.Owner {
				t.Fatal(route, err)
			}
		}
	}
	if len(seen) != count {
		t.Fatal(len(seen))
	}
}

func TestConcurrentQueueTakeovers(t *testing.T) {
	r := miniredis.RunT(t)
	nodes := []*Node{testNode(t, r), testNode(t, r)}
	var wg sync.WaitGroup
	for i := range 48 {
		wg.Go(func() {
			p := Ticket{ID: "same-user", Socket: fmt.Sprint(i), Location: &game.Location{Country: "Canada"}}
			d, err := nodes[i%2].Decide(t.Context(), "join", p, "unused", "", 0, time.Second)
			if err != nil || d.Action != "waiting" {
				t.Error("duplicate entrant created game", d.Action, err)
			}
		})
	}
	wg.Wait()
	rows, err := nodes[0].Waiting(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	p := Ticket{ID: "different-user", Socket: "other", Location: &game.Location{}}
	d, err := nodes[1].Decide(t.Context(), "join", p, "game", "", 0, time.Second)
	if err != nil || d.Action != "create" || d.Other == nil || d.Other.Socket != rows[0].Socket {
		t.Fatal(d, err)
	}
}

func TestQueueRecoveryOwnershipAndCleanup(t *testing.T) {
	r := miniredis.RunT(t)
	a, b := testNode(t, r), testNode(t, r)
	now := time.Now()
	r.SetTime(now)
	p := Ticket{ID: "player-aa", Socket: "first", Location: &game.Location{Country: "Canada"}}
	step := func(node *Node, op, want string) Ticket {
		t.Helper()
		d, err := node.Decide(t.Context(), op, p, "round-"+p.Socket, "", 2*time.Second, 5*time.Second)
		if err != nil || d.Action != want {
			t.Fatalf("%s got %s %v, want %s", op, d.Action, err, want)
		}
		return d.Ticket
	}
	original := step(a, "join", "waiting")
	step(a, "disconnect", "left")
	p.Socket = "second"
	p.Location = nil
	r.SetTime(now.Add(time.Second))
	recovered := step(b, "join", "waiting")
	if recovered.Since != original.Since || recovered.Fallback != original.Fallback || recovered.Location.Country != "Canada" {
		t.Fatal(recovered)
	}
	p.Socket = "first"
	step(a, "leave", "superseded")
	p.Socket = "second"
	r.SetTime(now.Add(3 * time.Second))
	created := step(b, "poll", "create")
	step(a, "resume", "pending")
	if err := b.Publish(t.Context(), created.Game, time.Minute); err != nil {
		t.Fatal(err)
	}
	step(a, "resume", "resume")
	if err := b.Release(created.Game, false, p.ID); err != nil {
		t.Fatal(err)
	}
	p.Location = original.Location
	p.Socket = "third"
	step(a, "join", "waiting")
	b.Release(created.Game, true, p.ID)
	step(a, "poll", "waiting")
	step(a, "disconnect", "left")
	r.FastForward(6 * time.Second)
	p.Location = nil
	step(b, "join", "location_required")
}

func TestOwnerLoss(t *testing.T) {
	r := miniredis.RunT(t)
	a, b := testNode(t, r), testNode(t, r)
	p := Ticket{ID: "player-aa", Socket: "s", Location: &game.Location{}}
	if d, err := a.Decide(t.Context(), "ai", p, "one", "", 0, time.Second); err != nil || d.Action != "create" {
		t.Fatal(d, err)
	}
	if err := a.Publish(t.Context(), "one", time.Minute); err != nil {
		t.Fatal(err)
	}
	r.Del(prefix + "node:" + a.ID)
	if a.heartbeat(context.Background(), "renew") || a.Healthy() {
		t.Fatal("resurrected expired lease")
	}
	if d, err := b.Decide(t.Context(), "join", p, "two", "", 0, time.Second); err != nil || d.Action != "waiting" {
		t.Fatal(d, err)
	}
	r.SetError("ERR offline")
	if _, err := b.Decide(t.Context(), "join", p, "three", "", 0, time.Second); err == nil {
		t.Fatal("admitted during outage")
	}
	r.SetError("")
}

func TestMembershipAndSharedLimits(t *testing.T) {
	r := miniredis.RunT(t)
	a, b := testNode(t, r), testNode(t, r)
	if rogue, err := Open(t.Context(), config.Cluster{RedisURL: "redis://" + r.Addr(), AdvertiseURL: "http://localhost:3002", Secret: strings.Repeat("y", 32)}); err == nil {
		rogue.Close()
		t.Fatal("mismatched cluster joined")
	}
	if !b.Accept("rooms", a.Token(b.ID, "rooms")) || b.Accept("seat", a.Token(b.ID, "rooms")) || b.Accept("rooms", a.Token(a.ID, "rooms")) {
		t.Fatal("peer credentials not scoped")
	}
	if !a.AllowLookup(t.Context()) || b.AllowLookup(t.Context()) {
		t.Fatal("public geocoder limit was local")
	}
	r.FastForward(time.Second)
	if !b.AllowLookup(t.Context()) {
		t.Fatal("limit never expired")
	}
	r.Set(prefix+"node:"+a.ID, "tampered http://invalid.example")
	if _, err := b.Address(t.Context(), a.ID); err == nil {
		t.Fatal("accepted altered address")
	}
	a.Close()
	members, err := b.Members(t.Context())
	if err != nil || len(members) != 1 || members[0] != b.ID {
		t.Fatal(members, err)
	}
}

func TestExpiredReservation(t *testing.T) {
	r := miniredis.RunT(t)
	a, b := testNode(t, r), testNode(t, r)
	p := Ticket{ID: "player-aa", Socket: "a", Location: &game.Location{Country: "Canada"}}
	q := Ticket{ID: "player-bb", Socket: "b", Location: &game.Location{Country: "Canada"}}
	if d, err := a.Decide(t.Context(), "join", p, "one", "", 0, time.Second); err != nil || d.Action != "waiting" {
		t.Fatal(d, err)
	}
	if d, err := b.Decide(t.Context(), "join", q, "two", "", 0, time.Second); err != nil || d.Action != "create" {
		t.Fatal(d, err)
	}
	r.FastForward(7 * time.Second)
	if b.Publish(t.Context(), "two", time.Minute) == nil {
		t.Fatal("late publish resurrected a reservation")
	}
	if d, err := a.Decide(t.Context(), "join", p, "three", "", 0, time.Second); err != nil || d.Action != "waiting" {
		t.Fatal(d, err)
	}
}
