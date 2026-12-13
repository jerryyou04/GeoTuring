package session

import (
	"context"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

// The owner is private to run. Neither a Session handle nor a retained update
// keeps a reference to the engine after the owner exits.
type owner struct {
	revision uint64
	manager  *Manager
	session  *Session
	engine   *game.Game
	expires  time.Time
	task     game.AITask
	cancel   context.CancelFunc
}

func (m *Manager) run(s *Session, g *game.Game) {
	o := owner{manager: m, session: s, engine: g}
	deadline := g.NextDeadline()
	timer := time.NewTimer(time.Until(deadline))
	defer func() {
		timer.Stop()
		if o.cancel != nil {
			o.cancel()
		}
		if m.recorder != nil && o.expires.IsZero() {
			m.recorder.Finish(Round{})
		}
		m.release(s, true)
		close(s.updates)
		close(s.done)
		m.owners.Done()
	}()

	for {
		var req request
		select {
		case <-m.shutdown:
			return
		case <-s.stop:
			return
		case <-timer.C:
		case req = <-s.inbox:
		}
		// A busy inbox must not starve shutdown or extend a deadline. Check the
		// clock when handling the request, never when its caller entered the queue.
		select {
		case <-m.shutdown:
			return
		case <-s.stop:
			return
		default:
		}
		now := time.Now()
		if !now.Before(deadline) {
			if !o.expires.IsZero() {
				return
			}
			// The clock is read on this goroutine, in monotonic order.
			events, _ := g.AdvanceTime(now)
			o.publish(events)
			if g.Phase() == game.Aborted || (!o.expires.IsZero() && !now.Before(o.expires)) {
				return
			}
		}
		if req.reply != nil {
			req.reply <- o.handle(now, req)
		}
		if g.Phase() == game.Aborted {
			return
		}
		next := o.expires
		if next.IsZero() {
			next = g.NextDeadline()
		}
		if !next.Equal(deadline) {
			timer.Reset(time.Until(next))
			deadline = next
		}
	}
}

func (o *owner) handle(now time.Time, r request) response {
	if err := r.ctx.Err(); err != nil {
		return response{err: err}
	}
	if r.read {
		view, err := o.engine.View(r.viewer)
		return response{view: view, revision: o.revision, err: err}
	}
	if !o.expires.IsZero() {
		return response{err: game.ErrWrongPhase}
	}
	if len(o.session.updates) >= updateLimit {
		return response{err: ErrBusy}
	}
	events, err := o.engine.Apply(now, r.cmd)
	if err == nil && o.manager.geo != nil {
		o.resolveGuess(r.cmd)
	}
	return response{message: o.publish(events), err: err}
}

// Start only after the engine accepts a guess, including an early AI guess
// that does not emit an event until the human submits.
func (o *owner) resolveGuess(cmd game.Command) {
	var g game.Guess
	i := 1
	switch v := cmd.(type) {
	case game.SubmitGuess:
		g = v.Guess
		if v.Player == o.session.humans[0] {
			i = 0
		}
	case game.AIGuess:
		if v.Failed {
			return
		}
		g = v.Guess
	default:
		return
	}
	if g.Identity == game.Human && g.Pin != nil {
		o.session.places[i].Store(o.manager.geo.Start(*g.Pin))
	}
}

// publish also returns the sender's copy, if any, for an acknowledgement.
func (o *owner) publish(events []game.Event) game.Message {
	// Always reconcile the task. A scheduled AI lock or an early AI guess can
	// settle work without emitting any player-facing events.
	work := o.syncAI()
	if len(events) == 0 {
		return game.Message{}
	}
	if o.engine.Phase() == game.Completed {
		at := events[len(events)-1].At
		o.expires = at.Add(o.manager.retention)
		if rec := o.manager.recorder; rec != nil {
			// Capture both settled views while the owner still owns the engine.
			// Neither socket attachment nor result retention is required.
			round := Round{PlayedAt: at, Players: make([]PlayerResult, len(o.session.humans))}
			for i, id := range o.session.humans {
				v, _ := o.engine.View(id)
				round.Players[i] = PlayerResult{Player: id, View: v, Places: o.session.Places(id)}
			}
			rec.Finish(round)
		}
	}
	// A consumer may immediately requeue a player upon seeing a terminal
	// event, before the owner has had a chance to run deferred cleanup.
	if o.engine.Phase() == game.Completed || o.engine.Phase() == game.Aborted {
		o.manager.release(o.session, false)
	}
	o.revision++
	update := Update{
		Revision: o.revision,
		Events:   events, Phase: o.engine.Phase(), AI: work,
		Deliveries: make([]Delivery, 0, len(o.session.humans)),
	}
	var receipt game.Message
	for _, id := range o.session.humans {
		if d, ok := deliveryFor(o.engine, id, events); ok {
			if d.Message != nil && d.Message.Author == game.Self {
				receipt = *d.Message
			}
			update.Deliveries = append(update.Deliveries, d)
		}
	}
	// Only this goroutine writes. handle reserves deadlineSlots before any
	// mutating command, so even an absent consumer cannot block the owner.
	o.session.updates <- update
	return receipt
}

func (o *owner) syncAI() *AIWork {
	task := o.engine.PendingAI()
	if task == o.task {
		return nil
	}
	if o.cancel != nil {
		o.cancel()
		o.cancel = nil
	}
	o.task = task
	if task.Kind == "" {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	o.cancel = cancel
	return &AIWork{AITask: task, Context: ctx}
}
