package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/charmbracelet/log"

	"vorleser/internal/config"
	"vorleser/internal/jobs"
	"vorleser/internal/pipeline"
	"vorleser/internal/telegram"
	"vorleser/internal/tts"
	"vorleser/internal/web"
)

func main() {
	setupLogging()
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	if err := run(); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	manager, err := jobs.Open(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("opening data dir: %w", err)
	}
	for _, lang := range cfg.Languages {
		v := cfg.Voices[lang]
		log.Info("voice", "lang", lang, "server", v.URL, "voice", v.Voice)
	}
	voices := tts.NewCatalogFromConfig(cfg)

	if cfg.TelegramToken != "" {
		tg, err := telegram.New(telegram.Config{
			Token:     cfg.TelegramToken,
			APIURL:    cfg.TelegramAPIURL,
			Allowed:   cfg.TelegramAllowed,
			PublicURL: cfg.PublicURL,
			Languages: cfg.Languages,
			Voices:    voices,
			DataDir:   cfg.DataDir,
		}, manager)
		if err != nil {
			return err
		}
		go tg.Run(ctx)
		log.Info("telegram bot started", "allowed_users", len(cfg.TelegramAllowed))
	} else {
		log.Info("TELEGRAM_BOT_TOKEN not set, Telegram bot disabled")
	}

	if cfg.RetentionDays > 0 {
		go cleanupPeriodically(ctx, manager, time.Duration(cfg.RetentionDays)*24*time.Hour)
	}

	if cfg.WebPassword == "" {
		log.Warn("WEB_PASSWORD not set: the web UI is open to anyone who can reach it")
	}
	ui := web.New(manager, voices, web.Options{
		User:      cfg.WebUser,
		Password:  cfg.WebPassword,
		Languages: cfg.Languages,
		StatePath: filepath.Join(cfg.DataDir, "player.json"),
	})
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           ui.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	srv.RegisterOnShutdown(ui.Shutdown)
	go func() {
		log.Info("web UI listening", "addr", cfg.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server failed", "err", err)
			stop()
		}
	}()

	manager.Run(ctx, pipeline.New(cfg, manager, voices).Process)

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

func cleanupPeriodically(ctx context.Context, manager *jobs.Manager, maxAge time.Duration) {
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for {
		manager.Cleanup(maxAge)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func healthcheck() int {
	addr := os.Getenv("HTTP_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", http.NoBody)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func setupLogging() {
	level, err := log.ParseLevel(os.Getenv("LOG_LEVEL"))
	if err != nil {
		level = log.InfoLevel
	}
	log.SetDefault(log.NewWithOptions(os.Stderr, log.Options{
		Level:           level,
		ReportTimestamp: true,
		TimeFormat:      time.DateTime,
	}))
}
