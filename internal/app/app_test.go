package app

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/store"
)

type appSentMessage struct {
	chatID int64
	text   string
}

type fakeTelegram struct {
	mu            sync.Mutex
	getUpdates    int
	stopReceiving int
	updates       chan tgbotapi.Update
	closed        bool
	sent          []appSentMessage
}

func newFakeTelegram() *fakeTelegram {
	return &fakeTelegram{updates: make(chan tgbotapi.Update, 1)}
}

func (f *fakeTelegram) SendMessage(chatID int64, text string, markup *tgbotapi.InlineKeyboardMarkup) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, appSentMessage{chatID: chatID, text: text})
	return len(f.sent), nil
}

func (f *fakeTelegram) EditMessage(chatID int64, messageID int, text string, markup *tgbotapi.InlineKeyboardMarkup) error {
	return nil
}

func (f *fakeTelegram) SendPhoto(chatID int64, photoURL, caption string, markup *tgbotapi.InlineKeyboardMarkup) error {
	return nil
}

func (f *fakeTelegram) AnswerCallback(callbackID, text string) error { return nil }

func (f *fakeTelegram) GetUpdatesChan(config tgbotapi.UpdateConfig) tgbotapi.UpdatesChannel {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getUpdates++
	return f.updates
}

func (f *fakeTelegram) StopReceivingUpdates() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopReceiving++
	if !f.closed {
		f.closed = true
		close(f.updates)
	}
}

func (f *fakeTelegram) counts() (getUpdates, stop int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getUpdates, f.stopReceiving
}

func (f *fakeTelegram) sentMessages() []appSentMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]appSentMessage(nil), f.sent...)
}

type fakeKufar struct {
	mu         sync.Mutex
	search     int
	categories int
}

func (f *fakeKufar) Search(ctx context.Context, req kufar.SearchRequest) (kufar.SearchResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.search++
	return kufar.SearchResponse{}, nil
}

func (f *fakeKufar) Categories(ctx context.Context) ([]kufar.Category, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.categories++
	return nil, nil
}

func (f *fakeKufar) calls() (search, categories int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.search, f.categories
}

type fakeBroker struct {
	mu         sync.Mutex
	connectErr error
	connects   int
	closes     int
	publishes  int
	connectCtx context.Context
	connected  bool
}

func (b *fakeBroker) Connect(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.connects++
	b.connectCtx = ctx
	if b.connectErr != nil {
		b.connected = false
		return b.connectErr
	}
	b.connected = true
	return nil
}

func (b *fakeBroker) Publish(topic string, retained bool, payload []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.publishes++
	return nil
}

func (b *fakeBroker) Connected() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connected
}

func (b *fakeBroker) SetConnected(connected bool) {
	b.mu.Lock()
	b.connected = connected
	b.mu.Unlock()
}

func (b *fakeBroker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.connected = false
	b.closes++
}

func (b *fakeBroker) stats() (connects, closes, publishes int, ctx context.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connects, b.closes, b.publishes, b.connectCtx
}

// blockingBroker изображает недоступный MQTT-брокер: Connect ждёт отмены ctx.
type blockingBroker struct {
	mu        sync.Mutex
	started   chan struct{}
	startOnce sync.Once
	connects  int
	closes    int
	connected bool
}

func newBlockingBroker() *blockingBroker {
	return &blockingBroker{started: make(chan struct{})}
}

func (b *blockingBroker) Connect(ctx context.Context) error {
	b.mu.Lock()
	b.connects++
	b.mu.Unlock()
	b.startOnce.Do(func() { close(b.started) })
	<-ctx.Done()
	return ctx.Err()
}

func (b *blockingBroker) Publish(topic string, retained bool, payload []byte) error {
	return nil
}

func (b *blockingBroker) Connected() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connected
}

func (b *blockingBroker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closes++
	b.connected = false
}

func (b *blockingBroker) stats() (connects, closes int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connects, b.closes
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func testStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func testConfig() config.Config {
	return config.Config{
		TelegramToken: "123456:secret-bot-token",
		AdminIDs:      map[int64]bool{1: true},
		AccessMode:    "closed",
		AllowedIDs:    map[int64]bool{},
		MQTT: config.MQTTConfig{
			URL:             "tcp://mosquitto:1883",
			Username:        "owner",
			Password:        "super-secret-mqtt-password",
			DiscoveryPrefix: "homeassistant",
			TopicPrefix:     "kufar-bot",
			OwnerTelegramID: 1,
		},
		Limits: config.Limits{
			MaxRulesPerUser:         3,
			DefaultIntervalSeconds:  120,
			MinIntervalSeconds:      60,
			MaxQueriesPerRule:       3,
			MaxKeywordsPerList:      20,
			MaxKeywordLength:        50,
			MaxQueryLength:          100,
			MaxNameLength:           64,
			MaxPagesPerQuery:        2,
			KufarMinRequestInterval: 400 * time.Millisecond,
		},
	}
}

func TestAppWiresWithoutSecretsInErrors(t *testing.T) {
	cfg := testConfig()
	st := testStore(t)
	tg := newFakeTelegram()
	kf := &fakeKufar{}
	br := &fakeBroker{}

	// New не должен делать сетевых вызовов: fake-и не вызываются.
	a, err := New(context.Background(), Dependencies{
		Config:   cfg,
		Store:    st,
		Kufar:    kf,
		TgClient: tg,
		Broker:   br,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a == nil {
		t.Fatal("New вернул nil App")
	}
	if getUpdates, stop := tg.counts(); getUpdates != 0 || stop != 0 {
		t.Fatalf("New вызвал Telegram до Run: getUpdates=%d stop=%d", getUpdates, stop)
	}
	if search, categories := kf.calls(); search != 0 || categories != 0 {
		t.Fatalf("New вызвал Kufar до Run: search=%d categories=%d", search, categories)
	}
	if connects, closes, publishes, _ := br.stats(); connects != 0 || closes != 0 || publishes != 0 {
		t.Fatalf("New вызвал MQTT до Run: connects=%d closes=%d publishes=%d", connects, closes, publishes)
	}

	// Ошибки валидации не содержат токен и пароль.
	secretCases := []struct {
		name string
		deps Dependencies
	}{
		{
			name: "без store",
			deps: Dependencies{Config: cfg, Kufar: kf, TgClient: tg, Broker: br},
		},
		{
			name: "без kufar",
			deps: Dependencies{Config: cfg, Store: st, TgClient: tg, Broker: br},
		},
		{
			name: "без telegram",
			deps: Dependencies{Config: cfg, Store: st, Kufar: kf, Broker: br},
		},
	}
	for _, tc := range secretCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(context.Background(), tc.deps); err == nil {
				t.Fatal("ожидалась ошибка валидации")
			} else {
				assertNoSecrets(t, err, cfg)
			}
		})
	}

	// Run по отменённому ctx запускает и сразу завершает цикл, брокер закрывается
	// без блокирующего Connect.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.Run(ctx); err != nil {
		t.Fatalf("Run по отменённому ctx вернул ошибку: %v", err)
	}
	if connects, closes, _, _ := br.stats(); connects != 0 || closes != 1 {
		t.Fatalf("MQTT жизненный цикл: connects=%d closes=%d, ожидалось 0/1", connects, closes)
	}
	if getUpdates, stop := tg.counts(); getUpdates != 1 || stop != 1 {
		t.Fatalf("Telegram жизненный цикл: getUpdates=%d stop=%d, ожидалось 1/1", getUpdates, stop)
	}
	if search, _ := kf.calls(); search != 0 {
		t.Fatalf("Run неожиданно обратился к Kufar: search=%d", search)
	}

	// Ошибка подключения MQTT не валит и не блокирует бота: ошибка логируется
	// без секретов, а брокер закрывается при остановке.
	t.Run("ошибка MQTT без секретов", func(t *testing.T) {
		buf := &syncBuffer{}
		logger := slog.New(slog.NewTextHandler(buf, nil))
		badBroker := &fakeBroker{connectErr: errors.New("connect failed password=" + cfg.MQTT.Password + " token=" + cfg.TelegramToken + " user=" + cfg.MQTT.Username)}
		app, err := New(context.Background(), Dependencies{
			Config:   cfg,
			Store:    st,
			Kufar:    kf,
			TgClient: newFakeTelegram(),
			Broker:   badBroker,
		}, WithLogger(logger))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		runCtx, cancelRun := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- app.Run(runCtx) }()

		deadline := time.Now().Add(2 * time.Second)
		for {
			connects, _, _, _ := badBroker.stats()
			if connects >= 1 && strings.Contains(buf.String(), "MQTT: подключение не выполнено") {
				break
			}
			if time.Now().After(deadline) {
				cancelRun()
				t.Fatalf("ошибка MQTT не залогирована: connects=%d log=%q", connects, buf.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancelRun()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Run при ошибке MQTT: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run не завершился после отмены ctx")
		}
		if connects, closes, _, _ := badBroker.stats(); connects < 1 || closes != 1 {
			t.Fatalf("брокер при ошибке Connect: connects=%d closes=%d, ожидалось >=1/1", connects, closes)
		}
		logText := buf.String()
		for _, secret := range []string{cfg.TelegramToken, cfg.MQTT.Password, cfg.MQTT.Username} {
			if secret != "" && strings.Contains(logText, secret) {
				t.Fatalf("лог содержит секрет %q: %q", secret, logText)
			}
		}
	})

	// MQTT выключен: broker nil допустим, Run работает без MQTT.
	t.Run("MQTT выключен", func(t *testing.T) {
		app, err := New(context.Background(), Dependencies{
			Config:   cfg,
			Store:    st,
			Kufar:    kf,
			TgClient: newFakeTelegram(),
			Broker:   nil,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := app.Run(ctx); err != nil {
			t.Fatalf("Run без MQTT: %v", err)
		}
	})
}

func TestAppRunStartsWhileMQTTConnectBlocks(t *testing.T) {
	cfg := testConfig()
	cfg.AccessMode = "closed"
	cfg.AllowedIDs = map[int64]bool{10: true}
	cfg.AdminIDs = map[int64]bool{1: true}
	st := testStore(t)
	tg := newFakeTelegram()
	broker := newBlockingBroker()

	a, err := New(context.Background(), Dependencies{
		Config:   cfg,
		Store:    st,
		Kufar:    &fakeKufar{},
		TgClient: tg,
		Broker:   broker,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()

	// MQTT Connect зависает до отмены ctx, но бот должен запуститься сразу.
	select {
	case <-broker.started:
	case <-time.After(2 * time.Second):
		t.Fatal("MQTT Connect не был запущен в фоне")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if getUpdates, _ := tg.counts(); getUpdates >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Telegram long polling не запустился при зависшем MQTT Connect")
		}
		time.Sleep(10 * time.Millisecond)
	}

	tg.updates <- tgbotapi.Update{
		UpdateID: 1,
		Message: &tgbotapi.Message{
			MessageID: 1,
			From:      &tgbotapi.User{ID: 10, UserName: "user"},
			Chat:      &tgbotapi.Chat{ID: 10, Type: "private"},
			Text:      "/start",
		},
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		if msgs := tg.sentMessages(); len(msgs) > 0 && strings.Contains(msgs[len(msgs)-1].text, "Здравствуйте") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("бот не обработал /start при зависшем MQTT Connect: %+v", tg.sentMessages())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if broker.Connected() {
		t.Fatal("MQTT не должен считаться подключённым при зависшем Connect")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run после отмены ctx: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run не завершился после отмены ctx при зависшем MQTT Connect")
	}
	if connects, closes := broker.stats(); connects != 1 || closes != 1 {
		t.Fatalf("MQTT жизненный цикл при зависшем Connect: connects=%d closes=%d, ожидалось 1/1", connects, closes)
	}
}

func TestStatusLineReflectsLiveBrokerConnection(t *testing.T) {
	cfg := testConfig()
	st := testStore(t)
	broker := &fakeBroker{}

	a, err := New(context.Background(), Dependencies{
		Config:   cfg,
		Store:    st,
		Kufar:    &fakeKufar{},
		TgClient: newFakeTelegram(),
		Broker:   broker,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if line := a.statusLine(); !strings.Contains(line, "MQTT: не подключён") {
		t.Fatalf("initial statusLine = %q, ожидалось «не подключён»", line)
	}
	broker.SetConnected(true)
	if line := a.statusLine(); !strings.Contains(line, "MQTT: подключён") {
		t.Fatalf("connected statusLine = %q, ожидалось «подключён»", line)
	}
	broker.SetConnected(false)
	if line := a.statusLine(); !strings.Contains(line, "MQTT: не подключён") {
		t.Fatalf("after loss statusLine = %q, ожидалось «не подключён»", line)
	}
	broker.SetConnected(true)
	if line := a.statusLine(); !strings.Contains(line, "MQTT: подключён") {
		t.Fatalf("after reconnect statusLine = %q, ожидалось «подключён»", line)
	}

	noMQTT, err := New(context.Background(), Dependencies{
		Config:   cfg,
		Store:    st,
		Kufar:    &fakeKufar{},
		TgClient: newFakeTelegram(),
		Broker:   nil,
	})
	if err != nil {
		t.Fatalf("New без MQTT: %v", err)
	}
	if line := noMQTT.statusLine(); !strings.Contains(line, "MQTT: выключен") {
		t.Fatalf("statusLine без MQTT = %q, ожидалось «выключен»", line)
	}
}

func assertNoSecrets(t *testing.T, err error, cfg config.Config) {
	t.Helper()
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	text := err.Error()
	for _, secret := range []string{cfg.TelegramToken, cfg.MQTT.Password, cfg.MQTT.Username} {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("ошибка содержит секрет %q: %s", secret, text)
		}
	}
}
