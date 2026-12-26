package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/alicebob/miniredis/v2"

	"realtime-chat/backend/internal/lb"
)

func main() {
	addr := flag.String("addr", ":8080", "Load balancer listen address")
	backends := flag.String("backends", "http://127.0.0.1:8081,http://127.0.0.1:8082", "Comma-separated backend server URLs")
	embeddedRedisAddr := flag.String("embedded-redis", "", "Optional host:port (e.g. 127.0.0.1:6379) to run an embedded RESP Redis server for local development")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	if trimmedRedis := strings.TrimSpace(*embeddedRedisAddr); trimmedRedis != "" {
		mr := miniredis.NewMiniRedis()
		if err := mr.StartAddr(trimmedRedis); err != nil {
			logger.Error("failed starting embedded Redis server", "addr", trimmedRedis, "err", err)
			os.Exit(1)
		}
		defer mr.Close()
		logger.Info("embedded RESP Redis server listening", "redis_url", "redis://"+mr.Addr())
	}

	targets, err := lb.ParseTargets(*backends)
	if err != nil {
		logger.Error("invalid -backends flag", "err", err)
		os.Exit(1)
	}

	proxyHandler, err := lb.NewRoundRobinProxy(targets, logger)
	if err != nil {
		logger.Error("failed creating load balancer", "err", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           proxyHandler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("Load balancer listening", "addr", *addr, "backends", *backends)
		if serveErr := srv.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	select {
	case serveErr := <-errCh:
		if serveErr != nil {
			logger.Error("load balancer stopped with error", "err", serveErr)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutting down load balancer")
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		<-errCh
	}
}
