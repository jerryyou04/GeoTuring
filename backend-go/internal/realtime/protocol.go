package realtime

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

// GeoTuring uses Engine.IO 4 with Socket.IO's default namespace, JSON
// events and numeric acknowledgement IDs. A connection stays on its
// original transport. No binary attachments or transport upgrades.
type object map[string]any

func (c *client) openPacket() string {
	data, _ := json.Marshal(object{"sid": c.sid, "upgrades": []string{}, "pingInterval": pingInterval.Milliseconds(), "pingTimeout": pingTimeout.Milliseconds(), "maxPayload": maxPayload})
	return "0" + string(data)
}

func writePoll(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
	io.WriteString(w, body)
}

func (c *client) poll(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if !c.polling.CompareAndSwap(false, true) {
			http.Error(w, "poll already pending", http.StatusBadRequest)
			return
		}
		defer c.polling.Store(false)
		select {
		case <-c.ctx.Done():
			writePoll(w, "1")
		case <-r.Context().Done():
		case <-time.After(12 * time.Second):
			writePoll(w, "6")
		case first := <-c.out:
			var payload strings.Builder
			payload.WriteString(first)
			// The GET is the sole reader. Batch only frames already queued.
			for range len(c.out) {
				payload.WriteByte(0x1e)
				payload.WriteString(<-c.out)
			}
			writePoll(w, payload.String())
		}
	case http.MethodPost:
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPayload))
		if err != nil {
			http.Error(w, "invalid payload", http.StatusRequestEntityTooLarge)
			c.cancel()
			return
		}
		if !c.receive(string(body)) {
			http.Error(w, "bad packet", http.StatusBadRequest)
			c.cancel()
			return
		}
		writePoll(w, "ok")
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (c *client) emit(event string, payload object) {
	c.sendJSON("42", []any{event, payload})
}

func (c *client) ack(id string, payload object) {
	if id != "" {
		c.sendJSON("43"+id, []any{payload})
	}
}

func (c *client) sendJSON(prefix string, data []any) {
	encoded, err := json.Marshal(data)
	if err != nil {
		c.cancel()
		return
	}
	c.offer(prefix + string(encoded))
}

func (c *client) receive(body string) bool {
	if !c.receiving.CompareAndSwap(false, true) {
		return false
	}
	defer c.receiving.Store(false)
	c.input.Lock()
	defer c.input.Unlock()
	if c.ctx.Err() != nil || !utf8.ValidString(body) {
		return false
	}
	frames := strings.Split(body, "\x1e")
	if len(frames) > 64 || (c.ws != nil && len(frames) != 1) {
		return false
	}
	for _, frame := range frames {
		switch {
		case frame == "1" || frame == "41":
			c.cancel()
			return true
		case frame == "3":
			select {
			case c.pong <- struct{}{}:
			default:
			}
		case strings.HasPrefix(frame, "40"):
			if (len(frame) > 2 && (frame[2] != '{' || !json.Valid([]byte(frame[2:])))) || !c.connected.CompareAndSwap(false, true) {
				return false
			}
			data, _ := json.Marshal(object{"sid": c.id})
			c.offer("40" + string(data))
			c.emit("connected", object{"socketId": c.id})
		case strings.HasPrefix(frame, "42") && c.connected.Load():
			name, id, payload, ok := decodeEvent(frame[2:])
			if !ok {
				return false
			}
			c.handle(name, id, payload)
		default:
			return false
		}
		if c.ctx.Err() != nil {
			return false
		}
	}
	return true
}

type coordinates struct {
	Lat     *float64
	Lng     *float64
	Country string
	Region  string
}

func (v *coordinates) pin() *game.Pin {
	if v == nil || v.Lat == nil || v.Lng == nil {
		return nil
	}
	return &game.Pin{Lat: *v.Lat, Lng: *v.Lng}
}

// Only the fields consumed by the application are accepted as inputs. The
// peer's bound player ID determines who authored a command.
type payload struct {
	PlayerID         game.PlayerID
	SessionID        string
	Location         *coordinates
	ModelFamily      game.ModelFamily
	ClientMessageID  string
	RequestID        string
	Text             string
	IdentityGuess    game.Identity
	LocationGuess    *coordinates
	ModelFamilyGuess game.ModelFamily
}

func decodeEvent(raw string) (name, id string, p payload, ok bool) {
	i := 0
	for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
		i++
	}
	if i > 16 || i == len(raw) || raw[i] != '[' || (i > 1 && raw[0] == '0') {
		return
	}
	var args []json.RawMessage
	if json.Unmarshal([]byte(raw[i:]), &args) != nil || len(args) < 1 || len(args) > 2 || json.Unmarshal(args[0], &name) != nil || name == "" {
		return
	}
	if len(args) == 2 && json.Unmarshal(args[1], &p) != nil {
		return
	}
	p.SessionID = strings.TrimSpace(p.SessionID)
	p.RequestID = strings.TrimSpace(p.RequestID)
	p.ClientMessageID = strings.TrimSpace(p.ClientMessageID)
	return name, raw[:i], p, true
}

func (c *client) handle(name, id string, p payload) {
	if c.server.node != nil && !c.server.node.Healthy() {
		c.cancel()
		return
	}
	switch name {
	case "clock:sync":
		c.ack(id, object{"serverNow": time.Now().UnixMilli()})
	case "queue:join", "queue:test_ai", "session:resume":
		if !c.peer {
			c.server.enter(c, p, name)
		}
	case "queue:leave":
		if c.server.node != nil {
			if c.watching {
				c.arrive("leave", payload{})
			}
			return
		}
		c.server.leave(c)
	case "chat:message", "round:lock", "guess:submit":
		if c.link != nil {
			c.forwardCommand(name, id, p)
			return
		}
		r := c.current.Load()
		if r == nil || p.SessionID != r.session.ID() {
			c.reject(name, id, p, "session_unavailable", "This chat is no longer active.")
			return
		}
		r.command(c, name, id, p)
	}
}

func (c *client) reject(name, ackID string, p payload, code, message string) {
	if name == "chat:message" {
		c.ack(ackID, object{"ok": false, "sessionId": p.SessionID, "requestId": p.RequestID, "code": code, "error": message})
		c.emit("chat:error", object{"sessionId": p.SessionID, "clientMessageId": p.ClientMessageID, "requestId": p.RequestID, "code": code, "message": message})
	} else {
		c.emit("guess:error", object{"sessionId": p.SessionID, "code": code, "message": message})
	}
}
