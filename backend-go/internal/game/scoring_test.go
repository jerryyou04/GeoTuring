package game

import (
	"math"
	"testing"
)

func TestLocationScoring(t *testing.T) {
	actual := Player{Kind: Human, Location: &Location{Pin: Pin{0, 0}}}
	for _, tc := range []struct {
		d    float64
		want float64
		km   int
	}{
		{0, 1, 0},
		{499.99, 1, 500}, // score before rounding distance for display
		{500.01, 0.9, 500},
		{2499.99, 0.8, 2500},
		{2500.01, 0.7, 2500},
		{5000, 0.5, 5000},
		{8000, 0.2, 8000},
		{10000, 0, 10000},
		{15000, 0, 15000},
	} {
		guess := Guess{Identity: Human, Pin: &Pin{0, tc.d * 180 / (6371 * math.Pi)}}
		got := score(guess, actual)
		if got.Read != 1 || got.Round != tc.want || got.Type != LocationRound || got.DistanceKM == nil || *got.DistanceKM != tc.km {
			t.Fatalf("%v km: got %+v, want %v points and %d km", tc.d, got, tc.want, tc.km)
		}
	}
	for _, pin := range []*Pin{nil, {91, 0}, {1, -181}, {math.NaN(), 0}, {0, math.Inf(1)}} {
		g := Guess{Identity: Human, Pin: pin}.normalized()
		got := score(g, actual)
		if got.Read != 1 || got.Round != 0 || got.DistanceKM != nil || g.Pin != nil {
			t.Fatalf("invalid pin produced distance or lost identity point: %+v", got)
		}
	}
	if got := distanceKM(Pin{0, 179.9}, Pin{0, -179.9}); math.Abs(got-22.239) > 0.001 {
		t.Fatalf("antimeridian: %f", got)
	}
	if got := distanceKM(Pin{90, 180}, Pin{-90, -180}); math.IsNaN(got) || math.Abs(got-math.Pi*6371) > 0.001 {
		t.Fatalf("poles: %f", got)
	}
}

func TestModelScoring(t *testing.T) {
	for _, model := range []ModelFamily{ChatGPT, Claude, Gemini, Grok} {
		for _, guess := range []Guess{
			{Identity: AI, Model: ChatGPT}, {Identity: AI, Model: Gemini}, {Identity: AI, Model: Grok}, {Identity: AI, Model: Claude},
			{Identity: AI, Model: "unsupported"}, {Identity: Human, Model: model}, {},
		} {
			got := score(guess.normalized(), Player{Kind: AI, Model: model})
			if got.Type != ModelRound || got.DistanceKM != nil ||
				(got.Read == 1) != (guess.Identity == AI) || (got.Round == 1) != (guess.Identity == AI && guess.Model == model) {
				t.Fatalf("model %s, guess %+v: %+v", model, guess, got)
			}
		}
	}
}

func FuzzCoordinates(f *testing.F) {
	f.Add(0.0, 0.0, 0.0, 0.0)
	f.Add(-0.05, 179.95, 0.05, -179.95)
	f.Add(64.7, -123.4, -64.7, 56.6)
	f.Add(math.NaN(), 1.0, math.Inf(1), -180.0)
	f.Fuzz(func(t *testing.T, lat, lng, x, y float64) {
		src, dst := Pin{lat, lng}, Pin{x, y}
		guess := Guess{Identity: Human, Pin: &dst}.normalized()
		if (guess.Pin != nil) != dst.valid() {
			t.Fatal("invalid pin handling")
		}
		if !src.valid() || !dst.valid() {
			return
		}
		d := distanceKM(src, dst)
		if math.IsNaN(d) || d < 0 || d > math.Pi*6371+1e-6 || math.Abs(d-distanceKM(dst, src)) > 1e-6 {
			t.Fatalf("invalid distance %v", d)
		}
		rough := Location{Pin: src}.rough()
		if !rough.Pin.valid() || rough.rough() != rough {
			t.Fatal("unstable rough location")
		}
		s := score(guess, Player{Kind: Human, Location: &rough})
		if s.Read != 1 || s.Round < 0 || s.Round > 1 || math.IsNaN(s.Round) || s.DistanceKM == nil {
			t.Fatalf("invalid score: %+v", s)
		}
	})
}
