package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config contains the service's startup configuration.
type Config struct {
	Port            string
	FrontendOrigin  string
	LogLevel        slog.Level
	ShutdownTimeout time.Duration
	MaxSessions     int
	MaxConnections  int
	ResultRetention time.Duration
}

func Load() (Config, error) {
	return load(os.Getenv)
}

func load(getenv func(string) string) (Config, error) {
	value := func(key, fallback string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return fallback
	}

	cfg := Config{
		Port:           value("PORT", "3001"),
		FrontendOrigin: value("FRONTEND_URL", "http://localhost:5173"),
	}
	port, err := strconv.Atoi(cfg.Port)
	if err != nil || port < 1 || port > 65535 {
		return Config{}, fmt.Errorf("PORT must be an integer between 1 and 65535")
	}
	cfg.Port = strconv.Itoa(port)

	if cfg.FrontendOrigin != "*" {
		origin, err := url.Parse(cfg.FrontendOrigin)
		if err != nil || origin.Hostname() == "" ||
			(origin.Scheme != "http" && origin.Scheme != "https") ||
			origin.User != nil || origin.Path != "" || origin.RawQuery != "" ||
			origin.ForceQuery || origin.Fragment != "" {
			return Config{}, fmt.Errorf("FRONTEND_URL must be an HTTP(S) origin without a path, query, or fragment, or *")
		}
	}

	if err := cfg.LogLevel.UnmarshalText([]byte(value("LOG_LEVEL", "info"))); err != nil {
		return Config{}, fmt.Errorf("invalid LOG_LEVEL: %w", err)
	}
	cfg.ShutdownTimeout, err = time.ParseDuration(value("SHUTDOWN_TIMEOUT", "10s"))
	if err != nil || cfg.ShutdownTimeout <= 0 {
		return Config{}, fmt.Errorf("SHUTDOWN_TIMEOUT must be a positive duration, such as 10s")
	}
	cfg.MaxSessions, err = strconv.Atoi(value("MAX_SESSIONS", "10000"))
	if err != nil || cfg.MaxSessions < 1 {
		return Config{}, fmt.Errorf("MAX_SESSIONS must be a positive integer")
	}
	cfg.ResultRetention, err = time.ParseDuration(value("RESULT_RETENTION", "30s"))
	if err != nil || cfg.ResultRetention <= 0 {
		return Config{}, fmt.Errorf("RESULT_RETENTION must be a positive duration, such as 30s")
	}
	cfg.MaxConnections, err = strconv.Atoi(value("MAX_CONNECTIONS", "25000"))
	if err != nil || cfg.MaxConnections < 1 {
		return Config{}, fmt.Errorf("MAX_CONNECTIONS must be a positive integer")
	}
	return cfg, nil
}
