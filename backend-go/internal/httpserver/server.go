package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/store"
)

type socketMonitor interface {
	roomMonitor
	Ready(context.Context) bool
}

type socketServer interface {
	http.Handler
	socketMonitor
}

func New(cfg config.Config, sockets socketServer, storage *store.Store) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("/socket.io/", sockets)
	mux.Handle("/socket.io", sockets)
	mux.Handle("/", handler(cfg, storage, sockets))
	return &http.Server{
		Addr:              net.JoinHostPort("", cfg.Port),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

func NewHandler(frontendOrigin string, storage *store.Store) http.Handler {
	return handler(config.Config{FrontendOrigin: frontendOrigin}, storage, nil)
}

func handler(cfg config.Config, storage *store.Store, monitor socketMonitor) http.Handler {
	mux := http.NewServeMux()
	registerHistory(mux, storage)
	if cfg.AdminPath != "" {
		registerAdmin(mux, cfg, storage, monitor)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"name":   "GeoTuring API",
			"status": "ok",
		})
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	// Keep process liveness separate from traffic admission. Report only a
	// boolean so this endpoint can be exposed to a load balancer.
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		ready := (monitor == nil || monitor.Ready(ctx)) && storage.Ready(ctx) && ctx.Err() == nil
		status := http.StatusOK
		if !ready {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]bool{"ready": ready})
	})
	return cors(cfg.FrontendOrigin, mux)
}

// Serve stops accepting connections on cancellation and lets active HTTP
// requests finish within shutdownTimeout. The socket server is registered
// separately for shutdown because upgraded connections are no longer HTTP.
func Serve(ctx context.Context, server *http.Server, listener net.Listener, shutdownTimeout time.Duration) error {
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(listener)
	}()

	select {
	case err := <-serveErr:
		return normalizeServeError(err)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			closeErr := server.Close()
			<-serveErr
			return fmt.Errorf("HTTP shutdown: %w", errors.Join(err, closeErr))
		}
		return normalizeServeError(<-serveErr)
	}
}

func normalizeServeError(err error) error {
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func cors(frontendOrigin string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if frontendOrigin != "*" {
			w.Header().Add("Vary", "Origin")
		}
		origin := r.Header.Get("Origin")
		allowed := origin != "" && (frontendOrigin == "*" || origin == frontendOrigin)
		if allowed {
			w.Header().Set("Access-Control-Allow-Origin", frontendOrigin)
		}

		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			w.Header().Add("Vary", "Access-Control-Request-Method")
			w.Header().Add("Vary", "Access-Control-Request-Headers")
			if !allowed {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "origin_not_allowed"})
				return
			}
			method := r.Header.Get("Access-Control-Request-Method")
			if (r.URL.Path == "/api/name" || adminLogin.MatchString(r.URL.Path)) && method == http.MethodPost {
				w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if method != http.MethodGet && method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD, OPTIONS")
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
				return
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
			if adminRead.MatchString(r.URL.Path) {
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			} else {
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost && origin != "" && !allowed {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "origin_not_allowed"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	// A disconnected client cannot receive another response after WriteHeader.
	_ = json.NewEncoder(w).Encode(value)
}
