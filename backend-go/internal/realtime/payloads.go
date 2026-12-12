package realtime

import (
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

// Convert only public fields to the browser contract in frontend/src/types.ts.
// Domain objects contain private IDs and use time.Time, unlike the wire API.
func millis(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at.UnixMilli()
}

func message(m game.Message) object {
	out := object{"id": m.ID, "author": m.Author, "text": m.Text, "sentAt": m.SentAt.UnixMilli()}
	if m.ClientID != "" && m.Author == game.Self {
		out["clientMessageId"] = m.ClientID
	}
	return out
}

func counts(s game.State) object {
	return object{"player": s.OwnMessages, "partner": s.PartnerMessages}
}

func turn(s game.State) object {
	return object{"sessionId": s.GameID, "serverNow": time.Now().UnixMilli(), "currentTurn": s.Turn.Owner,
		"turnEndsAt": millis(s.Turn.EndsAt), "counts": counts(s), "required": s.Required,
		"canGuessEarly": false, "canAbort": false}
}

func created(s game.State) object {
	return object{"sessionId": s.GameID, "serverNow": time.Now().UnixMilli(),
		"chatStartsAt": millis(s.ChatStartsAt), "chatEndsAt": millis(s.ChatEndsAt),
		"chatSeconds": s.ChatEndsAt.Sub(s.ChatStartsAt).Seconds(), "intro": "An anonymous participant has joined."}
}

func resumed(v game.View) object {
	out := created(v.State)
	messages := make([]object, len(v.Messages))
	for i, m := range v.Messages {
		messages[i] = message(m)
	}
	out["messages"] = messages
	out["chatLocked"] = v.Phase == game.Guessing || v.Phase == game.Completed
	out["finalGuessEndsAt"] = millis(v.GuessEndsAt)
	out["submitted"] = v.Result != nil
	out["turnState"] = turn(v.State)
	return out
}

func locked(s game.State, text string) object {
	return object{"sessionId": s.GameID, "serverNow": time.Now().UnixMilli(), "guessEndsAt": millis(s.GuessEndsAt), "message": text}
}

func lockText(event game.Event, viewer game.PlayerID) string {
	switch event.Reason {
	case game.ChatExpired:
		return "Time ran out, so the chat is locked. Make your final read."
	case game.TurnExpired:
		return "The turn timer expired, so the chat is locked. Make your final read."
	}
	if event.Player == viewer {
		return "You locked the chat. Make your final read."
	}
	return "Your partner locked the chat. Make your final read."
}

func abortText(reason game.Reason) string {
	switch reason {
	case game.TurnExpired:
		return "The round auto-aborted because the turn timer expired before enough messages were exchanged."
	case game.AIUnavailable:
		return "The AI service is temporarily unavailable. This round was not scored. Please try again."
	default:
		return "The round ended because time ran out before enough messages were exchanged."
	}
}

func guess(g *game.Guess) object {
	if g == nil {
		return nil
	}
	out := object{"identityGuess": nil, "modelFamilyGuess": nil, "locationGuess": nil, "submitted": g.Identity != "",
		"locationPlace": nil, "locationPlaceStatus": "unavailable"}
	if g.Identity != "" {
		out["identityGuess"] = g.Identity
	}
	if g.Model != "" {
		out["modelFamilyGuess"] = g.Model
	}
	if g.Pin != nil {
		out["locationGuess"] = object{"lat": g.Pin.Lat, "lng": g.Pin.Lng}
	}
	return out
}

func actual(v game.Reveal) object {
	out := object{"participantType": v.Kind}
	if l := v.Location; l != nil {
		out["region"] = l.Region
		out["country"] = l.Country
		out["lat"] = l.Lat
		out["lng"] = l.Lng
	} else if v.Kind == game.AI {
		out["modelFamily"] = v.Model
	}
	return out
}

func opponent(id string, r *game.Result) object {
	out := object{"sessionId": id, "opponentGuess": guess(r.OpponentGuess), "opponentExplanation": nil}
	if r.OpponentExplanation != "" {
		out["opponentExplanation"] = r.OpponentExplanation
	}
	return out
}

func result(s game.State, r *game.Result) object {
	out := opponent(s.GameID, r)
	out["correctIdentity"] = r.Score.Read == 1
	out["score"] = object{
		"read":  object{"earned": r.Score.Read, "possible": 1},
		"round": object{"earned": r.Score.Round, "possible": 1, "type": r.Score.Type},
	}
	out["distanceKm"] = r.Score.DistanceKM
	out["guess"] = guess(&r.Guess)
	out["opponentPending"] = r.OpponentStatus == game.Pending
	out["opponentGuessEndsAt"] = millis(s.GuessEndsAt)
	out["actual"] = actual(r.Actual)
	out["opponentActual"] = actual(game.Reveal{Kind: game.Human, Location: &r.OwnLocation})
	out["explanation"] = r.Explanation
	return out
}
