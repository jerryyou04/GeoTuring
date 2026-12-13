package config

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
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
	AdminPath       string
	adminHash       [32]byte
	Cluster         Cluster
}

type Cluster struct {
	RedisURL, AdvertiseURL, Secret string
}

// Cluster replicas must agree on both the deployment secret and the admin
// credentials. Single-process tokens still use a random per-process key.
func (c Config) AdminSigningKey() [32]byte {
	return sha256.Sum256([]byte("admin\x00" + c.Cluster.Secret + "\x00" + c.AdminPath + "\x00" + string(c.adminHash[:])))
}

var adminSlug = regexp.MustCompile("^[a-zA-Z0-9_-]{1,128}$")

func (c Config) ValidAdminPassword(password string) bool {
	hash := sha256.Sum256([]byte(password))
	return c.AdminPath != "" && subtle.ConstantTimeCompare(hash[:], c.adminHash[:]) == 1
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
		Cluster:        Cluster{RedisURL: value("CLUSTER_REDIS_URL", ""), AdvertiseURL: value("CLUSTER_ADVERTISE_URL", ""), Secret: value("CLUSTER_SECRET", "")},
	}
	if c := cfg.Cluster; c != (Cluster{}) {
		u, err := url.Parse(c.AdvertiseURL)
		if c.RedisURL == "" || len(c.Secret) < 32 || err != nil || u.Hostname() == "" ||
			(u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Scheme+"://"+u.Host != c.AdvertiseURL {
			return Config{}, fmt.Errorf("cluster mode requires CLUSTER_REDIS_URL, a private HTTP(S) origin in CLUSTER_ADVERTISE_URL and at least 32 bytes in CLUSTER_SECRET")
		}
	}
	if slug := value("ADMIN_URL", ""); slug != "" {
		if !adminSlug.MatchString(slug) || strings.EqualFold(slug, "history") || strings.EqualFold(slug, "leaderboard") {
			return Config{}, fmt.Errorf("ADMIN_URL must be a single non-reserved URL segment of 1–128 letters, digits, underscores or hyphens")
		}
		if password := getenv("ADMIN_PASSWORD"); strings.TrimSpace(password) != "" {
			cfg.AdminPath = "/admin/" + slug
			cfg.adminHash = sha256.Sum256([]byte(password))
		}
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
