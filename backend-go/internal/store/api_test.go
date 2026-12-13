package store_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/httpserver"
)

func api(t *testing.T, h http.Handler, path, body string, status int) map[string]any {
	t.Helper()
	method := "GET"
	if body != "" {
		method = "POST"
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:5173")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var v map[string]any
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &v) != nil {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
	return v
}

func TestDisabledStorage(t *testing.T) {
	s := open(t, "", "", 10)
	defer closeStore(t, s)
	if s.Recorder() != nil {
		t.Fatal("disabled storage reserved game slots")
	}
	h := httpserver.NewHandler("*", s)
	a := api(t, h, "/api/history?playerId=player-A", "", 200)
	if a["enabled"] != false || len(a["games"].([]any)) != 0 {
		t.Fatal(a)
	}
	b := api(t, h, "/api/leaderboard?page=4&pageSize=999", "", 200)
	if b["enabled"] != false || b["page"] != 4. || b["pageSize"] != 100. || len(b["players"].([]any)) != 0 {
		t.Fatal(b)
	}
	c := api(t, h, "/api/name", `{"playerId":"player-A","name":" A   Name "}`, 200)
	if c["enabled"] != false || c["name"] != "A Name" || c["ok"] != true {
		t.Fatal(c)
	}
	api(t, h, "/api/history", "", 400)
	api(t, h, "/api/history?playerId=player-A%2F", "", 400)
	for _, raw := range []string{`{"playerId":"bad"}`, `{"playerId":"player-A"}{}`, strings.Repeat("x", 5000)} {
		api(t, h, "/api/name", raw, 400)
	}
}

func TestLeaderboardAndName(t *testing.T) {
	r := miniredis.RunT(t)
	s := open(t, "", "redis://"+r.Addr(), 20)
	defer closeStore(t, s)
	h := httpserver.NewHandler("http://localhost:5173", s)
	req := httptest.NewRequest("OPTIONS", "/api/name", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	req.Header.Set("Access-Control-Request-Method", "POST")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 204 || rec.Header().Get("Access-Control-Allow-Headers") != "Content-Type" {
		t.Fatal("name preflight failed")
	}
	for _, id := range []string{"aaaabbbb", "bbbbcccc", "ccccdddd"} {
		r.ZAdd("lb:games", 4, id)
		r.HSet("lb:read", id, "3")
	}
	raw := `{"playerId":"aaaabbbb","name":"   Alex    Smith 12345678😀 "}`
	name := api(t, h, "/api/name", raw, 200)
	if name["name"] != "Alex Smith 12345678" || name["enabled"] != true {
		t.Fatal(name)
	}
	first := api(t, h, "/api/leaderboard?page=-1&pageSize=2", "", 200)
	if first["total"] != 3. || first["totalPages"] != 2. || first["page"] != 1. || first["pageSize"] != 2. {
		t.Fatal(first)
	}
	row := first["players"].([]any)[0].(map[string]any)
	if len(row) != 4 || row["name"] != "Player-cccc" || row["rank"] != 1. || row["readAccuracy"] != .75 {
		t.Fatal(row)
	}
	last := api(t, h, "/api/leaderboard?page=9999999999999999999999&pageSize=2", "", 200)
	row = last["players"].([]any)[0].(map[string]any)
	if last["page"] != 2. || row["rank"] != 3. || row["name"] != name["name"] {
		t.Fatal(last)
	}
	r.SetError("private failure")
	if got := api(t, h, "/api/leaderboard", "", 500); got["error"] != "leaderboard_unavailable" {
		t.Fatal(got)
	}
	if got := api(t, h, "/api/name", raw, 503); got["error"] != "name_unavailable" {
		t.Fatal(got)
	}
}
