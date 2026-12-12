package game

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

type PlayerID string
type Identity string
type ModelFamily string

const (
	Human Identity = "Human"
	AI    Identity = "AI"

	ChatGPT ModelFamily = "ChatGPT"
	Gemini  ModelFamily = "Gemini"
	Claude  ModelFamily = "Claude"
	Grok    ModelFamily = "Grok"
)

func (m ModelFamily) valid() bool {
	switch m {
	case ChatGPT, Gemini, Claude, Grok:
		return true
	}
	return false
}

// Player describes a stable seat, independent of a tab or socket. Only human
// seats have a location. Only AI seats have a model.
type Player struct {
	ID       PlayerID
	Kind     Identity
	Location *Location
	Model    ModelFamily
}

func normalizePlayer(p Player) (Player, error) {
	if strings.TrimSpace(string(p.ID)) == "" {
		return Player{}, errors.New("game: missing player ID")
	}
	switch p.Kind {
	case Human:
		if p.Location == nil || !p.Location.Pin.Valid() || p.Model != "" {
			return Player{}, errors.New("game: invalid human participant")
		}
		location := p.Location.Rough()
		p.Location = &location
	case AI:
		if !p.Model.valid() || p.Location != nil {
			return Player{}, errors.New("game: invalid AI participant")
		}
	default:
		return Player{}, errors.New("game: unknown participant kind")
	}
	return p, nil
}

// Match JavaScript's trim and UTF-16 limits without splitting a surrogate
// pair. A short substring must not retain a large incoming request buffer.
func cleanText(s string, limit int) string {
	s = strings.TrimFunc(s, func(r rune) bool {
		// ECMAScript includes the byte order mark and excludes NEXT LINE.
		return r == '\uFEFF' || (r != '\u0085' && unicode.IsSpace(r))
	})
	if !utf8.ValidString(s) {
		return ""
	}
	for i, r := range s {
		limit -= utf16.RuneLen(r)
		if limit < 0 {
			s = s[:i]
			break
		}
	}
	return strings.Clone(s)
}
