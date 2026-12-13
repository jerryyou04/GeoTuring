package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
)

type fakeMonitor struct{}

func (fakeMonitor) Ready(context.Context) bool { return true }

func (fakeMonitor) Rooms(context.Context) (any, error) {
	return map[string]int{"generatedAt": 123}, nil
}

func TestAdminRoutes(t *testing.T) {
	const origin = "https://play.example"
	const path = "/admin/manage_2-rooms"
	t.Setenv("FRONTEND_URL", origin)
	setup := func(slug, password string) http.Handler {
		t.Setenv("ADMIN_URL", slug)
		t.Setenv("ADMIN_PASSWORD", password)
		cfg, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		return handler(cfg, nil, fakeMonitor{})
	}
	h := setup("", "pass")
	request := func(endpoint, body, auth string, want int) map[string]any {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req := httptest.NewRequest(method, endpoint, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("Authorization", auth)
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s = %d, want %d", endpoint, w.Code, want)
		}
		if want == 404 {
			return nil
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != origin {
			t.Fatal(w.Header())
		}
		var data map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	request(path+"/status", "", "", 404)
	h = setup("manage_2-rooms", "  ")
	request(path+"/status", "", "", 404)
	h = setup(" manage_2-rooms ", " pass ")
	request("/admin/other/status", "", "", 404)
	if request(path+"/status", "", "", 200)["enabled"] != true {
		t.Fatal("disabled")
	}
	for _, bad := range []string{`{}`, `{"password":"pass"}`, `{"password":123}`, `{"password":" pass "}{}`, strings.Repeat(" ", 16384) + `{"password":" pass "}`} {
		request(path+"/login", bad, "", 401)
	}
	request(path+"/rooms", "", "", 401)
	request(path+"/history", "", "Bearer "+strings.Repeat("0", 64), 401)
	login := request(path+"/login", `{"password":" pass "}`, "", 200)
	token := login["token"].(string)
	if len(token) != 64 || time.Until(time.UnixMilli(int64(login["expiresAt"].(float64)))) < 11*time.Hour {
		t.Fatal("invalid login response")
	}
	auth := "Bearer " + token
	if request(path+"/rooms", "", auth, 200)["generatedAt"] != 123. {
		t.Fatal("missing rooms")
	}
	history := request(path+"/history", "", auth, 200)
	if history["enabled"] != false || len(history["games"].([]any)) != 0 {
		t.Fatal(history)
	}
	for _, suffix := range []string{"/login", "/rooms", "/history"} {
		req := httptest.NewRequest("OPTIONS", path+suffix, nil)
		req.Header.Set("Origin", origin)
		method, header := "GET", "Authorization"
		if suffix == "/login" {
			method, header = "POST", "Content-Type"
		}
		req.Header.Set("Access-Control-Request-Method", method)
		req.Header.Set("Access-Control-Request-Headers", header)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 204 || !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), header) {
			t.Fatal(suffix, w.Header())
		}
	}
	h = setup("manage_2-rooms", " pass ")
	request(path+"/rooms", "", auth, 401)
}

func TestAdminToken(t *testing.T) {
	var key adminKey
	now := time.Unix(100, 0)
	token, expires := key.issue(now)
	if !key.valid("bearer "+token, now) || expires != now.Add(12*time.Hour).UnixMilli() || key.valid("Bearer "+token, time.UnixMilli(expires)) {
		t.Fatal("expiration")
	}
	for _, bad := range []string{token, "Basic " + token, "Bearer " + token + "0", "Bearer z" + token[1:], "Bearer f" + token[1:], "Bearer " + strings.Repeat("a", 64)} {
		if key.valid(bad, now) {
			t.Fatal("accepted invalid token")
		}
	}
}
