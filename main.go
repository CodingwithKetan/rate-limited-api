package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"rate-limited-api/internal/api"
	"rate-limited-api/internal/middleware"
	"rate-limited-api/internal/ratelimiter"
	"rate-limited-api/internal/statsstore"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	cfg := loadConfig()

	rdb := redis.NewClient(&redis.Options{
		Addr:     cfg.redisAddr,
		Password: cfg.redisPassword,
		DB:       cfg.redisDB,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Error("cannot reach Redis", "addr", cfg.redisAddr, "err", err)
		os.Exit(1)
	}
	log.Info("connected to Redis", "addr", cfg.redisAddr)

	rl := ratelimiter.New(rdb, cfg.rateLimit, cfg.rateWindow)
	store := statsstore.New(rdb)
	h := api.New(rl, store, log)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /request", h.HandleRequest)
	mux.HandleFunc("GET /stats", h.HandleStats)
	mux.HandleFunc("GET /health", h.HandleHealth)

	srv := &http.Server{
		Addr:         fmt.Sprintf(":%s", cfg.port),
		Handler:      middleware.Recovery(log, middleware.Logger(log, mux)),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		log.Info("server listening", "addr", srv.Addr,
			"rate_limit", cfg.rateLimit, "rate_window", cfg.rateWindow)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Error("server error", "err", err)
			os.Exit(1)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Info("shutting down")
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutCancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		log.Error("graceful shutdown failed", "err", err)
	}
	log.Info("server stopped")
}

type config struct {
	port          string
	redisAddr     string
	redisPassword string
	redisDB       int
	rateLimit     int
	rateWindow    time.Duration
}

func loadConfig() config {
	return config{
		port:          envOr("PORT", "8080"),
		redisAddr:     envOr("REDIS_ADDR", "localhost:6379"),
		redisPassword: envOr("REDIS_PASSWORD", ""),
		redisDB:       0,
		rateLimit:     5,
		rateWindow:    time.Minute,
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
