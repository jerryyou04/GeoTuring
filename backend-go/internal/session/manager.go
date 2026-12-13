// Package session owns active games in a single process. A Manager indexes
// sessions, but only the individual game goroutines ever touch their engines.
package session

import (
	"errors"
	"sync"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/geo"
)

var (
	ErrClosed    = errors.New("session: closed")
	ErrDuplicate = errors.New("session: game ID already registered")
	ErrPlaying   = errors.New("session: player already active")
	ErrCapacity  = errors.New("session: capacity reached")
	ErrBusy      = errors.New("session: queue full")
)

type Manager struct {
	recorder  Recorder
	geo       *geo.Resolver
	mu        sync.RWMutex
	games     map[string]*Session
	active    map[game.PlayerID]*Session
	limit     int
	retention time.Duration
	shutdown  chan struct{}
	owners    sync.WaitGroup
}

// Recorder reserves space before admission so a completed round can be
// handed off without waiting on storage. Both calls must be nonblocking.
// Finish receives an empty round if the game aborted or stopped early.
type Recorder interface {
	Reserve() bool
	Finish(Round)
}

type Round struct {
	PlayedAt time.Time
	Players  []PlayerResult
}

type PlayerResult struct {
	Player game.PlayerID
	View   game.View
	Places Places
}

// NewManager bounds the total number of live and retained games. Retention
// gives a disconnected player time to recover a result using the game ID.
func NewManager(limit int, retention time.Duration) (*Manager, error) {
	return NewManagerWithRecorder(limit, retention, nil)
}

func NewManagerWithRecorder(limit int, retention time.Duration, recorder Recorder) (*Manager, error) {
	return NewManagerWithServices(limit, retention, recorder, nil)
}

func NewManagerWithServices(limit int, retention time.Duration, recorder Recorder, resolver *geo.Resolver) (*Manager, error) {
	if limit < 1 || retention <= 0 {
		return nil, errors.New("session: capacity and retention must be positive")
	}
	return &Manager{
		recorder: recorder,
		geo:      resolver,
		games:    make(map[string]*Session), active: make(map[game.PlayerID]*Session),
		limit: limit, retention: retention, shutdown: make(chan struct{}),
	}, nil
}

func (m *Manager) Create(setup game.Setup) (*Session, error) {
	g, err := game.New(setup, time.Now())
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	select {
	case <-m.shutdown:
		return nil, ErrClosed
	default:
	}
	if m.games[setup.ID] != nil {
		return nil, ErrDuplicate
	}
	humans := make([]game.PlayerID, 0, len(setup.Players))
	for _, p := range setup.Players {
		if p.Kind != game.Human {
			continue
		}
		if m.active[p.ID] != nil {
			return nil, ErrPlaying
		}
		humans = append(humans, p.ID)
	}
	if len(m.games) >= m.limit || (m.recorder != nil && !m.recorder.Reserve()) {
		return nil, ErrCapacity
	}
	s := &Session{
		id: setup.ID, humans: humans, inbox: make(chan request, inboxSize),
		updates: make(chan Update, updateLimit+deadlineSlots),
		stop:    make(chan struct{}), done: make(chan struct{}),
	}
	m.games[s.id] = s
	for _, id := range humans {
		m.active[id] = s
	}
	// Admission and Add happen under the same lock that closes admission.
	m.owners.Add(1)
	go m.run(s, g)
	return s, nil
}

// Lookup includes completed games until their retention period expires.
func (m *Manager) Lookup(id string) (*Session, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.games[id]
	return s, ok
}

// Active returns only the player's current match. A retained game does not
// block the player from starting another one.
func (m *Manager) Active(id game.PlayerID) (*Session, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.active[id]
	return s, ok
}

func (m *Manager) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.games)
}

func (m *Manager) release(s *Session, remove bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range s.humans {
		if m.active[id] == s {
			delete(m.active, id)
		}
	}
	if remove {
		delete(m.games, s.id)
	}
}

// Close stops admission, wakes every owner and waits for cleanup. It never
// depends on a consumer draining an update stream.
func (m *Manager) Close() {
	m.mu.Lock()
	select {
	case <-m.shutdown:
	default:
		close(m.shutdown)
	}
	m.mu.Unlock()
	m.owners.Wait()
}
