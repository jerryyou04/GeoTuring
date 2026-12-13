package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Speak the same small Engine.IO 4 / Socket.IO subset as the web client.
// Each socket has one reader. Wait for both turn updates before sending
// again, so a fast ACK cannot mask a slow or missing delivery.
type player struct {
	id, base, game string
	conn           *websocket.Conn
}
type message struct{ ID, ClientMessageID, Text, Author string }

// Turn and lock events carry a plain status string in the same field.
func (m *message) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '"' {
		return nil
	}
	type chat message
	return json.Unmarshal(raw, (*chat)(m))
}

type event struct {
	SessionID, CurrentTurn, RequestID, Code string
	OK, CorrectIdentity, OpponentPending    bool
	Message                                 message
	Messages                                []message
	Counts                                  struct{ Player, Partner int }
	DistanceKM                              *int
	OpponentGuess                           *struct{ IdentityGuess, ModelFamilyGuess string }
	Score                                   struct{ Round struct{ Earned float64 } }
}

type samples struct {
	mu    sync.Mutex
	times map[string][]time.Duration
	cross int
}

func (m *samples) record(k string, t time.Time) {
	d := time.Since(t)
	m.mu.Lock()
	m.times[k] = append(m.times[k], d)
	m.mu.Unlock()
}

func (p *player) write(ctx context.Context, b string) error {
	return p.conn.Write(ctx, websocket.MessageText, []byte(b))
}
func (p *player) send(ctx context.Context, ack, name string, data map[string]any) error {
	if p.game != "" {
		data["sessionId"] = p.game
	}
	b, err := json.Marshal([]any{name, data})
	if err != nil {
		return err
	}
	return p.write(ctx, "42"+ack+string(b))
}

func (p *player) read(ctx context.Context) (string, error) {
	for {
		kind, b, err := p.conn.Read(ctx)
		if err != nil {
			return "", err
		}
		if kind != websocket.MessageText {
			return "", fmt.Errorf("unexpected binary packet")
		}
		if string(b) != "2" {
			return string(b), nil
		}
		if err := p.write(ctx, "3"); err != nil {
			return "", err
		}
	}
}
func (p *player) expect(ctx context.Context, want string) (event, error) {
	var e event
	for {
		raw, err := p.read(ctx)
		if err != nil {
			return e, fmt.Errorf("waiting for %s: %w", want, err)
		}
		var parts []json.RawMessage
		i := strings.IndexByte(raw, '[')
		if i < 2 || json.Unmarshal([]byte(raw[i:]), &parts) != nil {
			return e, fmt.Errorf("invalid packet while waiting for %s", want)
		}
		name := raw[:i]
		if name == "42" && len(parts) == 2 {
			if err := json.Unmarshal(parts[0], &name); err != nil {
				return e, err
			}
			parts = parts[1:]
		}
		if name == "queue:status" || name == "guess:place" {
			continue
		}
		if len(parts) != 1 || json.Unmarshal(parts[0], &e) != nil {
			return e, fmt.Errorf("invalid %s payload", name)
		}
		if name != want {
			return e, fmt.Errorf("expected %s, got %s (%s)", want, name, e.Code)
		}
		if p.game != "" && e.SessionID != p.game {
			return e, fmt.Errorf("%s belongs to another round", name)
		}
		return e, nil
	}
}

func (p *player) connect(ctx context.Context) error {
	url := "ws" + strings.TrimPrefix(p.base, "http") + "/socket.io/?EIO=4&transport=websocket"
	ws, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {origin}}})
	if err != nil {
		return err
	}
	p.conn = ws
	ws.SetReadLimit(1 << 20)
	if b, err := p.read(ctx); err != nil || !strings.HasPrefix(b, "0{") {
		return fmt.Errorf("bad Engine.IO handshake (%v)", err)
	}
	if err := p.write(ctx, "40"); err != nil {
		return err
	}
	if b, err := p.read(ctx); err != nil || !strings.HasPrefix(b, "40{") {
		return fmt.Errorf("bad Socket.IO handshake (%v)", err)
	}
	// The connected event has no game ID, even on a replacement transport.
	game := p.game
	p.game = ""
	_, err = p.expect(ctx, "connected")
	p.game = game
	return err
}
func (p *player) close() {
	if p.conn != nil {
		p.conn.CloseNow()
	}
}

func parallel(ctx context.Context, n, limit int, f func(context.Context, int) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var once sync.Once
	var first error
	jobs := make(chan int, n)
	for i := range n {
		jobs <- i
	}
	close(jobs)
	for range min(limit, n) {
		wg.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				if err := f(ctx, i); err != nil {
					once.Do(func() { first = fmt.Errorf("worker %d: %w", i, err); cancel() })
					return
				}
			}
		})
	}
	wg.Wait()
	if first != nil {
		return first
	}
	return ctx.Err()
}

var location = map[string]any{"lat": 43.7, "lng": -79.3, "country": "Canada", "region": "Ontario"}

func wave(parent context.Context, bases []string, cfg settings, index, games int) (*samples, error) {
	ctx, cancel := context.WithTimeout(parent, 45*time.Second+time.Duration(cfg.PaceMS*cfg.Messages)*time.Millisecond)
	defer cancel()
	m := &samples{times: make(map[string][]time.Duration)}
	players := make([]player, 2*games)
	defer func() {
		for i := range players {
			players[i].close()
		}
	}()
	if err := parallel(ctx, len(players), 32, func(ctx context.Context, i int) error {
		p := &players[i]
		p.id, p.base = fmt.Sprintf("load-%04d-%05d", index, i), bases[i%len(bases)]
		start := time.Now()
		if err := p.connect(ctx); err != nil {
			return err
		}
		m.record("connect", start)
		return nil
	}); err != nil {
		return nil, err
	}
	// Let the production matchmaker choose pairs. Never assume adjacent joins
	// or matching goroutine scheduling across different servers.
	if err := parallel(ctx, len(players), len(players), func(ctx context.Context, i int) error {
		p := &players[i]
		start := time.Now()
		if err := p.send(ctx, "", "queue:join", map[string]any{"playerId": p.id, "location": location}); err != nil {
			return err
		}
		e, err := p.expect(ctx, "session:created")
		if err != nil {
			return err
		}
		if e.SessionID == "" {
			return fmt.Errorf("missing session ID")
		}
		p.game = e.SessionID
		m.record("queue", start)
		return nil
	}); err != nil {
		return nil, err
	}
	waiting := map[string]*player{}
	var pairs [][2]*player
	for i := range players {
		p := &players[i]
		if q, seen := waiting[p.game]; seen {
			if q == nil {
				return nil, fmt.Errorf("more than two players assigned to a game")
			}
			pairs = append(pairs, [2]*player{q, p})
			if q.base != p.base {
				m.cross++
			}
			waiting[p.game] = nil
		} else {
			waiting[p.game] = p
		}
	}
	if len(pairs) != games {
		return nil, fmt.Errorf("%d complete pairs, expected %d", len(pairs), games)
	}
	err := parallel(ctx, games, games, func(ctx context.Context, i int) error {
		return play(ctx, m, pairs[i], bases, cfg, i)
	})
	return m, err
}

func play(ctx context.Context, m *samples, pair [2]*player, bases []string, cfg settings, index int) error {
	a, b := pair[0], pair[1]
	first, err := a.expect(ctx, "turn:update")
	if err != nil {
		return err
	}
	second, err := b.expect(ctx, "turn:update")
	if err != nil {
		return err
	}
	if first.CurrentTurn == "partner" {
		a, b = b, a
		first, second = second, first
	}
	if first.CurrentTurn != "player" || second.CurrentTurn != "partner" {
		return fmt.Errorf("inconsistent first turn")
	}
	for i := range cfg.Messages {
		if i == cfg.Messages/2 && cfg.ReconnectEvery > 0 && index%cfg.ReconnectEvery == 0 {
			start := time.Now()
			a.close()
			if len(bases) > 1 {
				if a.base == bases[0] {
					a.base = bases[1]
				} else {
					a.base = bases[0]
				}
			}
			if err := a.connect(ctx); err != nil {
				return err
			}
			if err := a.send(ctx, "", "session:resume", map[string]any{"playerId": a.id}); err != nil {
				return err
			}
			replay, err := a.expect(ctx, "session:resumed")
			if err != nil {
				return err
			}
			if len(replay.Messages) != i {
				return fmt.Errorf("incorrect recovered transcript length")
			}
			for _, msg := range replay.Messages {
				if (msg.Author == "player") != (msg.ClientMessageID != "") {
					return fmt.Errorf("recovery leaked retry ID")
				}
			}
			if err := turn(ctx, a, "player", i); err != nil {
				return err
			}
			m.record("reconnect", start)
			// Node rebroadcasts the current turn to the other seat on resume.
			if cfg.Target == "node" {
				if err := turn(ctx, b, "partner", i); err != nil {
					return err
				}
			}
		}
		if cfg.PaceMS > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(cfg.PaceMS) * time.Millisecond):
			}
		}
		start := time.Now()
		key := fmt.Sprintf("chat-%d", i)
		text := "hello from this side of the world " + key
		if err := a.send(ctx, "1", "chat:message", map[string]any{"text": text, "clientMessageId": key, "requestId": key}); err != nil {
			return err
		}
		ack, err := a.expect(ctx, "431")
		if err != nil {
			return err
		}
		m.record("ack", start)
		if !ack.OK || ack.RequestID != key || ack.Message.ID == "" || ack.Message.ClientMessageID != key || ack.Message.Text != text {
			return fmt.Errorf("invalid sender acknowledgement")
		}
		if err := turn(ctx, a, "partner", i+1); err != nil {
			return err
		}
		msg, err := b.expect(ctx, "partner:message")
		if err != nil {
			return err
		}
		if msg.Message.ID != ack.Message.ID || msg.Message.ClientMessageID != "" || msg.Message.Text != text {
			return fmt.Errorf("partner delivery mismatch")
		}
		if err := turn(ctx, b, "player", i+1); err != nil {
			return err
		}
		m.record("turn", start)
		a, b = b, a
	}
	start := time.Now()
	if err := a.send(ctx, "", "round:lock", map[string]any{}); err != nil {
		return err
	}
	if _, err := a.expect(ctx, "round:locked"); err != nil {
		return err
	}
	if _, err := b.expect(ctx, "round:locked"); err != nil {
		return err
	}
	m.record("lock", start)
	start = time.Now()
	if err := a.send(ctx, "", "guess:submit", map[string]any{"identityGuess": "Human", "locationGuess": location}); err != nil {
		return err
	}
	early, err := a.expect(ctx, "session:result")
	if err != nil {
		return err
	}
	if !early.OpponentPending || early.OpponentGuess != nil || !early.CorrectIdentity || early.DistanceKM == nil || *early.DistanceKM != 0 || early.Score.Round.Earned != 1 {
		return fmt.Errorf("incorrect score or premature opponent reveal")
	}
	if err := b.send(ctx, "", "guess:submit", map[string]any{"identityGuess": "AI", "modelFamilyGuess": "Claude"}); err != nil {
		return err
	}
	last, err := b.expect(ctx, "session:result")
	if err != nil {
		return err
	}
	fill, err := a.expect(ctx, "opponent:guess")
	if err != nil {
		return err
	}
	if last.OpponentPending || last.CorrectIdentity || last.OpponentGuess == nil || last.OpponentGuess.IdentityGuess != "Human" || fill.OpponentGuess == nil || fill.OpponentGuess.ModelFamilyGuess != "Claude" {
		return fmt.Errorf("wrong final result")
	}
	m.record("reveal", start)
	return nil
}

func turn(ctx context.Context, p *player, want string, n int) error {
	e, err := p.expect(ctx, "turn:update")
	if err != nil {
		return err
	}
	if e.CurrentTurn != want || e.Counts.Player+e.Counts.Partner != n {
		return fmt.Errorf("expected %s turn after %d messages", want, n)
	}
	return nil
}
