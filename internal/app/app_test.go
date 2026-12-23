package app

import (
	"context"
	"errors"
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

type fakeTelegram struct {
	mu            sync.Mutex
	getUpdates    int
	stopReceiving int
	updates       chan tgbotapi.Update
	closed        bool
}

func newFakeTelegram() *fakeTelegram {
	return &fakeTelegram{updates: make(chan tgbotapi.Update)}
}

func (f *fakeTelegram) SendMessage(chatID int64, text string, markup *tgbotapi.InlineKeyboardMarkup) (int, error) {
	return 0, nil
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
}

func (b *fakeBroker) Connect(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.connects++
	b.connectCtx = ctx
	return b.connectErr
}

func (b *fakeBroker) Publish(topic string, retained bool, payload []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.publishes++
	return nil
}

func (b *fakeBroker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closes++
}

func (b *fakeBroker) stats() (connects, closes, publishes int, ctx context.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connects, b.closes, b.publishes, b.connectCtx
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

	// Run завершается по отменённому ctx, закрывает брокер и останавливает бота.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.Run(ctx); err != nil {
		t.Fatalf("Run по отменённому ctx вернул ошибку: %v", err)
	}
	if connects, closes, _, connectCtx := br.stats(); connects != 1 || closes != 1 {
		t.Fatalf("MQTT жизненный цикл: connects=%d closes=%d, ожидалось 1/1", connects, closes)
	} else if connectCtx == nil {
		t.Fatal("Connect получил nil ctx")
	}
	if getUpdates, stop := tg.counts(); getUpdates != 1 || stop != 1 {
		t.Fatalf("Telegram жизненный цикл: getUpdates=%d stop=%d, ожидалось 1/1", getUpdates, stop)
	}
	if search, _ := kf.calls(); search != 0 {
		t.Fatalf("Run неожиданно обратился к Kufar: search=%d", search)
	}

	// Ошибка подключения MQTT возвращается без секретов, брокер закрывается.
	t.Run("ошибка MQTT без секретов", func(t *testing.T) {
		badBroker := &fakeBroker{connectErr: errors.New("connect failed password=" + cfg.MQTT.Password + " token=" + cfg.TelegramToken)}
		app, err := New(context.Background(), Dependencies{
			Config:   cfg,
			Store:    st,
			Kufar:    kf,
			TgClient: newFakeTelegram(),
			Broker:   badBroker,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		err = app.Run(context.Background())
		if err == nil {
			t.Fatal("ожидалась ошибка подключения MQTT")
		}
		assertNoSecrets(t, err, cfg)
		if connects, closes, _, _ := badBroker.stats(); connects != 1 || closes != 1 {
			t.Fatalf("брокер при ошибке Connect: connects=%d closes=%d, ожидалось 1/1", connects, closes)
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
