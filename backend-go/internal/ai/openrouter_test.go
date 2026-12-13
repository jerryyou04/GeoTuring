package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/realtime"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	return f(r)
}

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func content(s string) *http.Response {
	encoded, _ := json.Marshal(s)
	return response(200, `{"choices":[{"message":{"content":`+string(encoded)+`}}]}`)
}

func TestChatAndGuessRequests(t *testing.T) {
	cfg := testSettings(t)
	cfg.site, cfg.title = "https://example.test", "GeoTuring"
	var calls []request
	tr := transport(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != completionsURL || req.Method != "POST" || req.Header.Get("Authorization") != "Bearer unit-token" ||
			req.Header.Get("HTTP-Referer") != cfg.site || req.Header.Get("X-Title") != cfg.title || req.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected provider request")
		}
		var got request
		if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, got)
		switch len(calls) {
		case 1:
			return content("  \"hi —   there!\nfriend\"  "), nil
		case 2:
			return content("no verdict"), nil
		default:
			return content(`JSON: {"verdict":"HUMAN","latitude":"43.65","longitude":-79.4,"reason":"local details"}.`), nil
		}
	})
	r := router{cfg, &http.Client{Transport: tr}}
	j := realtime.AIJob{MatchKey: "opaque", Model: game.Claude, Messages: []realtime.Line{
		{Author: game.AI, Text: "hey"}, {Author: game.Human, Text: "howdy"},
	}}
	text, err := r.reply(t.Context(), j)
	if err != nil || text != "hi, there! friend" {
		t.Fatalf("reply %q %v", text, err)
	}
	chat := calls[0]
	if chat.Model != "anthropic/claude-haiku-4.5" || chat.Session != j.MatchKey || chat.Reasoning["enabled"] != false ||
		chat.Tokens != 256 || chat.Temperature != .86 || chat.TopP != .92 || chat.Frequency != .35 || chat.Presence != .15 ||
		len(chat.Messages) != 3 || chat.Messages[0].Role != "system" || !strings.HasSuffix(chat.Messages[0].Content, "answer") ||
		chat.Messages[1] != (message{"assistant", "hey"}) || chat.Messages[2] != (message{"user", "howdy"}) {
		t.Fatal("chat payload mismatch")
	}
	g, err := r.guess(t.Context(), j)
	if err != nil || len(calls) != 3 || g.Guess.Identity != game.Human || g.Guess.Pin == nil || g.Guess.Pin.Lat != 43.65 ||
		g.Guess.Pin.Lng != -79.4 || g.Explanation != "local details" {
		t.Fatalf("bad retry result: %+v %v", g, err)
	}
	for _, guess := range calls[1:] {
		if guess.Model != chat.Model || guess.Session != "" || guess.Reasoning != nil || guess.Tokens != 1100 ||
			guess.Temperature != .4 || guess.TopP != .9 || len(guess.Messages) != 2 ||
			guess.Messages[0] != (message{"system", cfg.guessPrompt}) ||
			guess.Messages[1] != (message{"user", "Transcript:\nYOU: hey\nTHEM: howdy\n\nReturn only the JSON verdict about THEM."}) {
			t.Fatal("guess payload mismatch")
		}
	}
	if reasoning("low", false)["effort"] != "low" || reasoning("default", true) != nil {
		t.Fatal("reasoning options")
	}
}

func TestNormalizeAndParse(t *testing.T) {
	if normalize(strings.Repeat("a", 319)+"😀") != strings.Repeat("a", 319) || normalize(" — ") != "" {
		t.Fatal("unsafe truncation or punctuation")
	}
	for _, raw := range []string{"", "{}", "{invalid}", `{"verdict":"unknown"}`, `{"verdict":false}`} {
		if _, ok := parseGuess(raw); ok {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, raw := range []string{`{"verdict":"human","latitude":null,"longitude":0}`, `{"verdict":"human","latitude":"NaN","longitude":10}`, `{"verdict":"human","latitude":0,"longitude":181}`} {
		if g, ok := parseGuess(raw); !ok || g.Guess.Pin != nil {
			t.Errorf("invalid optional pin %s", raw)
		}
	}
	g, ok := parseGuess(`{"verdict":"AI","model":"Gemini","latitude":1,"longitude":2,"reason":123}`)
	if !ok || g.Guess.Model != game.Gemini || g.Guess.Pin != nil || g.Explanation != "" {
		t.Fatal("AI verdict")
	}
}

func TestProviderErrorsArePrivate(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
	}{
		{"network", 0, "secret"}, {"http", 429, "secret"}, {"malformed", 200, "secret"},
		{"missing", 200, `{"choices":[]}`}, {"blank", 200, `{"choices":[{"message":{"content":"   "}}]}`},
		{"oversize", 200, strings.Repeat(" ", maxResponse) + `{"choices":[{"message":{"content":"secret"}}]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			tr := transport(func(req *http.Request) (*http.Response, error) {
				calls++
				if tt.status == 0 {
					return nil, errors.New(tt.body)
				}
				return response(tt.status, tt.body), nil
			})
			r := router{testSettings(t), &http.Client{Transport: tr}}
			j := realtime.AIJob{Model: game.ChatGPT}
			text, err := r.reply(t.Context(), j)
			if text != "" || err == nil || strings.Contains(err.Error(), "secret") || calls != 1 {
				t.Fatal("unsafe chat failure")
			}
			g, err := r.guess(t.Context(), j)
			if !g.Failed || err == nil || strings.Contains(err.Error(), "secret") || calls != 3 {
				t.Fatal("unsafe verdict failure or wrong retry count")
			}
		})
	}
}

func TestAttemptTimeoutAndGuessDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		r := router{testSettings(t), &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
			calls++
			<-req.Context().Done()
			return nil, req.Context().Err()
		})}}
		start := time.Now()
		j := realtime.AIJob{Model: game.ChatGPT}
		if _, err := r.reply(t.Context(), j); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 9*time.Second {
			t.Fatalf("chat timeout %v", err)
		}
		start = time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		g, err := r.guess(ctx, j)
		if !g.Failed || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 20*time.Second || calls != 3 {
			t.Fatal("retry exceeded the original game deadline")
		}
	})
}

func TestBoundedWorkersAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := testSettings(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var calls atomic.Int32
		tr := transport(func(req *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				return content("typing"), nil
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		p := start(cfg, slog.Default(), tr)
		j := realtime.AIJob{Kind: game.TurnStarted, Model: game.Grok, Context: ctx, StartedAt: time.Now(), Deadline: time.Now().Add(25 * time.Second)}
		for range 4 {
			p.jobs <- j
			synctest.Wait()
		}
		// One typing, one calling, two queued. All four share a cancellation
		// here so none should reach Submit or start a third provider call.
		if calls.Load() != 2 || len(p.jobs) != 2 {
			t.Fatal("worker did not release its typing slot or enforce capacity")
		}
		cancel()
		p.Close()
		if calls.Load() != 2 || !time.Now().Equal(j.StartedAt) {
			t.Fatal("cancellation leaked requests or typing timers")
		}
	})
}
