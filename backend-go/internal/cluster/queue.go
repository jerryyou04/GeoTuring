package cluster

import (
	"context"
	_ "embed"
	"encoding/json"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/redis/go-redis/v9"
)

type Ticket struct {
	ID            game.PlayerID
	Socket, Owner string
	Location      *game.Location `json:",omitempty"`
	Since         int64
	Fallback      int64  `json:",omitempty"`
	Game          string `json:",omitempty"`
	Held          bool   `json:",omitempty"`
	Stale         bool   `json:",omitempty"`
}

type Decision struct {
	Action string
	Ticket Ticket
	Other  *Ticket
}

//go:embed queue.lua
var queueLua string
var decide = redis.NewScript(queueLua)

func (n *Node) Decide(ctx context.Context, op string, t Ticket, gameID, requested string, delay, grace time.Duration) (Decision, error) {
	if !n.Healthy() {
		return Decision{}, ErrUnavailable
	}
	t.Owner = n.ID
	raw, err := json.Marshal(t)
	if err != nil {
		return Decision{}, err
	}
	b, err := decide.Run(ctx, n.db, []string{prefix}, op, raw, gameID, requested, delay.Milliseconds(), grace.Milliseconds()).Text()
	var d Decision
	if err != nil || json.Unmarshal([]byte(b), &d) != nil {
		return Decision{}, ErrUnavailable
	}
	return d, nil
}

var publish = redis.NewScript(`
if redis.call('get',KEYS[1])~='pending' or redis.call('exists',KEYS[2])==0 then return 0 end
redis.call('set',KEYS[1],ARGV[1],'PX',ARGV[2])
return 1`)

func (n *Node) Publish(ctx context.Context, id string, retention time.Duration) error {
	ttl := int64(300000) + retention.Milliseconds()
	ok, err := publish.Run(ctx, n.db, []string{prefix + "game:" + id, prefix + "node:" + n.ID}, n.ID, ttl).Int()
	if err != nil || ok != 1 {
		return ErrUnavailable
	}
	return nil
}

// A retained result stays addressable by game ID after players can requeue.
// Cleanup from an older game must never release a newer match or queue slot.
var release = redis.NewScript(`
for i=2,#KEYS do
 local raw=redis.call('get',KEYS[i])
 if raw and cjson.decode(raw).Game==ARGV[1] then redis.call('del',KEYS[i]) end
end
if ARGV[2]=='remove' then redis.call('del',KEYS[1]) end
return 1`)

func (n *Node) Release(id string, remove bool, players ...game.PlayerID) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	keys := []string{prefix + "game:" + id}
	for _, p := range players {
		keys = append(keys, prefix+"player:"+string(p))
	}
	op := "retain"
	if remove {
		op = "remove"
	}
	return release.Run(ctx, n.db, keys, id, op).Err()
}

func (n *Node) Waiting(ctx context.Context) ([]Ticket, error) {
	ids, err := n.db.ZRange(ctx, prefix+"held", 0, -1).Result()
	if err != nil {
		return nil, err
	}
	if active, err := n.db.Get(ctx, prefix+"waiting").Result(); err == nil {
		ids = append(ids, active)
	} else if err != redis.Nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	for i, id := range ids {
		ids[i] = prefix + "player:" + id
	}
	rows, err := n.db.MGet(ctx, ids...).Result()
	if err != nil {
		return nil, err
	}
	out := make([]Ticket, 0, len(ids))
	for _, row := range rows {
		raw, ok := row.(string)
		if !ok {
			continue
		}
		var t Ticket
		if json.Unmarshal([]byte(raw), &t) == nil && t.Game == "" && t.Location != nil {
			out = append(out, t)
		}
	}
	return out, nil
}
