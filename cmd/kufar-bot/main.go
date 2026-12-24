// Команда kufar-bot запускает Telegram-бота мониторинга объявлений Kufar.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"kufar-bot/internal/app"
	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/mqtt"
	"kufar-bot/internal/store"
	"kufar-bot/internal/telegram"
)

const (
	kufarBaseURL = "https://api.kufar.by"
	mqttClientID = "kufar-bot"
)

func main() {
	if err := run(); err != nil {
		slog.Error("kufar-bot завершился с ошибкой", "error", err)
		os.Exit(1)
	}
}

func run() error {
	slog.SetDefault(newLogger(os.Getenv("LOG_LEVEL")))

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	slog.SetDefault(newLogger(cfg.LogLevel))

	st, err := store.Open(cfg.DatabasePath)
	if err != nil {
		return err
	}
	defer func() {
		if err := st.Close(); err != nil {
			slog.Error("ошибка закрытия хранилища", "error", err)
		}
	}()

	kufarClient := kufar.NewClient(kufarBaseURL, cfg.Limits.KufarMinRequestInterval, kufar.WithProxyURL(cfg.KufarProxyURL))
	tgClient, err := telegram.NewTelegramClient(cfg.TelegramToken)
	if err != nil {
		return err
	}

	var broker mqtt.Broker
	if cfg.MQTT.OwnerTelegramID != 0 {
		broker = mqtt.NewPahoBroker(cfg.MQTT, mqttClientID)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	application, err := app.New(ctx, app.Dependencies{
		Config:   cfg,
		Store:    st,
		Kufar:    kufarClient,
		TgClient: tgClient,
		Broker:   broker,
	})
	if err != nil {
		return err
	}

	if err := application.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// newLogger создаёт текстовый slog-логгер с уровнем из LOG_LEVEL.
func newLogger(rawLevel string) *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(rawLevel)) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
}
