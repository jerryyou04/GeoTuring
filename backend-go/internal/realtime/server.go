// Package realtime connects GeoTuring's JSON Socket.IO clients to session
// owners. Each connection has an ordered input path and a bounded output queue.
package realtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

const (
	maxPayload   = 16 << 10
	pingInterval = 10 * time.Second
	pingTimeout  = 15 * time.Second
	writeTimeout = 5 * time.Second
)

type Server struct {
	origin   string
	limit    int
	sessions *session.Manager
	rules    game.Rules
	ai       AIOptions
	monitor  bool

	mu      sync.Mutex
	clients map[string]*client
	rooms   map[string]*room
	queue   matchQueue
	done    chan struct{}
	wg      sync.WaitGroup
}

// New accepts an optional AI work queue. A nil channel means human matches
// only. A worker must keep the channel open until Close returns.
// Set monitor only when the admin console is configured.
func New(origin string, limit int, m *session.Manager, ai AIOptions, monitor bool) *Server {
	s := &Server{
		monitor: monitor,
		origin:  origin, limit: limit, sessions: m, rules: game.DefaultRules(), ai: ai,
		clients: make(map[string]*client), rooms: make(map[string]*room), done: make(chan struct{}),
		queue: newMatchQueue(limit),
	}
	s.rules.AIGuessEnabled = ai.GuessEnabled
	s.wg.Add(1)
	go s.runQueue()
	return s
}

func randomID() string {
	var buf [16]byte
	rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}

// Close stops accepting new clients and waits for both transports and room
// pumps. HTTP shutdown alone does not close upgraded WebSockets.
func (s *Server) Close() {
	s.mu.Lock()
	select {
	case <-s.done:
	default:
		close(s.done)
		s.queue.clear()
		for _, c := range s.clients {
			c.cancel()
		}
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/socket.io/" && r.URL.Path != "/socket.io" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Origin")
	if origin := r.Header.Get("Origin"); origin != "" {
		if s.origin != "*" && origin != s.origin {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", s.origin)
	}
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	q := r.URL.Query()
	transport, sid := q.Get("transport"), q.Get("sid")
	if q.Get("EIO") != "4" || (transport != "polling" && transport != "websocket") {
		http.Error(w, "unsupported transport or version", http.StatusBadRequest)
		return
	}
	if sid != "" {
		s.mu.Lock()
		c := s.clients[sid]
		s.mu.Unlock()
		if transport != "polling" || c == nil || c.ws != nil {
			http.Error(w, "unknown session", http.StatusBadRequest)
			return
		}
		c.poll(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusBadRequest)
		return
	}
	var ws *websocket.Conn
	if transport == "websocket" {
		// The exact Origin check above applies to both transports, including
		// polling requests after the handshake.
		var err error
		ws, err = websocket.Accept(w, r, &websocket.AcceptOptions{
			OriginPatterns: []string{s.origin}, InsecureSkipVerify: s.origin == "*",
		})
		if err != nil {
			return
		}
		ws.SetReadLimit(maxPayload)
	}
	c := s.register(ws)
	if c == nil {
		if ws != nil {
			ws.CloseNow()
		} else {
			http.Error(w, "server busy", http.StatusServiceUnavailable)
		}
		return
	}
	if ws == nil {
		writePoll(w, c.openPacket())
		return
	}
	defer s.wg.Done()
	defer c.cancel()
	for {
		kind, data, err := ws.Read(c.ctx)
		if err != nil || kind != websocket.MessageText || !c.receive(string(data)) {
			return
		}
	}
}

type client struct {
	server     *Server
	sid        string // private Engine.IO transport ID
	id         string // public socket ID
	ws         *websocket.Conn
	ctx        context.Context
	cancel     context.CancelFunc
	out        chan string
	pong       chan struct{}
	polling    atomic.Bool
	input      sync.Mutex
	connected  atomic.Bool
	player     game.PlayerID // bound once, under input
	current    atomic.Pointer[room]
	superseded atomic.Bool
}

func (s *Server) register(ws *websocket.Conn) *client {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.done:
		return nil
	default:
	}
	if len(s.clients) >= s.limit {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &client{server: s, sid: randomID(), id: randomID(), ws: ws, ctx: ctx, cancel: cancel, out: make(chan string, 64), pong: make(chan struct{}, 1)}
	s.clients[c.sid] = c
	if ws != nil {
		s.wg.Add(1) // WebSocket reader in ServeHTTP
		c.out <- c.openPacket()
	}
	s.wg.Add(1)
	go c.run()
	return c
}

func (c *client) remove() {
	c.cancel()
	if c.ws != nil {
		c.ws.CloseNow()
	}
	c.input.Lock()
	defer c.input.Unlock()
	s := c.server
	s.mu.Lock()
	delete(s.clients, c.sid)
	s.queue.disconnect(c, time.Now())
	s.mu.Unlock()
	if r := c.current.Load(); r != nil {
		r.detach(c)
	}
}

func (c *client) offer(packet string) {
	select {
	case c.out <- packet:
	default:
		// A reconnect can recover a coherent snapshot. Never drop just one
		// transition or let a stalled writer block the opponent.
		c.cancel()
	}
}

func (c *client) run() {
	defer c.server.wg.Done()
	defer c.remove()
	var output <-chan string
	if c.ws != nil {
		output = c.out
	}
	timer := time.NewTimer(pingInterval)
	defer timer.Stop()
	pending := false
	for {
		select {
		case <-c.ctx.Done():
			return
		case packet := <-output:
			ctx, cancel := context.WithTimeout(c.ctx, writeTimeout)
			err := c.ws.Write(ctx, websocket.MessageText, []byte(packet))
			cancel()
			if err != nil {
				return
			}
		case <-timer.C:
			if pending || !c.connected.Load() {
				return
			}
			c.offer("2")
			pending = true
			timer.Reset(pingTimeout)
		case <-c.pong:
			if pending {
				pending = false
				timer.Reset(pingInterval)
			}
		}
	}
}
