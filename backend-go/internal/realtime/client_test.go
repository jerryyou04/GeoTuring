package realtime

import (
	"context"
	"net/http/httptest"
	"os/exec"
	"testing"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/httpserver"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

const origin = "http://localhost:5173"

func testServer(t *testing.T, limit int) *Server {
	t.Helper()
	m, err := session.NewManager(100, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	s := New(origin, limit, m)
	t.Cleanup(func() { s.Close(); m.Close() })
	return s
}

// Use the application's real Socket.IO dependency and the production HTTP
// routing. No running services or API credentials are required.
func TestBrowserClient(t *testing.T) {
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
	s := testServer(t, 10)
	h := httptest.NewServer(httpserver.New(config.Config{FrontendOrigin: origin}, s).Handler)
	defer h.Close()
	defer s.Close()
	cmd := exec.CommandContext(ctx, node, "testdata/browser.cjs", h.URL, origin)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("client failed: %v\n%s", err, output)
	}
	t.Log(string(output))
}
