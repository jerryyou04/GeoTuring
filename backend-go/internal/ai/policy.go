package ai

import (
	"strings"
	"time"
	"unicode/utf16"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/realtime"
)

type random interface {
	Float64() float64
	NormFloat64() float64
	IntN(int) int
}

type plan struct {
	quiet     bool // let the existing turn timer lock the round
	instead   bool // lock instead of calling the provider
	signoff   string
	lockAfter time.Duration
	quick     bool
}

var signoffs = []string{
	"gtg", "aight im out", "imma head out", "anyway this was fun",
	"k im out lol", "later", "ok i gotta run", "aight ttyl",
	"alright im gonna bounce", "ok im heading off", "gotta go, was nice talking",
	"aight peace", "k bye lol", "im out, take care", "alright catch you later", "welp im off",
}

func hostile(messages []realtime.Line, triggers []string) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Author == game.Human {
			last := strings.ToLower(messages[i].Text)
			for _, trigger := range triggers {
				if strings.Contains(last, trigger) {
					return true
				}
			}
			break
		}
	}
	return false
}

const sendBuffer = 750 * time.Millisecond

// Mirror backend/aiRuntime.js. Only an already guess-ready round may go
// silent or lock. Otherwise timing out would forfeit the player's game.
func decide(j realtime.AIJob, triggers []string, r random) plan {
	left := j.ChatEndsAt.Sub(j.StartedAt)
	if j.EligibleTurn < 1 || left <= sendBuffer {
		return plan{}
	}
	chance := .10 + .09*float64(j.EligibleTurn-1)
	if left <= 22*time.Second {
		chance += .20
	}
	lock := r.Float64() < min(chance, .72)
	angry := hostile(j.Messages, triggers) && r.Float64() < .55
	if !lock && !angry {
		if left < 13*time.Second {
			switch roll := r.Float64(); {
			case roll < .40:
				return plan{instead: true, lockAfter: 500 * time.Millisecond}
			case roll < .75:
				return plan{quiet: true}
			default:
				return plan{quick: true}
			}
		}
		return plan{}
	}
	var p plan
	mean, deviation := 2200.0, 900.0
	switch {
	case angry:
		mean, deviation = 1100, 450
		p.instead = r.Float64() < .40
	case r.Float64() < .12:
		return plan{quiet: true}
	case r.Float64() < .30:
		p.instead = true
		mean, deviation = 3500, 1400
		if r.Float64() < .20 {
			p.signoff = signoffs[r.IntN(len(signoffs))]
		}
	}
	ms := min(9000, max(500, mean+r.NormFloat64()*deviation))
	p.lockAfter = time.Duration(ms+.5) * time.Millisecond
	return p
}

// Typing starts with the turn. Provider latency and time in the queue count
// toward the target delay, so a slow response does not add another full wait.
func (c settings) typing(j realtime.AIJob, text string, quick bool, now time.Time, r random) (time.Duration, time.Duration) {
	chars := 0
	for _, ch := range text {
		chars += utf16.RuneLen(ch)
	}
	wpm := min(95, max(32, c.wpm+r.NormFloat64()*c.deviation))
	lead := 500 + r.IntN(1201)
	if r.Float64() < .18 {
		lead += 1200 + r.IntN(2301)
	}
	targetMS := float64(lead) + float64(chars)*60000/(wpm*5)
	turnMS := float64(game.DefaultRules().TurnDuration.Milliseconds())
	target := time.Duration(min(turnMS*.82, max(turnMS*.05, targetMS))+.5) * time.Millisecond
	delay := min(target-now.Sub(j.StartedAt), j.Deadline.Sub(now)-sendBuffer)
	if quick {
		delay = min(delay, j.ChatEndsAt.Sub(now)-1500*time.Millisecond)
	}
	return max(0, delay), target
}
