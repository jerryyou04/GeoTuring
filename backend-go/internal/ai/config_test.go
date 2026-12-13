package ai

import (
	"log/slog"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func testSettings(t *testing.T) settings {
	t.Helper()
	cfg, err := load(env(map[string]string{
		"OPENROUTER_API_KEY":         "unit-token",
		"OPENROUTER_CHAT_PROMPT":     "Persona {{PERSONA_INSTRUCTIONS}} {{#OPENING}}start{{/OPENING}}{{#REPLY}}answer{{/REPLY}}",
		"OPENROUTER_GUESS_PROMPT":    "judge only\nreturn JSON",
		"AI_MAX_CONCURRENT_REQUESTS": "1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestOptInAndOptions(t *testing.T) {
	for _, values := range []map[string]string{nil, {"OPENROUTER_API_KEY": "secret"}, {"OPENROUTER_CHAT_PROMPT": "hi"}} {
		p, err := Open(env(values), slog.Default())
		if err != nil || p.Options().Jobs != nil {
			t.Fatal("enabled a partial configuration")
		}
		p.Close()
	}
	values := map[string]string{
		"OPENROUTER_API_KEY": "secret", "OPENROUTER_CHAT_PROMPT": "test",
		"OPENROUTER_MODEL_GROK": "custom/slug", "AI_HOSTILE_TRIGGERS": `["  RUDE  ", "test"]`,
		"OPENROUTER_MAX_CONTEXT_MESSAGES": "5", "OPENROUTER_TIMEOUT_MS": "2300",
		"AI_TYPING_WPM": "70", "AI_TYPING_WPM_STDDEV": "0",
	}
	cfg, err := load(env(values))
	if err != nil || cfg.concurrency != 64 || cfg.chat.timeout != 2300*time.Millisecond || cfg.guess.timeout != 15*time.Second ||
		cfg.models[game.Grok] != "custom/slug" || cfg.models[game.ChatGPT] != "openai/gpt-5.4-mini" ||
		cfg.wpm != 70 || cfg.deviation != 0 || cfg.triggers[0] != "rude" || cfg.guessPrompt != "" {
		t.Fatalf("incorrect environment configuration: %v", err)
	}
	values["OPENROUTER_GUESS_PROMPT"] = "judge"
	values["AI_OPPONENT_GUESS_ENABLED"] = "false"
	p, err := Open(env(values), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	opt := p.Options()
	if opt.Jobs == nil || opt.GuessEnabled || opt.MaxContextMessages != 5 || cap(opt.Jobs) != 128 {
		t.Fatal("wrong options")
	}
}

func TestRejectInvalidConfiguration(t *testing.T) {
	for _, pair := range [][2]string{
		{"OPENROUTER_CHAT_PROMPT", "private {{UNKNOWN}}"},
		{"OPENROUTER_CHAT_PROMPT", "{{#REPLY}}missing closing marker"},
		{"OPENROUTER_MAX_TOKENS", "0"}, {"OPENROUTER_GUESS_TIMEOUT_MS", "-1"},
		{"AI_MAX_CONCURRENT_REQUESTS", "99999999999"},
		{"AI_TYPING_WPM", "0"}, {"AI_TYPING_WPM_STDDEV", "NaN"},
		{"AI_HOSTILE_TRIGGERS", "null"}, {"AI_HOSTILE_TRIGGERS", `[" "]`}, {"AI_HOSTILE_TRIGGERS", `[false]`},
	} {
		values := map[string]string{"OPENROUTER_API_KEY": "secret", "OPENROUTER_CHAT_PROMPT": "private"}
		values[pair[0]] = pair[1]
		_, err := load(env(values))
		if err == nil || !strings.Contains(err.Error(), pair[0]) || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "secret") {
			t.Errorf("invalid %s produced %v", pair[0], err)
		}
	}
}

func TestLocationPools(t *testing.T) {
	seen := map[string]bool{}
	total := 0
	for _, p := range pools {
		total += p.weight
		for _, loc := range p.places {
			key := loc.city + "|" + loc.country
			if seen[key] {
				t.Fatal("duplicate", key)
			}
			seen[key] = true
			if _, err := time.LoadLocation(loc.zone); err != nil {
				t.Fatal(err)
			}
		}
	}
	if total != 100 || len(seen) < 190 || pools[0].weight+pools[1].weight+pools[2].weight != 58 {
		t.Fatal("changed regional mix")
	}
	r := rand.New(rand.NewPCG(0, 0))
	if pickPlace(23, r).country != "Canada" || pickPlace(24, r).country != "United States" {
		t.Fatal("bad weighted boundary")
	}
}

func TestPersonaAndClock(t *testing.T) {
	now := time.Date(2026, 1, 2, 2, 3, 4, 5000000, time.UTC)
	clock := (place{"Toronto", "Canada", "America/Toronto"}).clock(now)
	for _, s := range []string{"ISO 8601=2026-01-02T02:03:04.005Z", "Friday", "Toronto, Canada (America/Toronto)", "Thursday", "date=2026-01-01", "time=21:03:04"} {
		if !strings.Contains(clock, s) {
			t.Errorf("missing %s in %s", s, clock)
		}
	}
	p := testSettings(t).chatPrompt
	first := p.render("round1", true, now)
	second := p.render("round1", false, now.Add(time.Minute))
	if strings.TrimSuffix(first, "start") != strings.TrimSuffix(second, "answer") || first == p.render("round2", true, now) ||
		!strings.Contains(first, "IANA time zone") || strings.Contains(first, "{{") {
		t.Fatal("inconsistent persona or conditional rendering")
	}
	p, err := compileChat("{{CLOCK_CONTEXT}}")
	if err != nil || !strings.Contains(p.render("x", true, now), "Assigned-location clock context") {
		t.Fatal("missing local clock")
	}
}
