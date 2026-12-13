package ai

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/httpserver"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/realtime"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

// Use the browser dependency, socket server, session owner, typing timers and
// OpenRouter request builder together. Only the external HTTP call is replaced.
func TestBrowserClientOpenRouter(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, node, "-e", "require.resolve('socket.io-client')")
	probe.Dir = "../../../frontend"
	if probe.Run() != nil {
		t.Skip("install frontend dependencies to run Socket.IO integration test")
	}

	var mu sync.Mutex
	var persona, key string
	var chats, guesses, outages int
	cfg := testSettings(t)
	cfg.maxContext = 3
	cfg.wpm, cfg.deviation = 95, 0
	tr := transport(func(req *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(req.Body)
		var body request
		if err != nil || json.Unmarshal(raw, &body) != nil || len(body.Messages) == 0 {
			t.Error("invalid model or payload")
			return response(400, ""), nil
		}
		for _, private := range []string{"player-provider", "private-id-", "43.7", "-79.3", "43.66", "-79.35"} {
			if strings.Contains(string(raw), private) {
				t.Error("unexpected player metadata in request")
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if body.Model == cfg.models["Gemini"] {
			outages++
			return response(429, "private provider error"), nil
		}
		if body.Model != cfg.models["Claude"] {
			t.Error("unexpected model")
		}
		if body.Session == "" {
			guesses++
			if len(body.Messages) != 2 || body.Messages[0].Content != cfg.guessPrompt ||
				strings.Count(body.Messages[1].Content, "\n") != 5 || !strings.Contains(body.Messages[1].Content, "THEM: Hello 2") {
				t.Error("verdict did not use the final three messages")
			}
			return content(`{"verdict":"human","reason":"Local details"}`), nil
		}
		system := body.Messages[0].Content
		profile := strings.TrimSuffix(strings.TrimSuffix(system, "start"), "answer")
		if chats == 0 {
			persona, key = profile, body.Session
		}
		chats++
		if key != body.Session || persona != profile || len(body.Messages) > 1+cfg.maxContext {
			t.Error("conversation identity or context changed")
		}
		return content("  hi  "), nil
	})
	pool := start(cfg, slog.Default(), tr)
	defer pool.Close()
	m, err := session.NewManager(10, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	const origin = "http://localhost:5173"
	s := realtime.New(origin, 4, m, pool.Options(), true)
	t.Setenv("ADMIN_URL", "test-console")
	t.Setenv("ADMIN_PASSWORD", "fixture")
	cfgHTTP, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfgHTTP.FrontendOrigin = origin
	h := httptest.NewServer(httpserver.New(cfgHTTP, s, nil).Handler)
	defer h.Close()
	defer s.Close()
	cmd := exec.CommandContext(ctx, node, "../realtime/testdata/browser.cjs", h.URL, origin, "provider")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("client failed: %v\n%s", err, out)
	}
	t.Log(string(out))
	mu.Lock()
	defer mu.Unlock()
	// If the AI went first the game can start its third turn before the
	// human lock reaches the server. The lock must supersede that work.
	if chats < 2 || chats > 3 || guesses != 1 || outages != 1 {
		t.Fatalf("chat calls %d, guess calls %d, outage calls %d", chats, guesses, outages)
	}
}
