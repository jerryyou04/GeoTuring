package store

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestLateReplicaScore(t *testing.T) {
	r := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: r.Addr()})
	defer c.Close()
	write := func(values ...any) {
		t.Helper()
		if err := publishScores.Run(t.Context(), c, []string{gamesKey, readsKey}, values...).Err(); err != nil {
			t.Fatal(err)
		}
	}
	write("a", 10, 6, "b", 3, 2)
	write("a", 9, 5, "b", 4, 3)
	if n, _ := r.ZScore(gamesKey, "a"); n != 10 || r.HGet(readsKey, "a") != "6" {
		t.Fatal("older snapshot won")
	}
	if n, _ := r.ZScore(gamesKey, "b"); n != 4 || r.HGet(readsKey, "b") != "3" {
		t.Fatal("new result ignored")
	}
}
