package ai

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/realtime"
)

type Pool struct {
	router router
	logger *slog.Logger
	jobs   chan realtime.AIJob
	wg     sync.WaitGroup
}

// Open returns a nil pool for human-only play when credentials or the chat
// prompt are absent. No requests are made on startup.
func Open(getenv func(string) string, logger *slog.Logger) (*Pool, error) {
	cfg, err := load(getenv)
	if err != nil || cfg.key == "" {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = cfg.concurrency
	transport.MaxIdleConns = cfg.concurrency
	return start(cfg, logger, transport), nil
}

func start(cfg settings, logger *slog.Logger, transport http.RoundTripper) *Pool {
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	p := &Pool{router: router{cfg: cfg, client: client}, logger: logger, jobs: make(chan realtime.AIJob, 2*cfg.concurrency)}
	for range cfg.concurrency {
		p.wg.Go(func() {
			for j := range p.jobs {
				p.handle(j)
			}
		})
	}
	return p
}

func (p *Pool) Options() realtime.AIOptions {
	if p == nil {
		return realtime.AIOptions{}
	}
	cfg := p.router.cfg
	return realtime.AIOptions{Jobs: p.jobs, GuessEnabled: cfg.guessPrompt != "", MaxContextMessages: cfg.maxContext}
}

// Close after the socket server has stopped sending work and canceled games.
func (p *Pool) Close() {
	if p == nil {
		return
	}
	close(p.jobs)
	p.wg.Wait()
	p.router.client.CloseIdleConnections()
}

func (p *Pool) handle(j realtime.AIJob) {
	ctx, cancel := context.WithDeadline(j.Context, j.Deadline)
	defer cancel()
	if ctx.Err() != nil {
		return
	}
	if j.Kind == game.AIGuessRequested {
		answer, err := p.router.guess(ctx, j)
		if err != nil && ctx.Err() == nil {
			p.logger.Warn("AI guess unavailable", "family", j.Model, "error", err)
		}
		p.deliver(j, answer, 0)
		return
	}
	r := rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	cfg := p.router.cfg
	action := decide(j, cfg.triggers, r)
	if action.quiet {
		return
	}
	if action.instead {
		var delay, target time.Duration
		if action.signoff != "" {
			delay, target = cfg.typing(j, action.signoff, false, time.Now(), r)
			j.Report(realtime.AIProgress{State: "typing", Source: "local", Model: "lock-signoff", Text: action.signoff, Delay: delay, Target: target})
		}
		p.deliver(j, game.AILock{Turn: j.Turn, Signoff: action.signoff, After: action.lockAfter}, delay)
		return
	}
	progress := realtime.AIProgress{State: "generating", Source: "openrouter", Model: cfg.models[j.Model]}
	j.Report(progress)
	text, err := p.router.reply(ctx, j)
	if err != nil {
		if ctx.Err() == nil {
			progress.State = "failed"
			j.Report(progress)
			p.logger.Warn("AI reply unavailable", "family", j.Model, "error", err)
			p.deliver(j, game.AIReplyFailed{Turn: j.Turn}, 0)
		}
		return
	}
	progress.Delay, progress.Target = cfg.typing(j, text, action.quick, time.Now(), r)
	progress.State, progress.Text = "typing", text
	j.Report(progress)
	p.deliver(j, game.AIReply{Turn: j.Turn, Text: text, LockAfter: action.lockAfter}, progress.Delay)
}

// A typing delay belongs to the active turn, not to a provider slot. Only one
// reply can be pending per game. Release the transcript before waiting.
func (p *Pool) deliver(j realtime.AIJob, cmd game.Command, delay time.Duration) {
	j.Messages = nil
	submit := func() {
		if j.Context.Err() != nil || !time.Now().Before(j.Deadline) {
			return
		}
		if err := j.Submit(cmd); err != nil && j.Context.Err() == nil {
			p.logger.Warn("AI decision rejected", "family", j.Model, "error", err)
		}
	}
	if delay <= 0 {
		submit()
		return
	}
	p.wg.Go(func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-j.Context.Done():
		case <-timer.C:
			submit()
		}
	})
}
