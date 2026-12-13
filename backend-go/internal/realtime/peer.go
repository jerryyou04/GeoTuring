package realtime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/cluster"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

const peerPath = "/socket.io/cluster/"
const peerAuth = "X-GeoTuring-Peer"

var gameIDPattern = regexp.MustCompile("^[a-f0-9]{32}$")
var peerHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Only the owner runs the game, the timers and the recorder. A remote seat
// uses an ordered, full-duplex private connection. The gateway retains the
// browser's transport and public socket ID across the handoff.
func (s *Server) servePeer(w http.ResponseWriter, r *http.Request) {
	action := strings.TrimPrefix(r.URL.Path, peerPath)
	if !s.node.Accept(action, r.Header.Get(peerAuth)) {
		http.NotFound(w, r)
		return
	}
	switch action {
	case "seat":
		id, player, match := r.Header.Get("X-Socket"), r.Header.Get("X-Player"), r.Header.Get("X-Game")
		if !gameIDPattern.MatchString(id) || !gameIDPattern.MatchString(match) || !playerPattern.MatchString(player) {
			http.NotFound(w, r)
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ws.SetReadLimit(4 * maxPayload)
		c := s.registerSocket(ws, id, game.PlayerID(player))
		if c == nil {
			ws.CloseNow()
			return
		}
		defer s.wg.Done()
		defer c.cancel()
		c.input.Lock()
		s.attachHere(c, match, r.Header.Get("X-Initial") == "true")
		c.input.Unlock()
		for {
			kind, data, err := ws.Read(c.ctx)
			if err != nil || kind != websocket.MessageText || !c.receive(string(data)) {
				return
			}
		}
	case "rooms":
		if !s.monitor {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(s.AdminSnapshot())
	case "poll":
		s.mu.Lock()
		c := s.clients[r.URL.Query().Get("sid")]
		s.mu.Unlock()
		if c == nil || c.ws != nil {
			http.Error(w, "unknown session", 400)
			return
		}
		c.poll(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (c *client) connectOwner(ctx context.Context, t cluster.Ticket, initial bool) error {
	n := c.server.node
	addr, err := n.Address(ctx, t.Owner)
	if err != nil {
		return err
	}
	headers := http.Header{}
	headers.Set(peerAuth, n.Token(t.Owner, "seat"))
	headers.Set("X-Player", string(c.player))
	headers.Set("X-Socket", c.id)
	headers.Set("X-Game", t.Game)
	headers.Set("X-Initial", strconv.FormatBool(initial))
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(addr, "http")+peerPath+"seat", &websocket.DialOptions{HTTPHeader: headers, HTTPClient: peerHTTP})
	if err != nil {
		return err
	}
	ws.SetReadLimit(8 << 20)
	c.link = ws
	c.server.wg.Go(func() { c.readOwner(ws) })
	return nil
}

// input serializes link replacement with delivery. In particular a late
// packet from an old game must never disconnect a new one.
func (c *client) unlink() {
	if ws := c.link; ws != nil {
		c.link = nil
		ws.CloseNow()
	}
}

func (c *client) readOwner(ws *websocket.Conn) {
	for {
		kind, b, err := ws.Read(c.ctx)
		c.input.Lock()
		if ws != c.link {
			c.input.Unlock()
			return
		}
		if err != nil || kind != websocket.MessageText {
			c.cancel()
			c.input.Unlock()
			return
		}
		packet := string(b)
		if packet == "1" {
			c.unlink()
			c.input.Unlock()
			return
		}
		if packet == "2" {
			c.writeOwner([]byte("3"))
		} else {
			replaced := strings.HasPrefix(packet, `42["session:superseded",`)
			if replaced {
				c.superseded.Store(true)
			}
			c.offer(packet)
			if replaced || strings.HasPrefix(packet, `42["session:resume_failed",`) {
				c.unlink()
				c.input.Unlock()
				return
			}
		}
		c.input.Unlock()
	}
}

func (c *client) writeOwner(b []byte) {
	ctx, cancel := context.WithTimeout(c.ctx, writeTimeout)
	defer cancel()
	if err := c.link.Write(ctx, websocket.MessageText, b); err != nil {
		c.cancel()
	}
}

func (c *client) forwardCommand(name, id string, p payload) {
	data, err := json.Marshal([]any{name, p})
	if err != nil {
		c.cancel()
		return
	}
	c.writeOwner(append([]byte("42"+id), data...))
}

// A polling GET and POST may arrive at different replicas. Only proxy a
// single validated poll to a registered node. No browser headers, arbitrary
// paths or credentials cross the private hop.
func (s *Server) forwardPoll(w http.ResponseWriter, r *http.Request, owner string) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	sid := r.URL.Query().Get("sid")
	if len(sid) != 57 || !gameIDPattern.MatchString(sid[25:]) {
		http.Error(w, "unknown session", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 14*time.Second)
	defer cancel()
	addr, err := s.node.Address(ctx, owner)
	if err != nil {
		http.Error(w, "unknown session", 400)
		return
	}
	var body io.Reader
	if r.Method == http.MethodPost {
		body = http.MaxBytesReader(w, r.Body, maxPayload)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, addr+peerPath+"poll?sid="+url.QueryEscape(sid), body)
	if err != nil {
		http.Error(w, "unavailable", 503)
		return
	}
	req.Header.Set(peerAuth, s.node.Token(owner, "poll"))
	res, err := peerHTTP.Do(req)
	if err != nil {
		http.Error(w, "unavailable", 503)
		return
	}
	defer res.Body.Close()
	w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}
