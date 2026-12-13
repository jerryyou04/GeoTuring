package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/ai"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/config"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/geo"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/httpserver"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/realtime"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/session"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/store"
)

func main() {
	if err := run(); err != nil {
		slog.New(slog.NewJSONHandler(os.Stderr, nil)).Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	storage, err := store.Open(ctx, os.Getenv, cfg.MaxSessions, logger)
	if err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	defer func() {
		if err := storage.Close(cfg.ShutdownTimeout); err != nil {
			logger.Error("storage shutdown failed", "error", err)
		}
	}()
	logger.Info("storage configured", "history", storage.HistoryEnabled(), "leaderboard", storage.LeaderboardEnabled())
	places := geo.New(os.Getenv)
	defer places.Close()
	logger.Info("optional services configured", "geocoding", places != nil, "admin", cfg.AdminPath != "")
	sessions, err := session.NewManagerWithServices(cfg.MaxSessions, cfg.ResultRetention, storage.Recorder(), places)
	if err != nil {
		return fmt.Errorf("sessions: %w", err)
	}
	defer sessions.Close()

	opponents, err := ai.Open(os.Getenv, logger)
	if err != nil {
		return fmt.Errorf("opponents: %w", err)
	}
	defer opponents.Close()
	options := opponents.Options()
	logger.Info("AI opponents configured", "enabled", options.Jobs != nil, "guesses", options.GuessEnabled)
	sockets := realtime.New(cfg.FrontendOrigin, cfg.MaxConnections, sessions, options, cfg.AdminPath != "")
	defer sockets.Close()
	server := httpserver.New(cfg, sockets, storage)
	server.RegisterOnShutdown(sockets.Close)
	server.ErrorLog = slog.NewLogLogger(logger.Handler(), slog.LevelError)
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	logger.Info("GeoTuring Go backend listening", "address", listener.Addr().String())
	if err := httpserver.Serve(ctx, server, listener, cfg.ShutdownTimeout); err != nil {
		return err
	}
	logger.Info("GeoTuring Go backend stopped")
	return nil
}
