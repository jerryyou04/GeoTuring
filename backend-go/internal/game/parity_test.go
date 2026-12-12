package game

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"os/exec"
	"reflect"
	"testing"
	"time"
)

type scoreCase struct {
	Actual Player
	Guess  Guess
}

type scoreSnapshot struct {
	Score
	Explanation string
	Submitted   bool
}

type step struct {
	At     int64 // milliseconds since match creation
	Op     string
	Player PlayerID
	ID     string
}

type stateSnapshot struct {
	Phase                                     Phase
	Owner                                     PlayerID
	TurnEnds, ChatStarts, ChatEnds, GuessEnds int64
	Counts                                    [2]int
	Resolved                                  [2]bool
}

func TestNodeParity(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable for cross-implementation test")
	}
	// Both engines receive the same actions, including retries and invalid
	// requests. Compare observable round state after every step.
	chat := []step{
		{}, {1799, "send", "a", "x"}, {1800, "", "", ""}, {1810, "send", "b", "x"},
		{2000, "send", "a", "1"}, {2010, "send", "a", "1"}, {2020, "lock", "b", ""},
		{3000, "send", "b", "1"}, {3500, "guess", "a", ""}, {4000, "send", "a", "2"}, {5000, "send", "b", "2"},
	}
	finish := func(extra ...step) []step { return append(append([]step(nil), chat...), extra...) }
	rounds := [][]step{
		{{}, {1800, "", "", ""}, {26800, "send", "a", "x"}},
		finish(step{5100, "lock", "b", ""}, step{5200, "lock", "a", ""}, step{5400, "guess", "a", ""}, step{5500, "guess", "b", ""}),
		finish(step{30000, "", "", ""}, step{31000, "guess", "b", ""}, step{55000, "guess", "a", ""}),
		finish(step{60000, "", "", ""}),
		finish(step{26000, "send", "a", "3"}, step{47000, "send", "b", "3"}, step{68000, "send", "a", "4"},
			step{89000, "send", "b", "4"}, step{110000, "send", "a", "5"}, step{131000, "send", "b", "5"},
			step{136800, "", "", ""}, step{161800, "", "", ""}),
	}
	rng := rand.New(rand.NewPCG(17, 23))
	origin := Player{ID: "b", Kind: Human, Location: &Location{Pin: Pin{-12.25, -79.35}}}
	cases := []scoreCase{
		{origin, Guess{Identity: Human, Pin: &Pin{-12.2, -79.3}}},
		{origin, Guess{Identity: Human, Pin: &Pin{100, 200}}},
		{origin, Guess{Identity: Human}},
		{origin, Guess{Identity: AI, Model: Claude}},
		{origin, Guess{}},
	}
	for _, model := range []ModelFamily{ChatGPT, Claude, Gemini, Grok} {
		for _, g := range []Guess{{}, {Identity: Human}, {Identity: AI}, {Identity: AI, Model: model}, {Identity: AI, Model: Grok}} {
			cases = append(cases, scoreCase{Player{Kind: AI, ID: "b", Model: model}, g})
		}
	}
	pin := func() Pin { return Pin{rng.Float64()*180 - 90, rng.Float64()*360 - 180} }
	for range 2000 {
		location := &Location{Pin: pin(), Region: "Region", Country: "Country"}
		guess := pin()
		cases = append(cases, scoreCase{Player{Kind: Human, ID: "b", Location: location}, Guess{Identity: Human, Pin: &guess}})
	}
	data, err := json.Marshal(struct {
		Scores []scoreCase
		Rounds [][]step
	}{cases, rounds})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, "testdata/node_reference.cjs")
	cmd.Stdin = bytes.NewReader(data)
	output, err := cmd.Output()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			t.Fatalf("Node oracle: %v\n%s", err, e.Stderr)
		}
		t.Fatal(err)
	}
	var expected struct {
		Scores []scoreSnapshot
		Rounds [][]stateSnapshot
	}
	if err := json.Unmarshal(output, &expected); err != nil {
		t.Fatal(err)
	}
	if len(expected.Scores) != len(cases) || len(expected.Rounds) != len(rounds) {
		t.Fatal("incomplete Node response")
	}
	for i, c := range cases {
		actual, err := normalizePlayer(c.Actual)
		if err != nil {
			t.Fatal(err)
		}
		guess := c.Guess.normalized()
		s := score(guess, actual)
		got := scoreSnapshot{s, s.explanation(actual), guess.Identity != ""}
		if !reflect.DeepEqual(got, expected.Scores[i]) {
			t.Fatalf("score case %d: Go %+v Node %+v", i, got, expected.Scores[i])
		}
	}
	ms := func(at time.Time) int64 {
		if at.IsZero() {
			return 0
		}
		return at.Sub(epoch).Milliseconds()
	}
	for i, round := range rounds {
		g := newGame(t, humans())
		for j, c := range round {
			at := epoch.Add(time.Duration(c.At) * time.Millisecond)
			switch c.Op {
			case "send":
				g.Apply(at, SendMessage{Player: c.Player, Text: "hi", ClientID: c.ID})
			case "lock":
				g.Apply(at, LockChat{Player: c.Player})
			case "guess":
				g.Apply(at, SubmitGuess{Player: c.Player, Guess: Guess{Identity: AI}})
			default:
				g.AdvanceTime(at)
			}
			a, b := view(t, g, "a"), view(t, g, "b")
			got := stateSnapshot{
				Phase: a.Phase, Owner: map[Perspective]PlayerID{Self: "a", Partner: "b"}[a.Turn.Owner],
				TurnEnds: ms(a.Turn.EndsAt), ChatStarts: ms(a.ChatStartsAt), ChatEnds: ms(a.ChatEndsAt), GuessEnds: ms(a.GuessEndsAt),
				Counts: [2]int{a.OwnMessages, b.OwnMessages}, Resolved: [2]bool{a.Result != nil, b.Result != nil},
			}
			if got != expected.Rounds[i][j] {
				t.Fatalf("round %d step %+v: Go %+v Node %+v", i, c, got, expected.Rounds[i][j])
			}
		}
	}
	t.Logf("matched Node on %d score cases and %d round traces", len(cases), len(rounds))
}
