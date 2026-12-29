// Package app собирает зависимости kufar-bot и управляет жизненным циклом
// Telegram-бота, планировщика правил и MQTT-публикации.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/mqtt"
	"kufar-bot/internal/rules"
	"kufar-bot/internal/store"
	"kufar-bot/internal/telegram"
)

// Searcher — источник объявлений и категорий Kufar.
type Searcher interface {
	Search(ctx context.Context, req kufar.SearchRequest) (kufar.SearchResponse, error)
	Categories(ctx context.Context) ([]kufar.Category, error)
}

// Dependencies — внешние зависимости приложения, собираемые в main или тестах.
type Dependencies struct {
	Config   config.Config
	Store    *store.Store
	Kufar    Searcher // *kufar.Client или fake в тестах
	TgClient telegram.TelegramClient
	Broker   mqtt.Broker // может быть nil, если MQTT выключен
}

// Option настраивает App при создании.
type Option func(*App)

// WithLogger заменяет логгер приложения. nil игнорируется.
func WithLogger(l *slog.Logger) Option {
	return func(a *App) {
		if l != nil {
			a.logger = l
		}
	}
}

// App — собранное приложение с методами запуска и корректной остановки.
type App struct {
	cfg       config.Config
	store     *store.Store
	kufar     Searcher
	tg        telegram.TelegramClient
	broker    mqtt.Broker
	publisher *mqtt.Publisher
	service   *rules.Service
	bot       *telegram.Bot
	monitor   *rules.Monitor
	logger    *slog.Logger
}

const (
	// mqttReconnectInitialDelay — первая пауза перед повтором Connect в фоне.
	mqttReconnectInitialDelay = time.Second
	// mqttReconnectMaxDelay — максимальная пауза фонового переподключения MQTT.
	mqttReconnectMaxDelay = 30 * time.Second
)

// New собирает приложение без сетевых вызовов. Обязательны Store, Kufar и
// TgClient; Broker может быть nil при выключенном MQTT. Тексты ошибок не
// содержат токен и пароли.
func New(ctx context.Context, deps Dependencies, opts ...Option) (*App, error) {
	if deps.Store == nil {
		return nil, errors.New("app: хранилище не настроено")
	}
	if deps.Kufar == nil {
		return nil, errors.New("app: клиент Kufar не настроен")
	}
	if deps.TgClient == nil {
		return nil, errors.New("app: клиент Telegram не настроен")
	}

	a := &App{
		cfg:    deps.Config,
		store:  deps.Store,
		kufar:  deps.Kufar,
		tg:     deps.TgClient,
		broker: deps.Broker,
		logger: slog.Default(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(a)
		}
	}
	if a.logger == nil {
		a.logger = slog.Default()
	}

	a.publisher = mqtt.NewPublisher(deps.Config.MQTT, deps.Broker)
	if owner := deps.Config.MQTT.OwnerTelegramID; owner != 0 && deps.Broker != nil {
		existing, err := deps.Store.ListRulesByOwner(owner)
		if err != nil {
			return nil, err
		}
		if err := a.publisher.SeedDiscovery(existing); err != nil {
			return nil, err
		}
	}
	a.service = rules.NewService(deps.Store, deps.Kufar, deps.Config.Limits, a.publisher)

	// Замыкание читает поля App в момент вызова, поэтому цикл инициализации
	// bot -> monitor разрешается без изменения конструкторов пакетов.
	a.bot = telegram.NewBot(
		deps.Config,
		deps.Store,
		a.service,
		deps.TgClient,
		telegram.WithStatusSource(a.statusLine),
	)
	a.monitor = rules.NewMonitor(
		deps.Store,
		deps.Kufar,
		a.bot,
		a.publisher,
		deps.Config.Limits,
	)

	_ = ctx // New не делает сетевых вызовов и не зависит от ctx.
	return a, nil
}

// statusLine формирует строку состояния MQTT и планировщика для /status и /admin.
func (a *App) statusLine() string {
	mqttStatus := "выключен"
	if a.broker != nil {
		if a.broker.Connected() {
			mqttStatus = "подключён"
		} else {
			mqttStatus = "не подключён"
		}
	}
	monitorStatus := "Планировщик: ещё не запускался"
	if a.monitor != nil {
		monitorStatus = a.monitor.Snapshot()
	}
	return fmt.Sprintf("MQTT: %s; %s", mqttStatus, monitorStatus)
}

// redact скрывает известные секреты конфигурации в тексте ошибки.
func (a *App) redact(text string) string {
	for _, secret := range []string{
		a.cfg.TelegramToken,
		a.cfg.MQTT.Password,
		a.cfg.MQTT.Username,
	} {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[скрыто]")
		}
	}
	return text
}

// Run подключает MQTT в фоне (если брокер задан), запускает планировщик и
// Telegram-бот до отмены ctx или ошибки бота. Недоступный MQTT-брокер не
// блокирует запуск и работу Telegram/Kufar. При завершении останавливает
// монитор и закрывает MQTT-брокер.
func (a *App) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var brokerWG sync.WaitGroup
	if a.broker != nil {
		// Close вызывается при любом завершении Run, чтобы остановить и
		// активные попытки подключения Paho.
		defer a.broker.Close()
		brokerWG.Add(1)
		go func() {
			defer brokerWG.Done()
			a.runBroker(runCtx)
		}()
	}

	monitorDone := make(chan error, 1)
	go func() {
		err := a.monitor.Run(runCtx)
		if err != nil && !errors.Is(err, context.Canceled) && runCtx.Err() == nil {
			a.logger.Error("ошибка планировщика", "error", a.redact(err.Error()))
		}
		monitorDone <- err
	}()

	botErr := a.bot.Run(runCtx)
	cancel()
	monitorErr := <-monitorDone
	brokerWG.Wait()

	if botErr != nil && ctx.Err() == nil && !errors.Is(botErr, context.Canceled) {
		return fmt.Errorf("app: Telegram: %s", a.redact(botErr.Error()))
	}
	if monitorErr != nil && ctx.Err() == nil && !errors.Is(monitorErr, context.Canceled) {
		return fmt.Errorf("app: планировщик: %s", a.redact(monitorErr.Error()))
	}
	return nil
}

// runBroker подключает MQTT в фоне. Ошибки подключения логируются с скрытием
// секретов и повторяются с экспоненциальной паузой до отмены ctx. При успехе
// дальнейшим переподключением управляет Paho (AutoReconnect).
func (a *App) runBroker(ctx context.Context) {
	if a == nil || a.broker == nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	delay := mqttReconnectInitialDelay
	for {
		err := a.broker.Connect(ctx)
		if err == nil {
			if source, ok := a.broker.(interface{ Connections() <-chan struct{} }); ok {
				for {
					select {
					case <-ctx.Done():
						return
					case _, open := <-source.Connections():
						if !open {
							return
						}
						a.publisher.Replay(ctx)
					}
				}
			}
			a.publisher.Replay(ctx)
			return
		}
		if ctx.Err() != nil {
			return
		}
		a.logger.Warn("MQTT: подключение не выполнено, повтор в фоне",
			"error", a.redact(err.Error()), "retry_in", delay)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay *= 2
		if delay > mqttReconnectMaxDelay {
			delay = mqttReconnectMaxDelay
		}
	}
}
