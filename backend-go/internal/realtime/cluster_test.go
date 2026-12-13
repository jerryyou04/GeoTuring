package realtime

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/cluster"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/httpserver"
)

func replica(t *testing.T, r *miniredis.Miniredis, s *Server) string {
	t.Helper()
	h := httptest.NewUnstartedServer(nil)
	t.Setenv("ADMIN_URL", "test-console")
	t.Setenv("ADMIN_PASSWORD", "fixture")
	t.Setenv("CLUSTER_ADVERTISE_URL", "http://"+h.Listener.Addr().String())
	t.Setenv("CLUSTER_REDIS_URL", "redis://"+r.Addr())
	t.Setenv("CLUSTER_SECRET", strings.Repeat("x", 32))
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.FrontendOrigin = origin
	n, err := cluster.Open(t.Context(), cfg.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	s.Join(n, time.Minute)
	h.Config.Handler = httpserver.New(cfg, s, nil).Handler
	h.Start()
	t.Cleanup(func() { s.Close(); h.Close(); n.Close() })
	return h.URL
}

func TestClusterBrowser(t *testing.T) {
	r := miniredis.RunT(t)
	a, b := testServer(t, 16), testServer(t, 16)
	left, right := replica(t, r, a), replica(t, r, b)
	driveBrowser(t, "cluster", left, right)
	if a.sessions.Len() != 1 || b.sessions.Len() != 1 {
		t.Fatal("round executed on multiple servers")
	}
}

func TestClusterPollRouting(t *testing.T) {
	r := miniredis.RunT(t)
	a, b := testServer(t, 8), testServer(t, 8)
	left, right := replica(t, r, a), replica(t, r, b)
	request := func(method, url, body string, status int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", origin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("status %d, %s %v", resp.StatusCode, raw, err)
		}
		return string(raw)
	}
	for _, action := range []string{"rooms", "seat", "poll"} {
		request("GET", left+peerPath+action, "", 404)
	}
	const polling = "/socket.io/?EIO=4&transport=polling"
	raw := request("GET", left+polling, "", 200)
	var hello struct{ SID string }
	if err := json.Unmarshal([]byte(raw[1:]), &hello); err != nil {
		t.Fatal(err)
	}
	at := right + polling + "&sid=" + hello.SID
	request("POST", at, "40", 200)
	if got := request("GET", at, "", 200); !strings.Contains(got, `"connected"`) {
		t.Fatal(got)
	}
	request("POST", left+polling+"&sid="+hello.SID, `421["clock:sync",{}]`, 200)
	if got := request("GET", at, "", 200); !strings.HasPrefix(got, "431[") {
		t.Fatal(got)
	}
	request("POST", at, "41", 200)
}

func TestClusterFallback(t *testing.T) {
	r := miniredis.RunT(t)
	left, right := replica(t, r, scriptedServer(t)), replica(t, r, scriptedServer(t))
	driveBrowser(t, "fallback", left, right)
}

func TestClusterReleaseAfterOutage(t *testing.T) {
	r := miniredis.RunT(t)
	s := testServer(t, 4)
	replica(t, r, s)
	p := cluster.Ticket{ID: "player-aa", Socket: "a", Location: &game.Location{Country: "Canada"}}
	if d, err := s.node.Decide(t.Context(), "ai", p, "match", "", 0, time.Second); err != nil || d.Action != "create" {
		t.Fatal(d, err)
	}
	if err := s.node.Publish(t.Context(), "match", time.Minute); err != nil {
		t.Fatal(err)
	}
	r.SetError("ERR offline")
	s.releaseRoute("match", false, []game.PlayerID{p.ID})
	r.SetError("")
	for until := time.Now().Add(4 * time.Second); time.Now().Before(until); {
		d, err := s.node.Decide(t.Context(), "resume", p, "", "", 0, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if d.Action == "not_found" {
			retained, err := s.node.Decide(t.Context(), "resume", p, "", "match", 0, time.Second)
			if err != nil || retained.Action != "resume" {
				t.Fatal("lost retained game")
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("player remained bound to a finished game")
}
