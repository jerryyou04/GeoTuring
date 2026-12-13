package httpserver

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/store"
)

// Apply CORS uniformly to candidate paths, without revealing which one is
// configured. Actual handlers only exist under the configured path.
var (
	adminLogin = regexp.MustCompile("^/admin/[a-zA-Z0-9_-]{1,128}/login$")
	adminRead  = regexp.MustCompile("^/admin/[a-zA-Z0-9_-]{1,128}/(rooms|history)$")
)

type roomMonitor interface {
	Rooms(context.Context) (any, error)
}

// Keep the existing 64-character token format without a growing token map.
// Single-process keys rotate on restart. Replicas share a signing key.
type adminKey [32]byte

func (k adminKey) signature(data []byte) []byte {
	mac := hmac.New(sha256.New, k[:])
	mac.Write(data)
	return mac.Sum(nil)[:16]
}

func (k adminKey) issue(now time.Time) (string, int64) {
	var token [32]byte
	expires := now.Add(12 * time.Hour).UnixMilli()
	binary.BigEndian.PutUint64(token[:8], uint64(expires))
	rand.Read(token[8:16])
	copy(token[16:], k.signature(token[:16]))
	return hex.EncodeToString(token[:]), expires
}

func (k adminKey) valid(header string, now time.Time) bool {
	scheme, value, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || len(value) != 64 {
		return false
	}
	token, err := hex.DecodeString(value)
	return err == nil && hmac.Equal(token[16:], k.signature(token[:16])) &&
		int64(binary.BigEndian.Uint64(token[:8])) > now.UnixMilli()
}

func registerAdmin(mux *http.ServeMux, cfg config.Config, db *store.Store, monitor roomMonitor) {
	var key adminKey
	if cfg.Cluster.RedisURL != "" {
		key = cfg.AdminSigningKey()
	} else {
		rand.Read(key[:])
	}
	protect := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !key.valid(r.Header.Get("Authorization"), time.Now()) {
				writeJSON(w, 401, map[string]string{"error": "Admin login required."})
				return
			}
			fn(w, r)
		}
	}
	mux.HandleFunc("GET "+cfg.AdminPath+"/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]bool{"enabled": true})
	})
	mux.HandleFunc("POST "+cfg.AdminPath+"/login", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Password string `json:"password"`
		}
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
		if err != nil || media != "application/json" || json.Unmarshal(body, &input) != nil || !cfg.ValidAdminPassword(input.Password) {
			writeJSON(w, 401, map[string]string{"error": "Invalid admin login."})
			return
		}
		token, expires := key.issue(time.Now())
		writeJSON(w, 200, map[string]any{"token": token, "expiresAt": expires})
	})
	mux.HandleFunc("GET "+cfg.AdminPath+"/rooms", protect(func(w http.ResponseWriter, r *http.Request) {
		if monitor == nil {
			writeJSON(w, 503, map[string]string{"error": "rooms_unavailable"})
			return
		}
		data, err := monitor.Rooms(r.Context())
		if err != nil {
			writeJSON(w, 503, map[string]string{"error": "rooms_unavailable"})
			return
		}
		writeJSON(w, 200, data)
	}))
	mux.HandleFunc("GET "+cfg.AdminPath+"/history", protect(func(w http.ResponseWriter, r *http.Request) {
		if !db.HistoryEnabled() {
			writeJSON(w, 200, map[string]any{"enabled": false, "page": 1, "pageSize": 0, "total": 0, "games": []store.Entry{}})
			return
		}
		q := r.URL.Query()
		size := min(100, positive(q.Get("pageSize"), 25))
		page := min(100000, positive(q.Get("page"), 1))
		filter := []rune(strings.TrimSpace(q.Get("playerId")))
		total, rows, err := db.AdminHistory(r.Context(), string(filter[:min(len(filter), 64)]), size, (page-1)*size)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "history_unavailable"})
			return
		}
		writeJSON(w, 200, map[string]any{"enabled": true, "page": page, "pageSize": size, "total": total, "games": rows})
	}))
}
