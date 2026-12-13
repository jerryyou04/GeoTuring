package main

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/realtime"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

func TestNearestRank(t *testing.T) {
	var xs []time.Duration
	for i := 100; i > 0; i-- {
		xs = append(xs, time.Duration(i)*time.Millisecond)
	}
	if got := summarize(xs); got != (quantiles{100, 50, 95, 99, 100}) {
		t.Fatalf("unexpected percentiles %+v", got)
	}
	if got := summarize([]time.Duration{4500 * time.Nanosecond}); got != (quantiles{1, 0.005, 0.005, 0.005, 0.005}) {
		t.Fatalf("unexpected singleton %+v", got)
	}
	if got := summarize(nil); got != (quantiles{}) {
		t.Fatalf("unexpected empty result %+v", got)
	}
}

func TestLocalRound(t *testing.T) {
	m, err := session.NewManager(8, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	sockets := realtime.New(origin, 32, m, realtime.AIOptions{}, false)
	defer sockets.Close()
	h := httptest.NewServer(sockets)
	defer h.Close()
	batch, err := wave(t.Context(), []string{h.URL}, settings{Target: "go", Messages: 6, ReconnectEvery: 2}, 1, 4)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int{"connect": 8, "queue": 8, "ack": 24, "turn": 24, "reconnect": 2, "lock": 4, "reveal": 4} {
		if got := len(batch.times[key]); got != want {
			t.Errorf("%s: %d samples, want %d", key, got, want)
		}
	}
}
