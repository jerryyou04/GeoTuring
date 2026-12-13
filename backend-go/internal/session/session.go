package session

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/geo"
)

const (
	inboxSize   = 16
	updateLimit = 16
	// At most three autonomous batches can occur without another command:
	// countdown, chat expiry/lock and final guess expiry. Each moves forward
	// one or more phases. Reserve space so a stalled consumer cannot stop time.
	deadlineSlots = 3
)

// Session is a concurrency-safe handle to one particular game. Pass this
// handle to asynchronous work so an old result cannot target a reused ID.
type Session struct {
	id      string
	humans  []game.PlayerID
	places  [2]atomic.Pointer[geo.Lookup]
	inbox   chan request
	updates chan Update
	stop    chan struct{}
	once    sync.Once
	done    chan struct{}
}

// Places follows a stable seat across reconnects. The second slot belongs
// to the AI when there is only one human. Only expose a label alongside a
// guess that the game has already revealed to this player.
type Places struct{ Self, Opponent *geo.Lookup }

func (s *Session) Places(id game.PlayerID) Places {
	if id == s.humans[0] {
		return Places{s.places[0].Load(), s.places[1].Load()}
	}
	if len(s.humans) == 2 && id == s.humans[1] {
		return Places{s.places[1].Load(), s.places[0].Load()}
	}
	return Places{}
}

type request struct {
	ctx    context.Context
	cmd    game.Command
	viewer game.PlayerID
	read   bool
	reply  chan response
}

type response struct {
	view     game.View
	revision uint64
	message  game.Message
	err      error
}

func (s *Session) ID() string            { return s.id }
func (s *Session) Done() <-chan struct{} { return s.done }

// Updates has one internal consumer. It includes timer transitions even when
// there are no requests. Updates remain readable after the owner exits.
func (s *Session) Updates() <-chan Update { return s.updates }

// Apply returns after the owner has accepted or rejected a command. ErrBusy
// means the command did not run. All resulting events go to Updates.
func (s *Session) Apply(ctx context.Context, cmd game.Command) error {
	return s.call(request{ctx: ctx, cmd: cmd}).err
}

// SendMessage returns the authoritative message for this send or retry.
// The transport can acknowledge it before it forwards the next turn update.
func (s *Session) SendMessage(ctx context.Context, cmd game.SendMessage) (game.Message, error) {
	r := s.call(request{ctx: ctx, cmd: cmd})
	return r.message, r.err
}

// View returns a detached reconnect snapshot in the same order as commands.
func (s *Session) View(ctx context.Context, id game.PlayerID) (game.View, error) {
	v, _, err := s.Snapshot(ctx, id)
	return v, err
}

// Snapshot returns the last included update revision. A reconnecting client
// should receive only updates strictly newer than its snapshot.
func (s *Session) Snapshot(ctx context.Context, id game.PlayerID) (game.View, uint64, error) {
	r := s.call(request{ctx: ctx, viewer: id, read: true})
	return r.view, r.revision, r.err
}

func (s *Session) call(req request) response {
	if err := req.ctx.Err(); err != nil {
		return response{err: err}
	}
	select {
	case <-s.done:
		return response{err: ErrClosed}
	default:
	}
	req.reply = make(chan response)
	select {
	case s.inbox <- req:
	case <-s.done:
		return response{err: ErrClosed}
	default:
		return response{err: ErrBusy}
	}
	// Once enqueued, the owner checks cancellation before execution. Wait for
	// a definitive outcome so callers can safely reuse command inputs on return.
	select {
	case r := <-req.reply:
		return r
	case <-s.done:
		return response{err: ErrClosed}
	}
}

// Close discards this session, cancels outstanding work and waits for removal.
func (s *Session) Close() {
	s.once.Do(func() { close(s.stop) })
	<-s.done
}
