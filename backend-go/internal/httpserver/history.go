package httpserver

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/store"
)

var browserID = regexp.MustCompile("^[a-zA-Z0-9_-]{8,80}$")

func registerHistory(mux *http.ServeMux, s *store.Store) {
	mux.HandleFunc("GET /api/history", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("playerId")
		if !browserID.MatchString(id) {
			writeJSON(w, 400, map[string]string{"error": "playerId_required"})
			return
		}
		rows, err := s.History(r.Context(), id)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "history_unavailable"})
			return
		}
		writeJSON(w, 200, map[string]any{"enabled": s.HistoryEnabled(), "games": rows})
	})
	mux.HandleFunc("GET /api/leaderboard", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		page, err := s.Leaderboard(r.Context(), positive(q.Get("page"), 1), positive(q.Get("pageSize"), 25))
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "leaderboard_unavailable"})
			return
		}
		writeJSON(w, 200, page)
	})
	mux.HandleFunc("POST /api/name", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			PlayerID string `json:"playerId"`
			Name     string `json:"name"`
		}
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if err != nil || media != "application/json" || json.Unmarshal(body, &input) != nil || !browserID.MatchString(input.PlayerID) {
			writeJSON(w, 400, map[string]string{"error": "invalid_player"})
			return
		}
		name := store.DisplayName(input.Name)
		if err := s.SetName(r.Context(), input.PlayerID, name); err != nil {
			writeJSON(w, 503, map[string]string{"error": "name_unavailable"})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "enabled": s.LeaderboardEnabled(), "name": name})
	})
}

// Match Number.parseInt for query strings and cap before computing offsets.
func positive(raw string, fallback int64) int64 {
	raw = strings.TrimSpace(raw)
	i := 0
	if len(raw) > 0 && (raw[0] == '+' || raw[0] == '-') {
		i++
	}
	start := i
	for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
		i++
	}
	if i == start {
		return fallback
	}
	n, _ := strconv.ParseInt(raw[:i], 10, 64)
	return max(1, min(n, 1<<53-1))
}
