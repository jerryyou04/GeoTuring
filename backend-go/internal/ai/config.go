// Package ai runs GeoTuring's OpenRouter opponents outside the game owners.
package ai

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

type settings struct {
	key, site, title        string
	models                  map[game.ModelFamily]string
	chatPrompt              chatTemplate
	guessPrompt             string
	chat, guess             requestSettings
	concurrency, maxContext int
	wpm, deviation          float64
	triggers                []string
}

type requestSettings struct {
	timeout time.Duration
	tokens  int
	effort  string
}

// Credentials and prompts stay in this package and never enter the public
// server configuration or structured logs.
func load(getenv func(string) string) (settings, error) {
	get := func(name string) string { return strings.TrimSpace(getenv(name)) }
	var c settings
	c.key = get("OPENROUTER_API_KEY")
	if c.key == "" || get("OPENROUTER_CHAT_PROMPT") == "" {
		return settings{}, nil
	}
	prompt, err := compileChat(getenv("OPENROUTER_CHAT_PROMPT"))
	if err != nil {
		return settings{}, err
	}
	c.chatPrompt = prompt
	c.site = get("OPENROUTER_SITE_URL")
	c.title = get("OPENROUTER_APP_NAME")
	if !strings.EqualFold(get("AI_OPPONENT_GUESS_ENABLED"), "false") && get("OPENROUTER_GUESS_PROMPT") != "" {
		c.guessPrompt = getenv("OPENROUTER_GUESS_PROMPT")
	}
	c.models = map[game.ModelFamily]string{
		game.ChatGPT: "openai/gpt-5.4-mini", game.Gemini: "google/gemini-3.1-flash-lite",
		game.Claude: "anthropic/claude-haiku-4.5", game.Grok: "x-ai/grok-4.3",
	}
	for family := range c.models {
		if slug := get("OPENROUTER_MODEL_" + strings.ToUpper(string(family))); slug != "" {
			c.models[family] = slug
		}
	}

	// Bound allocation at startup and avoid overflowing millisecond durations.
	integer := func(name string, fallback, maximum int) int {
		v := get(name)
		if v == "" || err != nil {
			return fallback
		}
		n, parseErr := strconv.Atoi(v)
		if parseErr != nil || n < 1 || n > maximum {
			err = fmt.Errorf("%s must be an integer from 1 to %d", name, maximum)
			return fallback
		}
		return n
	}
	c.concurrency = integer("AI_MAX_CONCURRENT_REQUESTS", 64, 4096)
	c.maxContext = integer("OPENROUTER_MAX_CONTEXT_MESSAGES", 10, 1024)
	c.chat.tokens = integer("OPENROUTER_MAX_TOKENS", 256, 1<<20)
	c.guess.tokens = integer("OPENROUTER_GUESS_MAX_TOKENS", 1100, 1<<20)
	c.chat.timeout = time.Duration(integer("OPENROUTER_TIMEOUT_MS", 9000, 600000)) * time.Millisecond
	c.guess.timeout = time.Duration(integer("OPENROUTER_GUESS_TIMEOUT_MS", 15000, 600000)) * time.Millisecond
	if err != nil {
		return settings{}, err
	}
	c.chat.effort = strings.ToLower(get("OPENROUTER_REASONING_EFFORT"))
	c.guess.effort = strings.ToLower(get("OPENROUTER_GUESS_REASONING_EFFORT"))
	c.wpm = 60
	if v := get("AI_TYPING_WPM"); v != "" {
		c.wpm, err = strconv.ParseFloat(v, 64)
		if err != nil || c.wpm <= 0 || math.IsNaN(c.wpm) || math.IsInf(c.wpm, 0) {
			return settings{}, fmt.Errorf("AI_TYPING_WPM must be positive and finite")
		}
	}
	c.deviation = 14
	if v := get("AI_TYPING_WPM_STDDEV"); v != "" {
		c.deviation, err = strconv.ParseFloat(v, 64)
		if err != nil || c.deviation < 0 || math.IsNaN(c.deviation) || math.IsInf(c.deviation, 0) {
			return settings{}, fmt.Errorf("AI_TYPING_WPM_STDDEV must be nonnegative and finite")
		}
	}
	if v := get("AI_HOSTILE_TRIGGERS"); v != "" {
		const invalid = "AI_HOSTILE_TRIGGERS must be a JSON array of nonempty strings"
		if json.Unmarshal([]byte(v), &c.triggers) != nil || c.triggers == nil {
			return settings{}, fmt.Errorf(invalid)
		}
		for i, trigger := range c.triggers {
			c.triggers[i] = strings.ToLower(strings.TrimSpace(trigger))
			if c.triggers[i] == "" {
				return settings{}, fmt.Errorf(invalid)
			}
		}
	}
	return c, nil
}
