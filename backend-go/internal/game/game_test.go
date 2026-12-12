package game

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var epoch = time.Unix(1700000000, 0).UTC()

func humans() Setup {
	return Setup{
		ID: "round", First: "a", Rules: DefaultRules(),
		Players: [2]Player{
			{ID: "a", Kind: Human, Location: &Location{Pin: Pin{43.66, -79.35}, Region: "Ontario", Country: "Canada"}},
			{ID: "b", Kind: Human, Location: &Location{Pin: Pin{48.8566, 2.3522}, Region: "Paris", Country: "France"}},
		},
	}
}

func withAI() Setup {
	s := humans()
	s.Players[1] = Player{ID: "b", Kind: AI, Model: Claude}
	return s
}

func newGame(t testing.TB, s Setup) *Game {
	t.Helper()
	g, err := New(s, epoch)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func view(t testing.TB, g *Game, id PlayerID) View {
	t.Helper()
	v, err := g.View(id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func apply(t testing.TB, g *Game, at time.Time, c Command, want ...EventKind) []Event {
	t.Helper()
	events, err := g.Apply(at, c)
	if err != nil {
		t.Fatalf("%T: %v", c, err)
	}
	checkKinds(t, events, want...)
	return events
}

func checkKinds(t testing.TB, events []Event, want ...EventKind) {
	t.Helper()
	var kinds []EventKind
	for _, event := range events {
		kinds = append(kinds, event.Kind)
	}
	if !slices.Equal(kinds, want) {
		t.Fatalf("got %v, want %v", events, want)
	}
}

func advance(t testing.TB, g *Game, at time.Time, want ...EventKind) []Event {
	t.Helper()
	events, err := g.AdvanceTime(at)
	if err != nil {
		t.Fatal(err)
	}
	checkKinds(t, events, want...)
	return events
}

func reject(t testing.TB, g *Game, at time.Time, c Command, want error) {
	t.Helper()
	before := view(t, g, "a")
	events, err := g.Apply(at, c)
	if err != want || len(events) != 0 || !reflect.DeepEqual(before, view(t, g, "a")) {
		t.Fatalf("%T: events %v, error %v, want no change and %v", c, events, err, want)
	}
}

// Exchange two messages per side, starting with the requested participant.
func readyGame(t testing.TB, s Setup) (*Game, time.Time) {
	t.Helper()
	g := newGame(t, s)
	now := g.NextDeadline()
	events := advance(t, g, now, ChatStarted, TurnStarted)
	for n := 1; n <= 4; n++ {
		now = now.Add(time.Second)
		turn := events[1]
		var cmd Command = SendMessage{Player: turn.Player, Text: "hello"}
		if turn.Player == "b" && s.Players[1].Kind == AI {
			cmd = AIReply{Turn: turn.Turn, Text: "hi"}
		}
		events = apply(t, g, now, cmd, MessageAccepted, TurnStarted)
		if view(t, g, "a").CanLock != (n == 4) {
			t.Fatalf("incorrect lock eligibility after %d messages", n)
		}
	}
	return g, now
}

func TestInvalidSetup(t *testing.T) {
	for name, change := range map[string]func(*Setup){
		"missing ID":    func(s *Setup) { s.ID = "" },
		"same player":   func(s *Setup) { s.Players[0].ID = "b" },
		"empty player":  func(s *Setup) { s.Players[1].ID = " " },
		"unknown first": func(s *Setup) { s.First = "c" },
		"unknown kind":  func(s *Setup) { s.Players[0].Kind = "robot" },
		"no location":   func(s *Setup) { s.Players[0].Location = nil },
		"bad location":  func(s *Setup) { s.Players[0].Location.Lat = math.NaN() },
		"unknown model": func(s *Setup) { s.Players[1] = Player{ID: "b", Kind: AI, Model: "Other"} },
		"two bots": func(s *Setup) {
			s.Players = [2]Player{{ID: "a", Kind: AI, Model: Claude}, {ID: "b", Kind: AI, Model: Grok}}
		},
		"negative hold":      func(s *Setup) { s.Rules.Countdown = -1 },
		"zero duration":      func(s *Setup) { s.Rules.TurnDuration = 0 },
		"zero minimum":       func(s *Setup) { s.Rules.MinMessagesPerSide = 0 },
		"zero message limit": func(s *Setup) { s.Rules.MaxMessageLength = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			s := humans()
			change(&s)
			if g, err := New(s, epoch); g != nil || err == nil {
				t.Fatal("invalid setup accepted")
			}
		})
	}
}

func TestTurnOwnershipAndRetryAcknowledgements(t *testing.T) {
	s := humans()
	s.First = "b"
	g := newGame(t, s)
	start := epoch.Add(1800 * time.Millisecond)
	if v := view(t, g, "a"); g.Phase() != Created || v.Turn.Owner != Paused ||
		!v.ChatStartsAt.Equal(start) || !v.ChatEndsAt.Equal(start.Add(135*time.Second)) {
		t.Fatalf("wrong initial state: %+v", v)
	}
	reject(t, g, start.Add(-1), SendMessage{Player: "b", Text: "early"}, ErrWrongPhase)
	events := advance(t, g, start, ChatStarted, TurnStarted)
	if events[1].Player != "b" || events[1].Turn != 1 {
		t.Fatal("wrong start")
	}
	reject(t, g, start, SendMessage{Player: "c", Text: "other"}, ErrUnknownPlayer)
	reject(t, g, start, SendMessage{Player: "a", Text: "early"}, ErrNotYourTurn)
	reject(t, g, start, SendMessage{Player: "b", Text: " \t "}, ErrInvalidMessage)
	reject(t, g, start, SendMessage{Player: "b", Text: "\uFEFF"}, ErrInvalidMessage)
	reject(t, g, start, SendMessage{Player: "b", Text: "\xff"}, ErrInvalidMessage)
	reject(t, g, start, LockChat{Player: "b"}, ErrNotReady)
	reject(t, g, start, SubmitGuess{Player: "b"}, ErrWrongPhase)
	reject(t, g, epoch, LockChat{Player: "a"}, ErrTimeReversed)
	first := SendMessage{Player: "b", Text: "  first  ", ClientID: "same"}
	at := start.Add(time.Second)
	sent := apply(t, g, at, first, MessageAccepted, TurnStarted)
	seq := sent[0].Sequence
	ack, err := g.MessageFor("b", seq)
	if err != nil || ack.Text != "first" || ack.Author != Self || ack.ClientID != "same" || !ack.SentAt.Equal(at) {
		t.Fatalf("bad acknowledgement: %+v %v", ack, err)
	}
	delivery, err := g.MessageFor("a", seq)
	if err != nil || delivery.ID != ack.ID || delivery.Author != Partner || delivery.ClientID != "" {
		t.Fatalf("bad partner delivery: %+v %v", delivery, err)
	}
	for _, n := range []int{-1, 0, 2} {
		if _, err := g.MessageFor("a", n); err == nil {
			t.Fatal("out-of-range delivery")
		}
	}
	if _, err := g.View("spectator"); err != ErrUnknownPlayer {
		t.Fatal("spectator could read game")
	}
	if _, err := g.StateFor("spectator"); err != ErrUnknownPlayer {
		t.Fatal("spectator could read turn state")
	}
	if _, err := g.ResultFor("spectator"); err != ErrUnknownPlayer {
		t.Fatal("spectator could read a result")
	}
	if _, err := g.MessageFor("spectator", seq); err != ErrUnknownPlayer {
		t.Fatal("spectator could read message")
	}

	// A client ID belongs to its sender. Reusing it from the other seat is fine.
	apply(t, g, at, SendMessage{Player: "a", Text: "second", ClientID: "same"}, MessageAccepted, TurnStarted)
	before := view(t, g, "b")
	first.Text = "replacement"
	retry := apply(t, g, at.Add(time.Second), first, MessageRetried)
	if retry[0].Sequence != seq || !reflect.DeepEqual(before, view(t, g, "b")) || before.Turn.Owner != Self {
		t.Fatal("retry changed the message, turn, or deadline")
	}
	apply(t, g, at.Add(2*time.Second), SendMessage{Player: "b", Text: "third"}, MessageAccepted, TurnStarted)
	apply(t, g, at.Add(3*time.Second), SendMessage{Player: "a", Text: "fourth"}, MessageAccepted, TurnStarted)
	apply(t, g, at.Add(4*time.Second), LockChat{Player: "a"}, ChatLocked)
	apply(t, g, at.Add(5*time.Second), first, MessageRetried)
	if v := view(t, g, "b"); len(v.Messages) != 4 || v.Messages[0] != ack || v.OwnMessages != 2 || v.PartnerMessages != 2 {
		t.Fatalf("unexpected reconnect view: %+v", v)
	}
}

func TestUnkeyedSendCannotOverwriteRetryKey(t *testing.T) {
	g := newGame(t, humans())
	at := g.NextDeadline()
	first := SendMessage{Player: "a", Text: "original", ClientID: "round:3"}
	apply(t, g, at, first, ChatStarted, TurnStarted, MessageAccepted, TurnStarted)
	apply(t, g, at, SendMessage{Player: "b", Text: "reply"}, MessageAccepted, TurnStarted)
	apply(t, g, at, SendMessage{Player: "a", Text: "next"}, MessageAccepted, TurnStarted)
	retry := apply(t, g, at, first, MessageRetried)
	if retry[0].Sequence != 1 {
		t.Fatal("retry acknowledged a different message")
	}
}

func TestMessageLimitMatchesBrowser(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{"\uFEFF hello \uFEFF", "hello"},
		{"\u0085hello", "\u0085hello"},
		{strings.Repeat("x", 401), strings.Repeat("x", 400)},
		{strings.Repeat("🌍", 201), strings.Repeat("🌍", 200)},
		{strings.Repeat("x", 399) + "🌍", strings.Repeat("x", 399)},
	} {
		g := newGame(t, humans())
		apply(t, g, g.NextDeadline(), SendMessage{Player: "a", Text: test.input}, ChatStarted, TurnStarted, MessageAccepted, TurnStarted)
		if got := view(t, g, "a").Messages[0].Text; got != test.want {
			t.Fatalf("got %q, want %q", got, test.want)
		}
	}
}

func TestMalformedGuessSettlesOnlyItsOwnSlot(t *testing.T) {
	g, at := readyGame(t, humans())
	apply(t, g, at, LockChat{Player: "a"}, ChatLocked)
	reject(t, g, at, SubmitGuess{Player: "other"}, ErrUnknownPlayer)
	apply(t, g, at, SubmitGuess{Player: "a", Guess: Guess{Identity: "unknown"}}, ResultAvailable)
	if r := view(t, g, "a").Result; r == nil || r.Submitted || r.Score.Read != 0 || r.Score.Round != 0 {
		t.Fatalf("malformed guess earned credit: %+v", r)
	}
	reject(t, g, at, SubmitGuess{Player: "a", Guess: Guess{Identity: Human}}, ErrAlreadySubmitted)
	if view(t, g, "b").Result != nil {
		t.Fatal("other player's slot was settled")
	}
	apply(t, g, at, SubmitGuess{Player: "b", Guess: Guess{Identity: Human}}, ResultAvailable, OpponentGuessAvailable, GameCompleted)
	if r := view(t, g, "b").Result; r.OpponentStatus != Missed || r.Score.Read != 1 {
		t.Fatalf("unexpected opponent outcome: %+v", r)
	}
}

func TestHumanRevealsArePrivateAndDetached(t *testing.T) {
	setup := humans()
	g, at := readyGame(t, setup)
	setup.Players[1].Location.Lat = 12 // mutating the setup must not change game state
	apply(t, g, at, LockChat{Player: "b"}, ChatLocked)
	end := g.NextDeadline()
	reject(t, g, at.Add(time.Second), LockChat{Player: "a"}, ErrWrongPhase)
	reject(t, g, at.Add(time.Second), SendMessage{Player: "a", Text: "late"}, ErrWrongPhase)
	if !end.Equal(at.Add(25*time.Second)) || !g.NextDeadline().Equal(end) {
		t.Fatal("lock extended the deadline")
	}
	pin := Pin{48.91, 2.41}
	cmd := SubmitGuess{Player: "a", Guess: Guess{Identity: Human, Pin: &pin}}
	events := apply(t, g, at.Add(time.Second), cmd, ResultAvailable)
	if events[0].Player != "a" {
		t.Fatal("wrong reveal recipient")
	}
	pin.Lat = 10
	a, b := view(t, g, "a"), view(t, g, "b")
	if r, err := g.ResultFor("b"); err != nil || r != nil {
		t.Fatal("early submission exposed opponent result")
	}
	if r, err := g.ResultFor("a"); err != nil || !reflect.DeepEqual(r, a.Result) {
		t.Fatal("result update diverged from reconnect view")
	}
	if b.Result != nil || a.Result.OpponentStatus != Pending || a.Result.OpponentGuess != nil ||
		a.Result.Score.Read != 1 || a.Result.Score.Round != 1 || a.Result.Actual.Location.Pin != (Pin{48.9, 2.4}) ||
		a.Result.Guess.Pin.Lat != 48.91 || a.Result.OwnLocation.Pin != (Pin{43.7, -79.3}) {
		t.Fatalf("bad first reveal: %+v / %+v", a.Result, b.Result)
	}
	a.Messages[0].Text = "changed"
	a.Result.Guess.Pin.Lat = 0
	a.Result.Actual.Location.Lng = 0
	*a.Result.Score.DistanceKM = -1
	reject(t, g, at.Add(time.Second), SubmitGuess{Player: "a", Guess: Guess{Identity: AI}}, ErrAlreadySubmitted)
	events = apply(t, g, end.Add(-1), SubmitGuess{Player: "b", Guess: Guess{Identity: AI, Model: Grok}}, ResultAvailable, OpponentGuessAvailable, GameCompleted)
	if events[0].Player != "b" || events[1].Player != "a" || g.Phase() != Completed || !g.NextDeadline().IsZero() {
		t.Fatalf("bad completion: %+v", events)
	}
	a, b = view(t, g, "a"), view(t, g, "b")
	if a.Result.OpponentGuess.Model != Grok || a.Messages[0].Text != "hello" || a.Result.Actual.Location.Lng != 2.4 ||
		*a.Result.Score.DistanceKM < 0 || b.Result.OpponentGuess.Pin.Lat != 48.91 || b.Result.Score.Read != 0 || b.Result.Score.Round != 0 {
		t.Fatalf("reveal was modified or inverted: %+v / %+v", a.Result, b.Result)
	}
	b.Result.OpponentGuess.Pin.Lat = 1
	if view(t, g, "b").Result.OpponentGuess.Pin.Lat != 48.91 {
		t.Fatal("opponent guess was mutable")
	}
	reject(t, g, end, cmd, ErrWrongPhase)
	advance(t, g, end.Add(time.Hour))
}
