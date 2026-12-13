package realtime

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/geo"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

// Both players pick the same point before the provider answers. Their four
// visible pins should settle from one lookup even after the game completes.
func TestPendingPlaceFailure(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-release:
			w.WriteHeader(503)
		case <-r.Context().Done():
		}
	}))
	defer provider.Close()
	env := map[string]string{"GEOCODING_BASE_URL": provider.URL, "GEOCODING_TIMEOUT_MS": "10000"}
	resolver := geo.New(func(k string) string { return env[k] })
	defer resolver.Close()
	m, err := session.NewManagerWithServices(2, time.Minute, nil, resolver)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := New(origin, 2, m, AIOptions{}, false)
	defer s.Close()
	s.rules.Countdown = 0
	s.rules.MinMessagesPerSide = 1
	a, b := connect(t, s), connect(t, s)
	join(t, a, "player-a")
	join(t, b, "player-b")
	r := a.current.Load()
	if r.admin != nil {
		t.Fatal("monitoring enabled without config")
	}
	match := r.session
	view, err := match.View(t.Context(), a.player)
	if err != nil {
		t.Fatal(err)
	}
	if view.Turn.Owner == game.Partner {
		a, b = b, a
	}
	apply := func(cmd game.Command) {
		t.Helper()
		if err := match.Apply(t.Context(), cmd); err != nil {
			t.Fatal(err)
		}
	}
	apply(game.SendMessage{Player: a.player, ClientID: "a", Text: "hi"})
	apply(game.SendMessage{Player: b.player, ClientID: "b", Text: "hello"})
	apply(game.LockChat{Player: a.player})
	for _, c := range []*client{a, b} {
		apply(game.SubmitGuess{Player: c.player, Guess: game.Guess{Identity: game.Human, Pin: &game.Pin{Lat: 23, Lng: 7}}})
	}
	wait := func(c *client, name string) object {
		t.Helper()
		deadline := time.After(4 * time.Second)
		for {
			select {
			case raw := <-c.out:
				if !strings.HasPrefix(raw, `42["`+name+`",`) {
					continue
				}
				var fields []json.RawMessage
				var data object
				if json.Unmarshal([]byte(raw[2:]), &fields) != nil || len(fields) != 2 || json.Unmarshal(fields[1], &data) != nil {
					t.Fatal(raw)
				}
				return data
			case <-deadline:
				t.Fatalf("waiting for %s", name)
			}
		}
	}
	early := wait(a, "session:result")
	later := wait(a, "opponent:guess")
	final := wait(b, "session:result")
	for _, pin := range []any{early["guess"], later["opponentGuess"], final["guess"], final["opponentGuess"]} {
		if pin.(map[string]any)["locationPlaceStatus"] != "pending" {
			t.Fatal(pin)
		}
	}
	close(release)
	for _, c := range []*client{a, b} {
		want := map[string]bool{"self": true, "opponent": true}
		for range 2 {
			patch := wait(c, "guess:place")
			target := patch["target"].(string)
			if !want[target] || patch["sessionId"] != match.ID() || patch["status"] != "unavailable" || patch["place"] != nil {
				t.Fatal(patch)
			}
			delete(want, target)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("got %d provider calls", calls.Load())
	}
}
