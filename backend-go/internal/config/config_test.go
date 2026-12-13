package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestClusterSettings(t *testing.T) {
	env := map[string]string{"CLUSTER_REDIS_URL": "redis://localhost:6379/1", "CLUSTER_ADVERTISE_URL": "https://replica.internal:3001", "CLUSTER_SECRET": strings.Repeat("x", 32)}
	get := func(k string) string { return env[k] }
	if cfg, err := load(get); err != nil || cfg.Cluster.AdvertiseURL != env["CLUSTER_ADVERTISE_URL"] {
		t.Fatal("valid settings rejected")
	}
	for k, v := range env {
		delete(env, k)
		if _, err := load(get); err == nil {
			t.Fatal("accepted missing", k)
		}
		env[k] = v
	}
	for _, bad := range []string{"https://a/path", "https://user:pass@a", "ws://a", "https://a?query=1", "https://a/", "localhost:3001"} {
		env["CLUSTER_ADVERTISE_URL"] = bad
		if _, err := load(get); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestLoadDefaultsAndOverrides(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want Config
	}{
		{
			name: "defaults",
			want: Config{Port: "3001", FrontendOrigin: "http://localhost:5173", LogLevel: slog.LevelInfo,
				ShutdownTimeout: 10 * time.Second, MaxSessions: 10000, ResultRetention: 30 * time.Second, MaxConnections: 25000},
		},
		{
			name: "environment overrides",
			env: map[string]string{"PORT": " 8080 ", "FRONTEND_URL": "https://geoturing.com", "LOG_LEVEL": "debug",
				"SHUTDOWN_TIMEOUT": "2s", "MAX_SESSIONS": " 123 ", "RESULT_RETENTION": "2m", "MAX_CONNECTIONS": "45"},
			want: Config{Port: "8080", FrontendOrigin: "https://geoturing.com", LogLevel: slog.LevelDebug,
				ShutdownTimeout: 2 * time.Second, MaxSessions: 123, ResultRetention: 2 * time.Minute, MaxConnections: 45},
		},
		{
			name: "wildcard origin and empty default",
			env:  map[string]string{"PORT": " ", "FRONTEND_URL": "*"},
			want: Config{Port: "3001", FrontendOrigin: "*", LogLevel: slog.LevelInfo,
				ShutdownTimeout: 10 * time.Second, MaxSessions: 10000, ResultRetention: 30 * time.Second, MaxConnections: 25000},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := load(func(key string) string { return tt.env[key] })
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLoadRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		key   string
		value string
	}{
		{"PORT", "0"},
		{"PORT", "65536"},
		{"ADMIN_URL", "foo/bar"},
		{"ADMIN_URL", "/admin"},
		{"ADMIN_URL", "HISTORY"},
		{"ADMIN_URL", "Leaderboard"},
		{"ADMIN_URL", "a b"},
		{"PORT", "3001.5"},
		{"PORT", "localhost:3001"},
		{"FRONTEND_URL", "localhost:5173"},
		{"FRONTEND_URL", "ftp://localhost"},
		{"FRONTEND_URL", "https://example.com/path"},
		{"FRONTEND_URL", "https://example.com/"},
		{"FRONTEND_URL", "https://user:password@example.com"},
		{"FRONTEND_URL", "https://example.com?query=1"},
		{"FRONTEND_URL", "https://example.com#fragment"},
		{"LOG_LEVEL", "verbose"},
		{"SHUTDOWN_TIMEOUT", "0s"},
		{"MAX_SESSIONS", "0"},
		{"MAX_CONNECTIONS", "0"},
		{"MAX_CONNECTIONS", "invalid"},
		{"MAX_SESSIONS", "1.5"},
		{"RESULT_RETENTION", "-1s"},
		{"RESULT_RETENTION", "30"},
		{"SHUTDOWN_TIMEOUT", "-1s"},
		{"SHUTDOWN_TIMEOUT", "10"},
	}
	for _, tt := range tests {
		t.Run(tt.key+"="+tt.value, func(t *testing.T) {
			_, err := load(func(key string) string {
				if key == tt.key {
					return tt.value
				}
				return ""
			})
			if err == nil {
				t.Fatal("invalid configuration was accepted")
			}
		})
	}
}
