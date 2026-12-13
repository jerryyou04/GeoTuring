package ai

import (
	"strings"
	"testing"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/realtime"
)

type rolls []float64

func (r *rolls) Float64() float64   { x := (*r)[0]; *r = (*r)[1:]; return x }
func (*rolls) NormFloat64() float64 { return 0 }
func (*rolls) IntN(int) int         { return 0 }

func TestDecisions(t *testing.T) {
	for _, tt := range []struct {
		name     string
		eligible int
		left     time.Duration
		hostile  bool
		draws    rolls
		want     plan
	}{
		{"early", 0, 60 * time.Second, true, nil, plan{}},
		{"past buffer", 1, sendBuffer, true, nil, plan{}},
		{"normal", 1, 60 * time.Second, false, rolls{.11}, plan{}},
		{"growing", 2, 60 * time.Second, false, rolls{.11, .8, .8}, plan{lockAfter: 2200 * time.Millisecond}},
		{"ceiling", 20, 60 * time.Second, false, rolls{.73}, plan{}},
		{"distracted", 1, 20 * time.Second, false, rolls{.22, .1}, plan{quiet: true}},
		{"signoff", 1, 60 * time.Second, false, rolls{.09, .6, .1, .1}, plan{instead: true, signoff: "gtg", lockAfter: 3500 * time.Millisecond}},
		{"hostile lock", 1, 60 * time.Second, true, rolls{.9, .3, .2}, plan{instead: true, lockAfter: 1100 * time.Millisecond}},
		{"hostile reply", 1, 60 * time.Second, true, rolls{.9, .3, .5}, plan{lockAfter: 1100 * time.Millisecond}},
		{"late lock", 1, 12 * time.Second, false, rolls{.9, .3}, plan{instead: true, lockAfter: 500 * time.Millisecond}},
		{"late timeout", 1, 12 * time.Second, false, rolls{.9, .6}, plan{quiet: true}},
		{"late reply", 1, 12 * time.Second, false, rolls{.9, .9}, plan{quick: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now()
			j := realtime.AIJob{StartedAt: now, ChatEndsAt: now.Add(tt.left), EligibleTurn: tt.eligible}
			j.Messages = []realtime.Line{{Author: game.Human, Text: "RUDE"}, {Author: game.Human, Text: "new"}}
			if tt.hostile {
				j.Messages[1].Text = "so RUDE!"
			}
			if got := decide(j, []string{"rude"}, &tt.draws); got != tt.want {
				t.Fatalf("got %+v want %+v", got, tt.want)
			}
		})
	}
}

func TestTypingBudget(t *testing.T) {
	c := testSettings(t)
	now := time.Now()
	j := realtime.AIJob{StartedAt: now, Deadline: now.Add(25 * time.Second), ChatEndsAt: now.Add(25 * time.Second)}
	for _, tt := range []struct {
		text    string
		elapsed time.Duration
		quick   bool
		want    time.Duration
	}{
		{"a", 0, false, 1250 * time.Millisecond},
		{"😀😀😀", 0, false, 1700 * time.Millisecond},
		{"1234567890", time.Second, false, 1500 * time.Millisecond},
		{"1234567890", 3 * time.Second, false, 0},
		{strings.Repeat("x", 320), 0, false, 20500 * time.Millisecond},
	} {
		if got, _ := c.typing(j, tt.text, tt.quick, now.Add(tt.elapsed), &rolls{.9}); got != tt.want {
			t.Errorf("got %v want %v", got, tt.want)
		}
	}
	j.Deadline = now.Add(2 * time.Second)
	j.ChatEndsAt = j.Deadline
	normal, _ := c.typing(j, "typing", false, now, &rolls{.1})
	quick, _ := c.typing(j, "typing", true, now, &rolls{.1})
	if normal != 1250*time.Millisecond || quick != 500*time.Millisecond {
		t.Fatal("missed send buffer")
	}
}
