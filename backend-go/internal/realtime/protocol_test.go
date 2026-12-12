package realtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
)

const pollPath = "/socket.io/?EIO=4&transport=polling"

func request(s *Server, method, path, from, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Origin", from)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestPollingHandshakeAndLimits(t *testing.T) {
	s := testServer(t, 1)
	for _, tc := range []struct {
		method, path, from string
		status             int
	}{
		{"OPTIONS", pollPath, origin, 204},
		{"GET", pollPath, "https://other.example", 403},
		{"GET", "/socket.io/?EIO=4&transport=websocket", "https://other.example", 403},
		{"GET", "/socket.io/?EIO=3&transport=polling", origin, 400},
		{"GET", "/socket.io/?EIO=4&transport=unknown", origin, 400},
		{"GET", pollPath + "&sid=unknown", origin, 400},
		{"POST", pollPath, origin, 400},
	} {
		w := request(s, tc.method, tc.path, tc.from, "")
		if w.Code != tc.status {
			t.Fatalf("%s %s: got %d", tc.method, tc.path, w.Code)
		}
		if tc.method == "OPTIONS" && !strings.Contains(w.Header().Get("Access-Control-Allow-Methods"), "POST") {
			t.Fatal("polling POST unavailable")
		}
	}
	opened := request(s, "GET", pollPath, origin, "")
	if opened.Code != 200 || opened.Header().Get("Access-Control-Allow-Origin") != origin || !strings.HasPrefix(opened.Body.String(), "0") {
		t.Fatal("missing handshake or CORS header")
	}
	var hello struct {
		SID                                   string
		Upgrades                              []string
		MaxPayload, PingInterval, PingTimeout int
	}
	if err := json.Unmarshal(opened.Body.Bytes()[1:], &hello); err != nil || hello.SID == "" || len(hello.Upgrades) > 0 || hello.MaxPayload != maxPayload || hello.PingInterval == 0 || hello.PingTimeout == 0 {
		t.Fatalf("bad open packet: %+v %v", hello, err)
	}
	path := pollPath + "&sid=" + hello.SID
	if w := request(s, "GET", pollPath, origin, ""); w.Code != 503 {
		t.Fatal("connection limit ignored")
	}
	if w := request(s, "POST", path, "https://other.example", "40"); w.Code != 403 {
		t.Fatal("wrong origin accepted on established transport")
	}
	if w := request(s, "POST", path, origin, "40\x1e420[\"clock:sync\",{}]"); w.Code != 200 || w.Body.String() != "ok" {
		t.Fatal("batch rejected")
	}
	data := request(s, "GET", path, origin, "").Body.String()
	frames := strings.Split(data, "\x1e")
	if len(frames) != 3 || !strings.HasPrefix(frames[0], "40{") || !strings.HasPrefix(frames[1], "42[\"connected\"") || !strings.HasPrefix(frames[2], "430[") || strings.Contains(data, hello.SID) {
		t.Fatalf("wrong response: %q", data)
	}
	if w := request(s, "POST", path, origin, strings.Repeat("x", maxPayload+1)); w.Code != 413 {
		t.Fatal("oversized payload accepted")
	}
}

func TestProtocolRejectsMalformedPackets(t *testing.T) {
	s := testServer(t, 64)
	for _, body := range []string{"", "0", "40", "40/secret,{}", "42/secret,[\"queue:join\"]", "42[]", "42[7]", "42[\"bad\",2]", "42[\"extra\",{},{}]", "42-1[\"x\"]", "4201[\"x\"]", "42" + strings.Repeat("1", 17) + "[\"x\"]", "45binary", "\xff", strings.Repeat("3\x1e", 65) + "3"} {
		c := s.register(nil)
		if !c.receive("40") || c.receive(body) {
			t.Fatalf("unexpectedly accepted %q", body)
		}
		c.cancel()
	}
	c := s.register(nil)
	if c.receive("42[\"clock:sync\",{}]") {
		t.Fatal("event before namespace connection")
	}
}

func TestHeartbeatAndStalledClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServer(t, 4)
		defer s.Close()
		a, b := s.register(nil), s.register(nil)
		if !a.receive("40") || !b.receive("40") {
			t.Fatal("connection failed")
		}
		for _, c := range []*client{a, b} {
			<-c.out
			<-c.out
		}
		time.Sleep(pingInterval)
		synctest.Wait()
		if <-a.out != "2" || <-b.out != "2" || !b.receive("3") {
			t.Fatal("bad heartbeat")
		}
		synctest.Wait()
		time.Sleep(pingTimeout)
		synctest.Wait()
		if a.ctx.Err() == nil || b.ctx.Err() != nil {
			t.Fatal("heartbeat did not isolate stalled client")
		}
		for range cap(b.out) + 1 {
			b.offer("data")
		}
		synctest.Wait()
		if b.ctx.Err() == nil || len(s.clients) != 0 {
			t.Fatal("blocked writer retained a connection")
		}
	})
}

func TestShutdownClosesUpgradedSocketsAndPendingPolls(t *testing.T) {
	s := testServer(t, 4)
	h := httptest.NewServer(s)
	defer h.Close()
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.URL, "http")+"/socket.io/?EIO=4&transport=websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}
	c := s.register(nil)
	pollDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { pollDone <- request(s, http.MethodGet, pollPath+"&sid="+c.sid, origin, "") }()
	for !c.polling.Load() {
		if ctx.Err() != nil {
			t.Fatal("poll never started")
		}
		time.Sleep(time.Millisecond)
	}
	if w := request(s, "GET", pollPath+"&sid="+c.sid, origin, ""); w.Code != 400 {
		t.Fatal("second outstanding poll accepted")
	}
	s.Close()
	if w := <-pollDone; w.Body.String() != "1" {
		t.Fatal("poll failed to terminate")
	}
	if _, _, err := conn.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("socket did not close: %v", err)
	}
	if len(s.clients) != 0 || s.register(nil) != nil {
		t.Fatal("shutdown left or admitted clients")
	}
}

func FuzzDecodeEvent(f *testing.F) {
	for _, raw := range []string{"0[\"clock:sync\",{}]", "[\"queue:leave\"]", "12[\"chat:message\",{\"text\":\"hi\"}]", "[", "a", "1[]"} {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > maxPayload {
			t.Skip()
		}
		name, id, _, ok := decodeEvent(raw)
		if ok && (name == "" || len(id) > 16 || !json.Valid([]byte(raw[len(id):]))) {
			t.Fatalf("bad parse: %q", raw)
		}
	})
}
