// Package geo resolves committed map guesses. Scores and round deadlines
// never depend on a provider response.
package geo

import (
	"container/list"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

const maxPending = 32

type Place struct {
	Label       string `json:"label"`
	City        string `json:"city,omitempty"`
	Region      string `json:"region,omitempty"`
	Country     string `json:"country,omitempty"`
	CountryCode string `json:"countryCode,omitempty"`
}

// Lookup is a shared, single-assignment result. The channel close publishes
// the immutable label to all interested seats and to history.
type Lookup struct {
	done  chan struct{}
	place *Place
}

func (l *Lookup) Done() <-chan struct{} { return l.done }

func (l *Lookup) Result() (string, *Place) {
	if l != nil {
		select {
		case <-l.done:
			if l.place != nil {
				return "resolved", l.place
			}
		default:
			return "pending", nil
		}
	}
	return "unavailable", nil
}

type cell struct{ lat, lng int }
type cached struct {
	key     cell
	result  *Lookup
	expires time.Time
}

type Resolver struct {
	allow                       func(context.Context) bool
	key, endpoint, agent        string
	timeout, positive, negative time.Duration
	grid, maxDistance           float64
	maxEntries                  int
	client                      *http.Client
	ctx                         context.Context
	cancel                      context.CancelFunc
	wg                          sync.WaitGroup
	mu                          sync.Mutex
	next, last                  time.Time
	pending                     map[cell]*Lookup
	cache                       map[cell]*list.Element
	lru                         list.List
}

func New(getenv func(string) string) *Resolver {
	return NewWithLimit(getenv, nil)
}

// NewWithLimit coordinates the public Nominatim limit across replicas.
func NewWithLimit(getenv func(string) string, allow func(context.Context) bool) *Resolver {
	get := func(name string) string { return strings.TrimSpace(getenv(name)) }
	if strings.EqualFold(get("GEOCODING_ENABLED"), "false") {
		return nil
	}
	number := func(name string, fallback, lo, hi float64) float64 {
		n, err := strconv.ParseFloat(get(name), 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return fallback
		}
		return min(hi, max(lo, n))
	}
	ms := func(name string, def, lo, hi float64) time.Duration {
		return time.Duration(number(name, def, lo, hi)) * time.Millisecond
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = maxPending
	ctx, cancel := context.WithCancel(context.Background())
	r := &Resolver{
		allow: allow,
		ctx:   ctx, cancel: cancel,
		key: get("GEOAPIFY_API_KEY"), endpoint: get("GEOCODING_BASE_URL"), agent: get("GEOCODING_USER_AGENT"),
		timeout:     ms("GEOCODING_TIMEOUT_MS", 2500, 100, 15000),
		positive:    ms("GEOCODING_CACHE_TTL_MS", 2592000000, 1000, 31536000000),
		negative:    ms("GEOCODING_UNAVAILABLE_CACHE_TTL_MS", 86400000, 1000, 2592000000),
		grid:        number("GEOCODING_CACHE_GRID_DEGREES", .01, .001, 1),
		maxDistance: number("GEOCODING_MAX_RESULT_DISTANCE_KM", 100, 1, 1000),
		maxEntries:  int(number("GEOCODING_CACHE_MAX_ENTRIES", 500, 1, 10000)),
		pending:     make(map[cell]*Lookup), cache: make(map[cell]*list.Element),
		client: &http.Client{
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if r.agent == "" {
		r.agent = "GeoTuring/0.1 (+https://geoturing.com)"
	}
	if r.endpoint == "" {
		r.endpoint = "https://nominatim.openstreetmap.org/reverse"
		if r.key != "" {
			r.endpoint = "https://api.geoapify.com/v1/geocode/reverse"
		}
	}
	return r
}

func (r *Resolver) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.cancel()
	r.mu.Unlock()
	r.wg.Wait()
	r.client.CloseIdleConnections()
}

// Start coalesces guesses in the same grid cell. Only the cache key is
// rounded. The request uses the original pin, never a player's IP location.
func (r *Resolver) Start(pin game.Pin) *Lookup {
	if r == nil || !pin.Valid() {
		return nil
	}
	key := cell{int(math.Floor(pin.Lat/r.grid + .5)), int(math.Floor(pin.Lng/r.grid + .5))}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil {
		return nil
	}
	now := time.Now()
	if el := r.cache[key]; el != nil {
		c := el.Value.(cached)
		if c.expires.After(now) {
			r.lru.MoveToFront(el)
			return c.result
		}
		r.lru.Remove(el)
		delete(r.cache, key)
	}
	if l := r.pending[key]; l != nil {
		return l
	}
	if len(r.pending) >= maxPending {
		return nil
	}
	at := now
	if r.key == "" {
		if r.next.After(now) {
			at = r.next
		}
		if at.Sub(now) >= r.timeout {
			return nil
		}
		r.next = at.Add(time.Second)
	}
	l := &Lookup{done: make(chan struct{})}
	r.pending[key] = l
	r.wg.Go(func() {
		ctx, cancel := context.WithDeadline(r.ctx, now.Add(r.timeout))
		defer cancel()
		var p *Place
		var valid bool
		if r.key != "" || (r.wait(ctx, at) && (r.allow == nil || r.allow(ctx))) {
			p, valid = r.fetch(ctx, pin)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.pending, key)
		if valid {
			ttl := r.positive
			if p == nil {
				ttl = r.negative
			}
			r.cache[key] = r.lru.PushFront(cached{key, l, time.Now().Add(ttl)})
			if r.lru.Len() > r.maxEntries {
				old := r.lru.Back()
				delete(r.cache, old.Value.(cached).key)
				r.lru.Remove(old)
			}
		}
		l.place = p
		close(l.done)
	})
	return l
}

// Respect actual start times as well as reservations after a delayed wakeup.
func (r *Resolver) wait(ctx context.Context, at time.Time) bool {
	for {
		if d := time.Until(at); d > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(d):
			}
		}
		r.mu.Lock()
		at = r.last.Add(time.Second)
		now := time.Now()
		if !now.Before(at) {
			r.last = now
			r.mu.Unlock()
			return ctx.Err() == nil
		}
		r.mu.Unlock()
	}
}

// The bool distinguishes cacheable water/no-result responses from transient
// failures. Do not log request URLs, which include pins and possibly a key.
func (r *Resolver) fetch(ctx context.Context, pin game.Pin) (*Place, bool) {
	u, err := url.Parse(r.endpoint)
	if err != nil {
		return nil, false
	}
	q := u.Query()
	q.Set("lat", strconv.FormatFloat(pin.Lat, 'f', -1, 64))
	q.Set("lon", strconv.FormatFloat(pin.Lng, 'f', -1, 64))
	if r.key != "" {
		q.Set("format", "json")
		q.Set("apiKey", r.key)
	} else {
		q.Set("format", "jsonv2")
		q.Set("zoom", "10")
		q.Set("addressdetails", "1")
		q.Set("layer", "address")
		q.Set("accept-language", "en")
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("User-Agent", r.agent)
	req.Header.Set("Accept", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false
	}
	const limit = 1 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var data map[string]any
	if err != nil || len(b) > limit || json.Unmarshal(b, &data) != nil || data == nil {
		return nil, false
	}
	return parse(data, pin, r.maxDistance, r.key != "")
}
