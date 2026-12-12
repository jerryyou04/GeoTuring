package game

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"
)

// No goroutines or real timers. Replay every script twice to check that all
// decisions, events, and final results depend only on the supplied inputs.
func TestRoundSimulations(t *testing.T) {
	rng := rand.New(rand.NewPCG(93, 7))
	for n := range 5000 {
		s := humans()
		if n%2 == 1 {
			s = withAI()
			s.Rules.AIGuessEnabled = rng.IntN(5) != 0
		}
		first := rng.IntN(2)
		s.First = s.Players[first].ID
		g, replay := newGame(t, s), newGame(t, s)
		now := g.NextDeadline()
		completions := 0
		step := func(cmd Command) {
			t.Helper()
			var a, b []Event
			var err, repeatErr error
			if cmd == nil {
				a, err = g.AdvanceTime(now)
				b, repeatErr = replay.AdvanceTime(now)
			} else {
				a, err = g.Apply(now, cmd)
				b, repeatErr = replay.Apply(now, cmd)
			}
			if err != nil || repeatErr != nil || !slices.Equal(a, b) {
				t.Fatalf("script %d, %T: %v %v / %v %v", n, cmd, a, err, b, repeatErr)
			}
			for _, event := range a {
				if event.Kind == GameCompleted {
					completions++
				}
			}
		}
		step(nil)
		count := 4 + rng.IntN(9)
		for i := range count {
			now = now.Add(time.Duration(1+rng.IntN(7500)) * time.Millisecond)
			p := s.Players[(first+i)%2]
			if p.Kind == AI {
				step(AIReply{Turn: i + 1, Text: "scripted AI reply"})
			} else {
				cmd := SendMessage{Player: p.ID, Text: "hello", ClientID: strconv.Itoa(i)}
				step(cmd)
				if rng.IntN(3) == 0 {
					step(cmd)
				}
			}
		}
		if rng.IntN(2) == 0 {
			step(LockChat{Player: "a"})
		} else {
			now = g.NextDeadline()
			step(nil)
		}
		if g.Phase() != Guessing {
			t.Fatalf("script %d never reached guessing", n)
		}
		for _, i := range rng.Perm(2) {
			p := s.Players[i]
			if rng.IntN(4) == 0 {
				continue
			} // leave this side to time out
			guess := Guess{Identity: Human, Pin: &Pin{rng.Float64()*180 - 90, rng.Float64()*360 - 180}}
			if rng.IntN(2) == 0 {
				guess = Guess{Identity: AI, Model: Claude}
			}
			if p.Kind == Human {
				step(SubmitGuess{Player: p.ID, Guess: guess})
			} else if s.Rules.AIGuessEnabled {
				step(AIGuess{Guess: guess, Failed: rng.IntN(5) == 0})
			}
		}
		now = now.Add(time.Minute)
		step(nil)
		step(nil)
		if g.Phase() != Completed || completions != 1 || !g.NextDeadline().IsZero() {
			t.Fatalf("script %d: %s, completions=%d", n, g.Phase(), completions)
		}
		for _, p := range s.Players {
			if p.Kind != Human {
				continue
			}
			v := view(t, g, p.ID)
			if !reflect.DeepEqual(v, view(t, replay, p.ID)) || len(v.Messages) != count || v.Result == nil ||
				v.Result.OpponentStatus == Pending || v.Result.Score.Read < 0 || v.Result.Score.Read > 1 ||
				v.Result.Score.Round < 0 || v.Result.Score.Round > 1 {
				t.Fatalf("bad outcome in script %d: %+v", n, v)
			}
		}
	}
}

func FuzzCommands(f *testing.F) {
	f.Add([]byte{0, 1, 0, 1, 2, 3, 4, 5}, "hello")
	f.Add([]byte{0, 1, 8, 1, 2, 3, 4, 5, 6, 7}, "🌍")
	f.Add([]byte{1, 2, 255, 3, 4}, "")
	f.Fuzz(func(t *testing.T, input []byte, text string) {
		if len(input) > 64 || len(text) > 2048 {
			t.Skip()
		}
		g := newGame(t, humans())
		at := g.NextDeadline()
		finished := 0
		for i, b := range input {
			at = at.Add(time.Duration(b>>3) * time.Second)
			var c Command
			switch b % 8 {
			case 0, 1:
				c = SendMessage{Player: []PlayerID{"a", "b"}[b%2], ClientID: strconv.Itoa(i % 5), Text: text}
			case 2:
				c = LockChat{Player: "a"}
			case 3, 4:
				c = SubmitGuess{Player: []PlayerID{"a", "b"}[b%2], Guess: Guess{Identity: Human, Pin: &Pin{0, 0}}}
			case 5:
				c = AIReplyFailed{Turn: i + 1}
			case 6:
				c = SendMessage{Player: "other", Text: text}
			case 7:
				c = LockChat{Player: "other"}
			}
			events, _ := g.Apply(at, c) // rejected inputs still process elapsed deadlines
			for _, e := range events {
				if e.Kind == GameCompleted || e.Kind == GameAborted {
					finished++
				}
			}
			v := view(t, g, "a")
			if finished > 1 || v.OwnMessages+v.PartnerMessages != len(v.Messages) ||
				(v.Result != nil && v.Phase != Guessing && v.Phase != Completed) ||
				(v.Phase == Completed && v.Result == nil) {
				t.Fatalf("inconsistent state at step %d: %+v", i, v)
			}
			for j, m := range v.Messages {
				if m.Text == "" || (j%2 == 0) != (m.Author == Self) || (m.Author == Partner && m.ClientID != "") {
					t.Fatalf("bad message: %+v", m)
				}
			}
		}
	})
}

// Measure one sequential game, including eight messages and the final
// player snapshots. No traffic, real-time waits or external services.
func BenchmarkRound(b *testing.B) {
	for _, s := range []Setup{humans(), withAI()} {
		b.Run(string(s.Players[1].Kind), func(b *testing.B) {
			var script []Command
			for i := range 8 {
				p := s.Players[i%2]
				if p.Kind == AI {
					script = append(script, AIReply{Turn: i + 1, Text: "How was your day?"})
				} else {
					script = append(script, SendMessage{Player: p.ID, Text: "How was your day?", ClientID: strconv.Itoa(i)})
				}
			}
			script = append(script, LockChat{Player: "a"})
			for i, p := range s.Players {
				guess := Guess{Identity: Human, Pin: &Pin{50, 20}}
				if p.Kind == AI {
					script = append(script, AIGuess{Guess: guess, Explanation: "A local detail."})
				} else {
					if s.Players[1-i].Kind == AI {
						guess = Guess{Identity: AI, Model: Claude}
					}
					script = append(script, SubmitGuess{Player: p.ID, Guess: guess})
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				g, err := New(s, epoch)
				if err != nil {
					b.Fatal(err)
				}
				at := g.NextDeadline()
				for _, cmd := range script {
					if _, err := g.Apply(at, cmd); err != nil {
						b.Fatal(err)
					}
					at = at.Add(time.Second)
				}
				for _, p := range s.Players {
					if p.Kind == Human {
						if v, err := g.View(p.ID); err != nil || v.Result == nil {
							b.Fatal("missing result")
						}
					}
				}
			}
		})
	}
}
