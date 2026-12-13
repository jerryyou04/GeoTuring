// Package cluster coordinates placement only. Game commands, transcripts and
// timers stay with one Go owner for the lifetime of a round.
package cluster

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
	"github.com/redis/go-redis/v9"
)

const (
	prefix     = "gt9:"
	lease      = 15 * time.Second
	renewEvery = 3 * time.Second
)

var ErrUnavailable = errors.New("cluster unavailable")

type Node struct {
	ID     string
	db     *redis.Client
	secret []byte
	record string
	until  atomic.Pointer[time.Time]
	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
}

// A boot ID never survives a process restart, even on the same host. A late
// heartbeat cannot take back an expired lease.
var register = redis.NewScript(`
local now=tonumber(redis.call('time')[1])
local key=KEYS[1]..'node:'..ARGV[1]
local group=KEYS[1]..'group'
local signature=redis.call('get',group)
if signature and signature~=ARGV[5] then return 0 end
if ARGV[4]=='renew' and redis.call('get',key)~=ARGV[2] then return 0 end
redis.call('set',group,ARGV[5],'EX',ARGV[3])
redis.call('set',key,ARGV[2],'EX',ARGV[3])
redis.call('zadd',KEYS[1]..'members',now+ARGV[3],ARGV[1])
redis.call('zremrangebyscore',KEYS[1]..'members','-inf',now)
return 1`)

func Open(ctx context.Context, c config.Cluster) (*Node, error) {
	if c.RedisURL == "" {
		return nil, nil
	}
	opts, err := redis.ParseURL(c.RedisURL)
	if err != nil {
		return nil, errors.New("invalid CLUSTER_REDIS_URL")
	}
	opts.MaxRetries = -1
	opts.DialTimeout, opts.ReadTimeout, opts.WriteTimeout = time.Second, time.Second, time.Second
	opts.ContextTimeoutEnabled = true
	var id [12]byte
	rand.Read(id[:])
	n := &Node{ID: hex.EncodeToString(id[:]), db: redis.NewClient(opts), secret: []byte(c.Secret), done: make(chan struct{}), stop: make(chan struct{})}
	n.record = n.sign("address", n.ID, c.AdvertiseURL) + " " + c.AdvertiseURL
	if !n.heartbeat(ctx, "start") {
		n.db.Close()
		return nil, ErrUnavailable
	}
	go n.run()
	return n, nil
}

func (n *Node) heartbeat(ctx context.Context, op string) bool {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	deadline := time.Now().Add(lease - renewEvery)
	ok, err := register.Run(ctx, n.db, []string{prefix}, n.ID, n.record, int(lease/time.Second), op, n.sign("group")).Int()
	if err != nil {
		return false
	}
	if ok != 1 {
		n.until.Store(nil)
		return false
	}
	n.until.Store(&deadline)
	return true
}

func (n *Node) run() {
	defer close(n.done)
	tick := time.NewTicker(renewEvery)
	defer tick.Stop()
	for {
		select {
		case <-n.stop:
			return
		case <-tick.C:
			if !n.Healthy() {
				return
			}
			if !n.heartbeat(context.Background(), "renew") && !n.Healthy() {
				return
			}
		}
	}
}

func (n *Node) Healthy() bool {
	until := n.until.Load()
	return until != nil && time.Now().Before(*until)
}
func (n *Node) Done() <-chan struct{} { return n.done }

func (n *Node) Close() {
	if n == nil {
		return
	}
	n.once.Do(func() {
		close(n.stop)
		<-n.done
		n.until.Store(nil)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, _ = n.db.TxPipelined(ctx, func(p redis.Pipeliner) error {
			p.Del(ctx, prefix+"node:"+n.ID)
			p.ZRem(ctx, prefix+"members", n.ID)
			return nil
		})
		n.db.Close()
	})
}

func (n *Node) sign(parts ...string) string {
	mac := hmac.New(sha256.New, n.secret)
	mac.Write([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(mac.Sum(nil))
}

// Internal routes authenticate the destination and operation. The secret
// and the tokens are never included in URLs or forwarded from browsers.
func (n *Node) Token(id, action string) string { return n.sign("peer", id, action) }
func (n *Node) Accept(action, token string) bool {
	return n.Healthy() && hmac.Equal([]byte(token), []byte(n.Token(n.ID, action)))
}

func (n *Node) Address(ctx context.Context, id string) (string, error) {
	if len(id) != 24 {
		return "", ErrUnavailable
	}
	record, err := n.db.Get(ctx, prefix+"node:"+id).Result()
	sig, addr, ok := strings.Cut(record, " ")
	if err != nil || !ok || !hmac.Equal([]byte(sig), []byte(n.sign("address", id, addr))) {
		return "", ErrUnavailable
	}
	return addr, nil
}

func (n *Node) Members(ctx context.Context) ([]string, error) {
	return n.db.ZRange(ctx, prefix+"members", 0, -1).Result()
}

// Share the public Nominatim request budget across workers. A busy or
// unavailable coordinator can only suppress a label, never delay a score.
func (n *Node) AllowLookup(ctx context.Context) bool {
	ok, err := n.db.SetNX(ctx, prefix+"geocode", n.ID, time.Second).Result()
	return err == nil && ok
}
