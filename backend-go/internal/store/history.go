package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/geo"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
)

type Message struct {
	ID       string           `json:"id,omitempty"`
	ClientID string           `json:"clientMessageId,omitempty"`
	Author   game.Perspective `json:"author"`
	Text     string           `json:"text"`
	SentAt   int64            `json:"sentAt"`
}

type Pin struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

type Place = geo.Place

type Entry struct {
	PlayerID                 string    `json:"playerId,omitempty"`
	SessionID                string    `json:"sessionId"`
	PlayedAt                 string    `json:"playedAt"`
	OpponentType             string    `json:"opponentType"`
	IdentityGuess            *string   `json:"identityGuess"`
	CorrectIdentity          bool      `json:"correctIdentity"`
	ReadEarned               float64   `json:"readEarned"`
	ReadPossible             float64   `json:"readPossible"`
	RoundType                string    `json:"roundType"`
	RoundEarned              float64   `json:"roundEarned"`
	RoundPossible            float64   `json:"roundPossible"`
	DistanceKM               *int      `json:"distanceKm"`
	ModelFamily              *string   `json:"modelFamily"`
	ModelFamilyGuess         *string   `json:"modelFamilyGuess"`
	ActualRegion             *string   `json:"actualRegion"`
	ActualCountry            *string   `json:"actualCountry"`
	ActualLocation           *Pin      `json:"actualLocation"`
	OpponentActualLocation   *Pin      `json:"opponentActualLocation"`
	GuessLocation            *Pin      `json:"guessLocation"`
	GuessPlace               *Place    `json:"guessPlace"`
	OpponentIdentityGuess    *string   `json:"opponentIdentityGuess"`
	OpponentCorrectIdentity  *bool     `json:"opponentCorrectIdentity"`
	OpponentDistanceKM       *int      `json:"opponentDistanceKm"`
	OpponentModelFamilyGuess *string   `json:"opponentModelFamilyGuess"`
	OpponentExplanation      *string   `json:"opponentExplanation"`
	OpponentGuessLocation    *Pin      `json:"opponentGuessLocation"`
	OpponentGuessPlace       *Place    `json:"opponentGuessPlace"`
	MessageCount             int       `json:"messageCount"`
	Transcript               []Message `json:"transcript"`
}

const insert = `INSERT INTO game_history (
	player_id, session_id, played_at, opponent_type, identity_guess, correct_identity,
	read_earned, read_possible, round_type, round_earned, round_possible,
	distance_km, model_family, model_family_guess, actual_region, actual_country,
	guess_location_lat, guess_location_lng, actual_location_lat, actual_location_lng,
	opponent_actual_location_lat, opponent_actual_location_lng,
	opponent_identity_guess, opponent_correct_identity, opponent_distance_km,
	opponent_model_family_guess, opponent_explanation,
	opponent_guess_location_lat, opponent_guess_location_lng, transcript, message_count,
	guess_place, opponent_guess_place
) VALUES (
	$1,$2,$3,$4,$5,$6,$7,1,$8,$9,1,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,
	$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31
) ON CONFLICT (player_id,session_id) DO NOTHING`

// PostgreSQL text and JSONB reject the null character, including inside a
// valid JSON string. Keep a single bad character from poisoning the batch.
func clean(s string) string { return strings.ReplaceAll(s, "\x00", "�") }

func nullable[T ~string](s T) *string {
	if s == "" {
		return nil
	}
	v := clean(string(s))
	return &v
}

func coords(p *game.Pin) (*float64, *float64) {
	if p == nil {
		return nil, nil
	}
	return &p.Lat, &p.Lng
}

func queuePlayer(batch *pgx.Batch, at time.Time, p session.PlayerResult) {
	v := p.View
	r := v.Result
	transcript := make([]Message, len(v.Messages))
	for i, m := range v.Messages {
		transcript[i] = Message{ID: m.ID, Author: m.Author, Text: clean(m.Text), SentAt: m.SentAt.UnixMilli()}
		if m.Author == game.Self {
			transcript[i].ClientID = clean(m.ClientID)
		}
	}
	var region, country *string
	var lat, lng *float64
	if loc := r.Actual.Location; loc != nil {
		region, country = nullable(loc.Region), nullable(loc.Country)
		lat, lng = coords(&loc.Pin)
	}
	glat, glng := coords(r.Guess.Pin)
	var other game.Guess
	var correct *bool
	if r.OpponentGuess != nil {
		other = *r.OpponentGuess
		human := other.Identity == game.Human
		correct = &human
		if other.Identity != game.AI {
			other.Model = ""
		}
	}
	olat, olng := coords(other.Pin)
	_, ownPlace := p.Places.Self.Result()
	_, otherPlace := p.Places.Opponent.Result()
	batch.Queue(insert, string(p.Player), v.GameID, at, string(r.Actual.Kind), nullable(r.Guess.Identity), r.Score.Read == 1,
		r.Score.Read, string(r.Score.Type), r.Score.Round, r.Score.DistanceKM, nullable(r.Actual.Model), nullable(r.Guess.Model),
		region, country, glat, glng, lat, lng, r.OwnLocation.Lat, r.OwnLocation.Lng,
		nullable(other.Identity), correct, r.OpponentDistanceKM(), nullable(other.Model), nullable(r.OpponentExplanation),
		olat, olng, transcript, len(transcript), ownPlace, otherPlace)
}

const historyColumns = `
	session_id, played_at, opponent_type, identity_guess, correct_identity,
	read_earned::float8, read_possible::float8, round_type, round_earned::float8, round_possible::float8,
	distance_km, model_family, model_family_guess, actual_region, actual_country,
	guess_location_lat, guess_location_lng, actual_location_lat, actual_location_lng,
	opponent_actual_location_lat, opponent_actual_location_lng,
	opponent_identity_guess, opponent_correct_identity, opponent_distance_km,
	opponent_model_family_guess, opponent_explanation,
	opponent_guess_location_lat, opponent_guess_location_lng,
	guess_place, opponent_guess_place, transcript, message_count`

const historySQL = "SELECT ''::text," + historyColumns + " FROM game_history WHERE player_id=$1 ORDER BY played_at DESC,id DESC LIMIT 100"

func (s *Store) History(ctx context.Context, id string) ([]Entry, error) {
	out := []Entry{}
	if !s.HistoryEnabled() {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.db.Query(ctx, historySQL, id)
	if err != nil {
		return nil, err
	}
	return readHistory(rows)
}

// Only this authenticated query selects player IDs. Count and page use the
// same snapshot even when a batch of new rounds commits between reads.
func (s *Store) AdminHistory(ctx context.Context, filter string, limit, offset int64) (int64, []Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	const from = " FROM game_history WHERE $1::text='' OR strpos(lower(player_id),lower($1))>0"
	var total int64
	if err = tx.QueryRow(ctx, "SELECT count(*)"+from, filter).Scan(&total); err != nil {
		return 0, nil, err
	}
	rows, err := tx.Query(ctx, "SELECT player_id,"+historyColumns+from+" ORDER BY played_at DESC,id DESC LIMIT $2 OFFSET $3", filter, limit, offset)
	if err != nil {
		return 0, nil, err
	}
	entries, err := readHistory(rows)
	if err != nil {
		return 0, nil, err
	}
	return total, entries, tx.Commit(ctx)
}

func readHistory(rows pgx.Rows) ([]Entry, error) {
	out := []Entry{}
	defer rows.Close()
	for rows.Next() {
		var e Entry
		var at time.Time
		var glat, glng, lat, lng, mylat, mylng, olat, olng *float64
		var place, other, chat []byte
		if err := rows.Scan(&e.PlayerID, &e.SessionID, &at, &e.OpponentType, &e.IdentityGuess, &e.CorrectIdentity,
			&e.ReadEarned, &e.ReadPossible, &e.RoundType, &e.RoundEarned, &e.RoundPossible,
			&e.DistanceKM, &e.ModelFamily, &e.ModelFamilyGuess, &e.ActualRegion, &e.ActualCountry,
			&glat, &glng, &lat, &lng, &mylat, &mylng, &e.OpponentIdentityGuess, &e.OpponentCorrectIdentity,
			&e.OpponentDistanceKM, &e.OpponentModelFamilyGuess, &e.OpponentExplanation, &olat, &olng,
			&place, &other, &chat, &e.MessageCount); err != nil {
			return nil, err
		}
		e.PlayedAt = at.UTC().Format("2006-01-02T15:04:05.000Z")
		e.GuessLocation, e.ActualLocation = pin(glat, glng), pin(lat, lng)
		e.OpponentActualLocation, e.OpponentGuessLocation = pin(mylat, mylng), pin(olat, olng)
		e.GuessPlace, e.OpponentGuessPlace = readPlace(place), readPlace(other)
		if json.Unmarshal(chat, &e.Transcript) != nil || e.Transcript == nil {
			e.Transcript = []Message{}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func pin(lat, lng *float64) *Pin {
	if lat == nil || lng == nil || !(game.Pin{Lat: *lat, Lng: *lng}).Valid() {
		return nil
	}
	return &Pin{*lat, *lng}
}

// Match the frontend's JavaScript character limits without splitting emoji.
func short(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	for i, r := range s {
		limit -= utf16.RuneLen(r)
		if limit < 0 {
			return s[:i]
		}
	}
	return s
}

func readPlace(raw []byte) *Place {
	var encoded string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &encoded) == nil {
		raw = []byte(encoded)
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	part := func(key string, n int) string { v, _ := fields[key].(string); return short(v, n) }
	p := &Place{Label: part("label", 320), City: part("city", 160), Region: part("region", 160), Country: part("country", 160)}
	if p.Label == "" {
		return nil
	}
	if fields["city"] == nil {
		p.City = part("locality", 160)
	}
	code := strings.ToUpper(part("countryCode", 3))
	if len(code) >= 2 && strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
		p.CountryCode = code
	}
	return p
}
