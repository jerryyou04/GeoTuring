// Package store persists settled rounds in PostgreSQL and maintains the
// optional Redis leaderboard used by GeoTuring's browser and Node server.
package store

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/geo"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
	"github.com/redis/go-redis/v9"
)

//go:embed schema.sql
var schema string

type Store struct {
	db      *pgxpool.Pool
	cache   *redis.Client
	logger  *slog.Logger
	slots   chan struct{}
	rounds  chan session.Round
	labels  sync.WaitGroup
	closing chan struct{}
	updates chan []string
	synced  chan struct{}
	reseed  atomic.Bool
	cancel  context.CancelFunc
	done    chan struct{}
}

// Open never uses implicit database credentials to turn on persistence.
// Connection errors can include secrets, so report only the failed step.
func Open(ctx context.Context, getenv func(string) string, limit int, logger *slog.Logger) (*Store, error) {
	s := &Store{logger: logger}
	if url := strings.TrimSpace(getenv("REDIS_URL")); url != "" {
		opts, err := redis.ParseURL(url)
		if err != nil {
			return nil, errors.New("invalid REDIS_URL")
		}
		opts.DialTimeout, opts.ReadTimeout, opts.WriteTimeout = time.Second, time.Second, time.Second
		opts.ContextTimeoutEnabled = true
		opts.MaxRetries = -1
		s.cache = redis.NewClient(opts)
	}
	url := strings.TrimSpace(getenv("DATABASE_URL"))
	if url == "" {
		return s, nil
	}
	if err := s.openPostgres(ctx, url); err != nil {
		if s.cache != nil {
			s.cache.Close()
		}
		return nil, err
	}
	s.slots = make(chan struct{}, limit)
	s.rounds = make(chan session.Round, limit)
	s.closing = make(chan struct{})
	s.done = make(chan struct{})
	// Independent lifetime lets shutdown record the last completed games
	// after the listener stops accepting connections.
	work, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	if s.cache != nil {
		s.updates = make(chan []string, 64)
		s.synced = make(chan struct{})
		go s.refresh(work)
	}
	go s.write(work)
	return s, nil
}

func (s *Store) openPostgres(ctx context.Context, url string) error {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return errors.New("invalid DATABASE_URL")
	}
	cfg.MaxConns = 5
	cfg.MaxConnIdleTime = 30 * time.Second
	cfg.ConnConfig.ConnectTimeout = 8 * time.Second
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return errors.New("cannot initialize PostgreSQL pool")
	}
	// The schema and advisory lock run in one implicit transaction, so two
	// starting Go processes cannot race to create the same table.
	if _, err = db.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('geoturing.game_history'));\n"+schema); err != nil {
		db.Close()
		return errors.New("cannot initialize PostgreSQL game_history schema")
	}
	s.db = db
	return nil
}

func (s *Store) HistoryEnabled() bool     { return s != nil && s.db != nil }
func (s *Store) LeaderboardEnabled() bool { return s != nil && s.cache != nil }

// A configured history writer needs PostgreSQL. The Redis leaderboard can
// catch up after an outage and does not gate game admission.
func (s *Store) Ready(ctx context.Context) bool {
	return !s.HistoryEnabled() || s.db.Ping(ctx) == nil
}

func (s *Store) Recorder() session.Recorder {
	if !s.HistoryEnabled() {
		return nil
	}
	return s
}

// Each admitted game owns exactly one slot until abort or a successful
// commit. Even a full backlog leaves space for every running game to finish.
func (s *Store) Reserve() bool {
	select {
	case s.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *Store) Finish(r session.Round) {
	if len(r.Players) == 0 {
		<-s.slots
		return
	}
	// Both views share the two lookups. Keep the reserved slot, but never
	// hold the game owner or a database connection while waiting for labels.
	places := r.Players[0].Places
	a, _ := places.Self.Result()
	b, _ := places.Opponent.Result()
	if a != "pending" && b != "pending" {
		s.rounds <- r
		return
	}
	s.labels.Go(func() {
		for _, l := range []*geo.Lookup{places.Self, places.Opponent} {
			if l != nil {
				select {
				case <-l.Done():
				case <-s.closing:
				}
			}
		}
		s.rounds <- r
	})
}

func (s *Store) write(ctx context.Context) {
	defer func() {
		if s.updates != nil {
			close(s.updates)
			<-s.synced
		}
		close(s.done)
	}()
	for first := range s.rounds {
		rounds := []session.Round{first}
		for range min(len(s.rounds), 63) {
			rounds = append(rounds, <-s.rounds)
		}
		// SendBatch uses a single implicit transaction. A retry after an
		// uncertain commit is safe because each player/session pair is unique.
		for delay := 250 * time.Millisecond; ; delay = min(5*time.Second, delay*2) {
			if ctx.Err() != nil {
				return
			}
			if err := s.save(ctx, rounds); err == nil {
				break
			}
			s.logger.Warn("history write failed, retrying", "rounds", len(rounds), "delay", delay)
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
		}
		if s.updates != nil {
			ids := make([]string, 0, len(rounds)*2)
			for _, round := range rounds {
				for _, p := range round.Players {
					ids = append(ids, string(p.Player))
				}
			}
			select {
			case s.updates <- ids:
			default:
				// A slow Redis server must never hold PostgreSQL writes up.
				s.reseed.Store(true)
				select {
				case s.updates <- nil:
				default:
				}
			}
		}
		for range rounds {
			<-s.slots
		}
	}
}

func (s *Store) save(ctx context.Context, rounds []session.Round) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var batch pgx.Batch
	for _, round := range rounds {
		for _, p := range round.Players {
			queuePlayer(&batch, round.PlayedAt, p)
		}
	}
	return s.db.SendBatch(ctx, &batch).Close()
}

// Close must follow Manager.Close. No more rounds can arrive, and all
// accepted writes get a bounded window to drain before closing the clients.
func (s *Store) Close(timeout time.Duration) error {
	var err error
	if s.db != nil {
		close(s.closing)
		s.labels.Wait()
		close(s.rounds)
		select {
		case <-s.done:
		case <-time.After(timeout):
			s.cancel()
			<-s.done
			err = fmt.Errorf("storage drain timed out with %d uncommitted rounds", len(s.slots))
		}
		s.cancel()
		s.db.Close()
	}
	if s.cache != nil {
		s.cache.Close()
	}
	return err
}
