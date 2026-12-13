package realtime

import (
	"context"
	"net/http/httptest"
	"os/exec"
	"testing"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/httpserver"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

const origin = "http://localhost:5173"

func testServer(t *testing.T, limit int) *Server {
	return testServerWithAI(t, limit, nil)
}

func testServerWithAI(t *testing.T, limit int, jobs chan<- AIJob) *Server {
	t.Helper()
	m, err := session.NewManager(100, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	s := New(origin, limit, m, AIOptions{Jobs: jobs, GuessEnabled: true}, true)
	t.Cleanup(func() { s.Close(); m.Close() })
	return s
}

func TestBrowserClient(t *testing.T) {
	runBrowserClient(t, testServer(t, 10), "human")
}

func TestBrowserClientFallback(t *testing.T) {
	s := scriptedServer(t)
	runBrowserClient(t, s, "fallback")
}

func scriptedServer(t *testing.T) *Server {
	t.Helper()
	s, jobs := queueServer(t, 6, minWait)
	s.rules.Countdown = 100 * time.Millisecond
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-s.done:
				return
			case j := <-jobs:
				var cmd game.Command = game.AIReply{Turn: j.Turn, Text: "Hello there"}
				if j.Kind == game.AIGuessRequested {
					cmd = game.AIGuess{Guess: game.Guess{Identity: game.Human}, Explanation: "Local details"}
				}
				if err := j.Submit(cmd); err != nil && j.Context.Err() == nil {
					t.Errorf("scripted opponent: %v", err)
				}
			}
		}
	}()
	t.Cleanup(func() { s.Close(); <-stopped })
	return s
}

// Use the application's real Socket.IO dependency and the production HTTP
// routing. No running services or API credentials are required.
func runBrowserClient(t *testing.T, s *Server, scenario string) {
	t.Helper()
	h := httptest.NewServer(httpserver.New(config.Config{FrontendOrigin: origin}, s, nil).Handler)
	defer h.Close()
	defer s.Close()
	driveBrowser(t, scenario, h.URL, h.URL)
}

func driveBrowser(t *testing.T, scenario, url, other string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, node, "-e", "require.resolve('socket.io-client')")
	probe.Dir = "../../../frontend"
	if err := probe.Run(); err != nil {
		t.Skip("install frontend dependencies to run Socket.IO integration test")
	}
	cmd := exec.CommandContext(ctx, node, "testdata/browser.cjs", url, origin, scenario, other)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("client failed: %v\n%s", err, output)
	}
	t.Log(string(output))
}
