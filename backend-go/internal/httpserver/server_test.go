package httpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
)

type unavailableMonitor struct{ fakeMonitor }

func (unavailableMonitor) Ready(context.Context) bool { return false }

func TestReadinessWithoutAdmin(t *testing.T) {
	h := handler(config.Config{}, nil, unavailableMonitor{})
	for path, want := range map[string]int{"/ready": 503, "/health": 200} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s status = %d, want %d", path, rec.Code, want)
		}
	}
}

func TestRoutes(t *testing.T) {
	handler := NewHandler("http://localhost:5173", nil)
	tests := []struct {
		method string
		path   string
		status int
		body   string
	}{
		{http.MethodGet, "/", http.StatusOK, `{"name":"GeoTuring API","status":"ok"}`},
		{http.MethodGet, "/health", http.StatusOK, `{"ok":true}`},
		{http.MethodGet, "/ready", http.StatusOK, `{"ready":true}`},
		{http.MethodPost, "/ready", http.StatusMethodNotAllowed, ""},
		{http.MethodHead, "/health", http.StatusOK, ""},
		{http.MethodGet, "/missing", http.StatusNotFound, ""},
		{http.MethodGet, "/health/extra", http.StatusNotFound, ""},
		{http.MethodGet, "/socket.io/", http.StatusNotFound, ""},
		{http.MethodPost, "/health", http.StatusMethodNotAllowed, ""},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(tt.method, tt.path, nil))
			if recorder.Code != tt.status {
				t.Fatalf("status = %d, want %d", recorder.Code, tt.status)
			}
			if tt.body != "" {
				if got := strings.TrimSpace(recorder.Body.String()); got != tt.body {
					t.Fatalf("body = %s, want %s", got, tt.body)
				}
				if got := recorder.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
					t.Fatalf("Content-Type = %q", got)
				}
			}
		})
	}
}

func TestCORS(t *testing.T) {
	tests := []struct {
		name       string
		allowed    string
		origin     string
		preflight  string
		wantStatus int
		wantOrigin string
	}{
		{"allowed request", "http://localhost:5173", "http://localhost:5173", "", 200, "http://localhost:5173"},
		{"other origin gets no CORS permission", "http://localhost:5173", "https://other.example", "", 200, ""},
		{"no origin", "http://localhost:5173", "", "", 200, ""},
		{"wildcard", "*", "https://other.example", "", 200, "*"},
		{"allowed preflight", "http://localhost:5173", "http://localhost:5173", "GET", 204, "http://localhost:5173"},
		{"denied preflight", "http://localhost:5173", "https://other.example", "GET", 403, ""},
		{"unsupported preflight method", "*", "https://other.example", "POST", 405, "*"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			method := http.MethodGet
			if tt.preflight != "" {
				method = http.MethodOptions
			}
			request := httptest.NewRequest(method, "/health", nil)
			request.Header.Set("Origin", tt.origin)
			request.Header.Set("Access-Control-Request-Method", tt.preflight)
			recorder := httptest.NewRecorder()
			NewHandler(tt.allowed, nil).ServeHTTP(recorder, request)
			if recorder.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", recorder.Code, tt.wantStatus)
			}
			if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != tt.wantOrigin {
				t.Fatalf("allowed origin = %q, want %q", got, tt.wantOrigin)
			}
			if tt.wantStatus == http.StatusNoContent && recorder.Header().Get("Access-Control-Allow-Methods") != "GET, HEAD, OPTIONS" {
				t.Fatal("preflight did not advertise the supported methods")
			}
		})
	}
}

func TestServeShutdown(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("forced=%t", force), func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			entered := make(chan struct{})
			release := make(chan struct{})
			shutdownStarted := make(chan struct{})
			var releaseOnce sync.Once
			releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-release:
					w.WriteHeader(http.StatusNoContent)
				case <-r.Context().Done():
				}
			})}
			server.RegisterOnShutdown(func() { close(shutdownStarted) })
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(func() {
				cancel()
				releaseHandler()
				_ = server.Close()
				_ = listener.Close()
			})

			timeout := 2 * time.Second
			if force {
				timeout = 25 * time.Millisecond
			}
			serveDone := make(chan error, 1)
			go func() { serveDone <- Serve(ctx, server, listener, timeout) }()
			requestDone := make(chan error, 1)
			client := &http.Client{Timeout: 3 * time.Second}
			defer client.CloseIdleConnections()
			go func() {
				response, err := client.Get("http://" + listener.Addr().String())
				if err == nil {
					_, _ = io.Copy(io.Discard, response.Body)
					_ = response.Body.Close()
					if response.StatusCode != http.StatusNoContent {
						err = fmt.Errorf("request status = %d", response.StatusCode)
					}
				}
				requestDone <- err
			}()
			awaitSignal(t, entered)
			cancel()
			awaitSignal(t, shutdownStarted)

			if !force {
				select {
				case err := <-serveDone:
					t.Fatalf("server stopped before the request drained: %v", err)
				default:
				}
				releaseHandler()
			}
			select {
			case err := <-serveDone:
				if force && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("shutdown error = %v, want deadline exceeded", err)
				}
				if !force && err != nil {
					t.Fatal(err)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("server did not stop")
			}
			select {
			case err := <-requestDone:
				if !force && err != nil {
					t.Fatalf("request was interrupted during graceful shutdown: %v", err)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("request did not finish")
			}
		})
	}
}

func awaitSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for server lifecycle event")
	}
}
