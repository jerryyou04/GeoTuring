package store

import (
	"context"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	gamesKey = "lb:games"
	readsKey = "lb:read"
	namesKey = "lb:names"
)

// Each process publishes absolute counts, including after startup or
// a Redis outage. Duplicate inserts and uncertain commits cannot inflate
// rankings. Display names live in their own hash and survive reseeding.
func (s *Store) refresh(ctx context.Context) {
	defer close(s.synced)
	full := true
	var ids []string
	for ctx.Err() == nil {
		if full || len(ids) > 0 {
			if err := s.syncScores(ctx, ids); err != nil {
				s.logger.Warn("leaderboard sync failed, retrying from PostgreSQL")
				full, ids = true, nil
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
					continue
				}
			}
		}
		batch, ok := <-s.updates
		if !ok {
			return
		}
		ids = batch
		for len(ids) < 512 && len(s.updates) > 0 {
			ids = append(ids, (<-s.updates)...)
		}
		full = s.reseed.Swap(false)
		if full {
			ids = nil
		}
	}
}

// Game history is append-only. An older PostgreSQL snapshot from a slower
// replica must not undo a newer game's count or its associated accuracy.
var publishScores = redis.NewScript(`
for i=1,#ARGV,3 do
 local id=ARGV[i]
 local count=redis.call('zscore',KEYS[1],id)
 if not count or tonumber(count)<=tonumber(ARGV[i+1]) then
  redis.call('zadd',KEYS[1],ARGV[i+1],id)
  redis.call('hset',KEYS[2],id,ARGV[i+2])
 end
end
return 1`)

func (s *Store) syncScores(ctx context.Context, ids []string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	sql := "SELECT player_id, count(*), sum(read_earned)::bigint FROM game_history"
	var args []any
	if len(ids) > 0 {
		sql += " WHERE player_id=ANY($1)"
		args = append(args, ids)
	}
	rows, err := s.db.Query(ctx, sql+" GROUP BY player_id", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	scores := make([]any, 0, 3*256)
	flush := func() error {
		if len(scores) == 0 {
			return nil
		}
		err := publishScores.Run(ctx, s.cache, []string{gamesKey, readsKey}, scores...).Err()
		scores = scores[:0]
		return err
	}
	for rows.Next() {
		var id string
		var games, sum int64
		if err := rows.Scan(&id, &games, &sum); err != nil {
			return err
		}
		scores = append(scores, id, games, sum)
		if len(scores) == cap(scores) {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return flush()
}

type Leader struct {
	Rank         int64   `json:"rank"`
	Name         string  `json:"name"`
	Games        int64   `json:"games"`
	ReadAccuracy float64 `json:"readAccuracy"`
}

type Page struct {
	Enabled    bool     `json:"enabled"`
	Total      int64    `json:"total"`
	Page       int64    `json:"page"`
	PageSize   int64    `json:"pageSize"`
	TotalPages int64    `json:"totalPages"`
	Players    []Leader `json:"players"`
}

func (s *Store) Leaderboard(ctx context.Context, page, size int64) (Page, error) {
	out := Page{Page: max(1, page), PageSize: min(100, max(1, size)), Players: []Leader{}}
	if !s.LeaderboardEnabled() {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	total, err := s.cache.ZCard(ctx, gamesKey).Result()
	if err != nil {
		return out, err
	}
	out.Enabled = true
	out.Total = total
	out.TotalPages = (total + out.PageSize - 1) / out.PageSize
	out.Page = min(out.Page, max(1, out.TotalPages))
	if total == 0 {
		return out, nil
	}
	offset := (out.Page - 1) * out.PageSize
	scores, err := s.cache.ZRevRangeWithScores(ctx, gamesKey, offset, offset+out.PageSize-1).Result()
	if err != nil || len(scores) == 0 {
		return out, err
	}
	ids := make([]string, len(scores))
	for i, z := range scores {
		ids[i] = z.Member.(string)
	}
	pipe := s.cache.Pipeline()
	names := pipe.HMGet(ctx, namesKey, ids...)
	reads := pipe.HMGet(ctx, readsKey, ids...)
	if _, err := pipe.Exec(ctx); err != nil {
		return out, err
	}
	for i, z := range scores {
		name, _ := names.Val()[i].(string)
		if name == "" {
			name = "Player-" + ids[i][:min(4, len(ids[i]))]
		}
		entry := Leader{Rank: offset + int64(i) + 1, Name: name, Games: int64(z.Score)}
		if entry.Games > 0 {
			raw, _ := reads.Val()[i].(string)
			sum, _ := strconv.ParseInt(raw, 10, 64)
			entry.ReadAccuracy = float64(sum) / z.Score
		}
		out.Players = append(out.Players, entry)
	}
	return out, nil
}

func DisplayName(raw string) string { return short(raw, 20) }

func (s *Store) SetName(ctx context.Context, id, name string) error {
	if !s.LeaderboardEnabled() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return s.cache.HSet(ctx, namesKey, id, name).Err()
}
