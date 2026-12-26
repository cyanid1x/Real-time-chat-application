package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"realtime-chat/backend/internal/auth"
	"realtime-chat/backend/internal/chat"
	"realtime-chat/backend/internal/config"
	"realtime-chat/backend/internal/httpapi"
	"realtime-chat/backend/internal/pubsub"
	"realtime-chat/backend/internal/realtime"
	"realtime-chat/backend/internal/store"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	if err := run(logger); err != nil {
		logger.Error("server terminated with error", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	tokens, err := auth.NewTokenManager(cfg.AuthSecret, auth.DefaultTokenTTL)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			logger.Error("failed closing database pool", "err", closeErr)
		}
	}()

	if err := store.Migrate(ctx, db); err != nil {
		return err
	}
	logger.Info("database connected and migrations applied")

	pgStore := store.NewPostgresStore(db)
	chatSvc := chat.NewService(pgStore)

	var (
		broker   pubsub.Broker
		presence pubsub.PresenceTracker
	)
	if cfg.RedisURL != "" {
		redisClient, redisErr := pubsub.OpenRedis(ctx, cfg.RedisURL)
		if redisErr != nil {
			return redisErr
		}
		defer func() {
			if closeErr := redisClient.Close(); closeErr != nil {
				logger.Error("failed closing redis client", "err", closeErr)
			}
		}()
		broker = pubsub.NewRedisBroker(redisClient, pubsub.DefaultChannel, logger)
		presence = pubsub.NewRedisPresence(redisClient, pubsub.DefaultPresenceTTL)
		logger.Info("connected to Redis pub/sub and expiring-key presence",
			"instance_id", cfg.InstanceID,
		)
	} else {
		broker = pubsub.NewMemoryBroker()
		presence = pubsub.NewMemoryPresence(pubsub.DefaultPresenceTTL)
		logger.Info("REDIS_URL not set; using in-memory pub/sub and presence")
	}

	hub := realtime.NewHubWithOptions(logger, realtime.HubOptions{
		InstanceID: cfg.InstanceID,
		Broker:     broker,
		Presence:   presence,
	})

	handler := httpapi.NewHandler(httpapi.Options{
		Logger:        logger,
		DB:            db,
		Chat:          chatSvc,
		Tokens:        tokens,
		Hub:           hub,
		AllowedOrigin: cfg.AllowedOrigin,
		InstanceID:    cfg.InstanceID,
		StaticDir:     cfg.StaticDir,
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handler,
		BaseContext:       func(_ net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("HTTP server listening",
			"addr", srv.Addr,
			"allowed_origin", cfg.AllowedOrigin,
		)
		if serveErr := srv.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	select {
	case serveErr := <-errCh:
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hub.Shutdown(shutdownCtx)
		return serveErr
	case <-ctx.Done():
		logger.Info("shutdown signal received; closing WebSockets and draining HTTP connections")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Run srv.Shutdown and hub.Shutdown concurrently: srv.Shutdown closes the
	// TCP listener immediately so no new /ws upgrades start, while hub.Shutdown
	// actively closes open hijacked WebSockets (which srv.Shutdown leaves open).
	var (
		wg      sync.WaitGroup
		httpErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		if wsErr := hub.Shutdown(shutdownCtx); wsErr != nil {
			logger.Error("websocket hub shutdown error", "err", wsErr)
		}
	}()
	go func() {
		defer wg.Done()
		httpErr = srv.Shutdown(shutdownCtx)
	}()
	wg.Wait()

	if httpErr != nil {
		return httpErr
	}
	logger.Info("HTTP server shut down cleanly")
	return <-errCh
}
