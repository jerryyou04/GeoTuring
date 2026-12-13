package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/realtime"
)

const (
	completionsURL = "https://openrouter.ai/api/v1/chat/completions"
	maxResponse    = 1 << 20
)

type router struct {
	cfg    settings
	client *http.Client
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type request struct {
	Model       string         `json:"model"`
	Messages    []message      `json:"messages"`
	Tokens      int            `json:"max_tokens"`
	Reasoning   map[string]any `json:"reasoning,omitempty"`
	Temperature float64        `json:"temperature"`
	TopP        float64        `json:"top_p"`
	Frequency   float64        `json:"frequency_penalty,omitempty"`
	Presence    float64        `json:"presence_penalty,omitempty"`
	Session     string         `json:"session_id,omitempty"`
}

func reasoning(effort string, guessing bool) map[string]any {
	switch effort {
	case "", "off", "none", "disabled", "false":
		if guessing {
			return nil
		}
		return map[string]any{"enabled": false}
	case "default":
		return nil
	default:
		return map[string]any{"effort": effort}
	}
}

func (r *router) reply(ctx context.Context, j realtime.AIJob) (string, error) {
	cfg := r.cfg.chat
	prompt := r.cfg.chatPrompt.render(j.MatchKey, len(j.Messages) == 0, time.Now())
	messages := make([]message, 1, len(j.Messages)+1)
	messages[0] = message{"system", prompt}
	for _, line := range j.Messages {
		role := "user"
		if line.Author == game.AI {
			role = "assistant"
		}
		messages = append(messages, message{role, line.Text})
	}
	text, err := r.complete(ctx, cfg.timeout, request{
		Model: r.cfg.models[j.Model], Messages: messages, Tokens: cfg.tokens, Reasoning: reasoning(cfg.effort, false),
		Temperature: .86, TopP: .92, Frequency: .35, Presence: .15, Session: j.MatchKey,
	})
	if err != nil {
		return "", err
	}
	if text = normalize(text); text == "" {
		return "", errors.New("empty reply")
	}
	return text, nil
}

func (r *router) guess(ctx context.Context, j realtime.AIJob) (game.AIGuess, error) {
	var transcript strings.Builder
	transcript.WriteString("Transcript:")
	for _, line := range j.Messages {
		if line.Author == game.AI {
			transcript.WriteString("\nYOU: ")
		} else {
			transcript.WriteString("\nTHEM: ")
		}
		transcript.WriteString(line.Text)
	}
	transcript.WriteString("\n\nReturn only the JSON verdict about THEM.")
	cfg := r.cfg.guess
	body := request{Model: r.cfg.models[j.Model], Tokens: cfg.tokens, Reasoning: reasoning(cfg.effort, true),
		Messages: []message{{"system", r.cfg.guessPrompt}, {"user", transcript.String()}}, Temperature: .4, TopP: .9}
	// Retry the verdict once, within the same remaining game deadline.
	var err error
	for range 2 {
		if ctx.Err() != nil {
			return game.AIGuess{Failed: true}, ctx.Err()
		}
		var text string
		text, err = r.complete(ctx, cfg.timeout, body)
		if err == nil {
			if guess, ok := parseGuess(text); ok {
				return guess, nil
			}
			err = errors.New("unusable verdict")
		}
	}
	return game.AIGuess{Failed: true}, err
}

// Errors here may be logged. Never include response content, request headers,
// user text or the underlying transport's error strings.
func (r *router) complete(ctx context.Context, timeout time.Duration, body request) (string, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return "", errors.New("invalid request")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, completionsURL, bytes.NewReader(data))
	if err != nil {
		return "", errors.New("invalid endpoint")
	}
	req.Header.Set("Authorization", "Bearer "+r.cfg.key)
	req.Header.Set("Content-Type", "application/json")
	if r.cfg.site != "" {
		req.Header.Set("HTTP-Referer", r.cfg.site)
	}
	if r.cfg.title != "" {
		req.Header.Set("X-Title", r.cfg.title)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("transport failure")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	var out struct {
		Choices []struct{ Message message }
	}
	if err != nil || len(data) > maxResponse || json.Unmarshal(data, &out) != nil || len(out.Choices) == 0 {
		return "", errors.New("invalid response")
	}
	return out.Choices[0].Message.Content, nil
}

var (
	dashes = regexp.MustCompile(" *[—–] *")
	commas = regexp.MustCompile(", *,")
)

func normalize(raw string) string {
	text := strings.Join(strings.Fields(raw), " ")
	text = dashes.ReplaceAllString(text, ", ")
	text = commas.ReplaceAllString(text, ",")
	text = strings.TrimSpace(strings.Trim(strings.TrimLeft(text, " ,"), "\"'`"))
	// Match the 320 UTF-16 unit chat cap without cutting an emoji in half.
	units := 0
	for i, ch := range text {
		units += utf16.RuneLen(ch)
		if units > 320 {
			text = text[:i]
			break
		}
	}
	return strings.Clone(text)
}

func parseGuess(text string) (game.AIGuess, bool) {
	start, end := strings.IndexByte(text, '{'), strings.LastIndexByte(text, '}')
	var raw map[string]any
	if start < 0 || end <= start || json.Unmarshal([]byte(text[start:end+1]), &raw) != nil {
		return game.AIGuess{}, false
	}
	verdict, _ := raw["verdict"].(string)
	reason, _ := raw["reason"].(string)
	var guess game.Guess
	switch strings.ToLower(verdict) {
	case "human":
		guess.Identity = game.Human
		lat, latOK := number(raw["latitude"])
		lng, lngOK := number(raw["longitude"])
		pin := game.Pin{Lat: lat, Lng: lng}
		if latOK && lngOK && pin.Valid() {
			guess.Pin = &pin
		}
	case "ai":
		guess.Identity = game.AI
		model, _ := raw["model"].(string)
		guess.Model = game.ModelFamily(model)
	default:
		return game.AIGuess{}, false
	}
	// The game validates model families and filters self-referential reasons.
	return game.AIGuess{Guess: guess, Explanation: reason}, true
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	default:
		return 0, false
	}
}
