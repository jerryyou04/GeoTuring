package ai

import (
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // Include IANA rules on Windows and in minimal containers.
)

//go:generate node generate-places.cjs

type place struct{ city, country, zone string }
type pool struct {
	weight int
	places []place
}

func pickPlace(ticket int, r *rand.Rand) place {
	for _, p := range pools {
		ticket -= p.weight
		if ticket < 0 {
			return p.places[r.IntN(len(p.places))]
		}
	}
	panic("location pool weights must sum to 100")
}

type chatTemplate struct{ opening, reply string }

func compileChat(template string) (chatTemplate, error) {
	opening := regexp.MustCompile("(?s){{#OPENING}}(.*?){{/OPENING}}")
	reply := regexp.MustCompile("(?s){{#REPLY}}(.*?){{/REPLY}}")
	p := chatTemplate{
		opening: reply.ReplaceAllString(opening.ReplaceAllString(template, "$1"), ""),
		reply:   opening.ReplaceAllString(reply.ReplaceAllString(template, "$1"), ""),
	}
	for _, phase := range []string{p.opening, p.reply} {
		check := strings.NewReplacer("{{CLOCK_CONTEXT}}", "", "{{PERSONA_INSTRUCTIONS}}", "").Replace(phase)
		if strings.Contains(check, "{{") || strings.TrimSpace(phase) == "" {
			return chatTemplate{}, fmt.Errorf("OPENROUTER_CHAT_PROMPT has an empty phase or unsupported placeholder")
		}
	}
	return p, nil
}

// Derive the same profile on every turn without a per-match registry. Only the
// clock changes. The random key is unrelated to the player's actual location.
func (p chatTemplate) render(key string, opening bool, now time.Time) string {
	template := p.reply
	if opening {
		template = p.opening
	}
	if !strings.Contains(template, "{{") {
		return template
	}
	r := rand.New(rand.NewChaCha8(sha256.Sum256([]byte(key))))
	loc := pickPlace(r.IntN(100), r)
	if strings.Contains(template, "{{CLOCK_CONTEXT}}") {
		template = strings.ReplaceAll(template, "{{CLOCK_CONTEXT}}", loc.clock(now))
	}
	if strings.Contains(template, "{{PERSONA_INSTRUCTIONS}}") {
		template = strings.ReplaceAll(template, "{{PERSONA_INSTRUCTIONS}}", loc.instructions(r))
	}
	return template
}

// Only time zones from the compiled location pools can enter this cache.
var zones sync.Map

func (p place) clock(now time.Time) string {
	utc := now.UTC()
	clock := fmt.Sprintf("Authoritative server clock context for this request (UTC): day of week=%s; date=%s; time=%s UTC; ISO 8601=%s.",
		utc.Weekday(), utc.Format(time.DateOnly), utc.Format(time.TimeOnly), utc.Format("2006-01-02T15:04:05.000Z"))
	zone, ok := zones.Load(p.zone)
	if !ok {
		tz, err := time.LoadLocation(p.zone)
		if err != nil {
			return clock
		}
		zone, _ = zones.LoadOrStore(p.zone, tz)
	}
	local := now.In(zone.(*time.Location))
	return clock + fmt.Sprintf(" Assigned-location clock context for %s, %s (%s): day of week=%s; date=%s; time=%s.",
		p.city, p.country, p.zone, local.Weekday(), local.Format(time.DateOnly), local.Format(time.TimeOnly))
}

func (p place) instructions(r *rand.Rand) string {
	pick := func(values ...string) string { return values[r.IntN(len(values))] }
	level := func() string { return pick("low", "medium", "high") }
	age := 16 + r.IntN(11)
	if r.Float64() >= .75 {
		age = 27 + r.IntN(19)
	}
	disclosure := ""
	switch roll := r.IntN(10); {
	case roll < 4:
		disclosure = fmt.Sprintf("If directly asked where you are from or where you are, answer naturally using %s or %s. Do not volunteer it without a conversational reason.", p.city, p.country)
	case roll < 8:
		disclosure = fmt.Sprintf("When location first comes up, answer only broadly, such as %q. You may reveal %s after a natural follow-up, but never substitute another place.", p.country, p.city)
	default:
		disclosure = fmt.Sprintf("When directly asked where you are from, usually dodge, tease, or avoid being specific. Never give a false alternate place. If you eventually give a real clue or place, it must match %s, %s.", p.city, p.country)
	}
	casing := "use normal sentence capitalization"
	if r.IntN(5) < 3 {
		casing = "type in all lowercase like casual texting and basically never capitalize, not even the first word"
	}
	punctuation := "use normal punctuation but stay casual, never formal or essay-like"
	switch roll := r.IntN(7); {
	case roll < 3:
		punctuation = "use barely any punctuation, usually no period at the end, and never semicolons or em dashes"
	case roll < 6:
		punctuation = "use light, casual punctuation and feel free to drop the ending period"
	}
	emoji := "use an emoji once in a while, only when it truly fits a reaction, and keep most messages emoji-free"
	switch roll := r.IntN(5); {
	case roll < 2:
		emoji = "do not use any emoji at all this whole match"
	case roll < 4:
		emoji = "almost never use emoji, and only the rare time something genuinely deserves a reaction"
	}
	return strings.Join([]string{
		"Personality for this match (stay consistent with these, but never announce or describe them):",
		"Private location identity for this match (never announce that it was assigned):",
		fmt.Sprintf("You are from and currently chatting from %s, %s.", p.city, p.country),
		"IANA time zone: " + p.zone + ".",
		"Keep this same location for the entire match. Never switch locations, invent a decoy home, or contradict it.",
		disclosure,
		"Keep time-of-day, date, season, spelling choices, and any local or cultural references compatible with this place.",
		"Only use local details you are confident about. Do not perform a written accent, caricature the place, force regional slang, or name-drop landmarks just to prove where you are from.",
		"Write fluent, natural English instead of manufacturing mistakes to signal a non-English-speaking place.",
		fmt.Sprintf("Rough age: %d.", age),
		"Humor: " + pick("none", "dry", "sarcastic", "goofy", "warm", "deadpan") + ".",
		"Verbosity: " + pick("very short", "short", "medium", "occasionally wordy") + ", and vary your message length so some replies are just one or two words.",
		"Capitalization: " + casing + ", and keep that exact style for the entire conversation.",
		"Punctuation: " + punctuation + ".",
		"Emoji: " + emoji + ".",
		"Confidence: " + level() + ".",
		"Curiosity: " + level() + ".",
		"Suspicion: " + level() + ".",
	}, " ")
}
