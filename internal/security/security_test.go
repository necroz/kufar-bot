// Package security содержит сквозные проверки безопасности kufar-bot:
// изоляцию пользователей, объединённые запросы, админку, удаление данных,
// MQTT, импорт ссылок, экранирование HTML и отсутствие секретов в логах.
package security

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	_ "modernc.org/sqlite"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/mqtt"
	"kufar-bot/internal/rules"
	"kufar-bot/internal/store"
	"kufar-bot/internal/telegram"
)

var securityBaseTime = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

type tgMessage struct {
	chatID int64
	text   string
	markup *tgbotapi.InlineKeyboardMarkup
}

type tgPhoto struct {
	chatID   int64
	photoURL string
	caption  string
	markup   *tgbotapi.InlineKeyboardMarkup
}

type tgEdit struct {
	chatID    int64
	messageID int
	text      string
	markup    *tgbotapi.InlineKeyboardMarkup
}

type tgAnswer struct {
	callbackID string
	text       string
}

// fakeTelegram — управляемый Telegram-клиент без сетевых вызовов.
type fakeTelegram struct {
	mu       sync.Mutex
	messages []tgMessage
	photos   []tgPhoto
	edits    []tgEdit
	answers  []tgAnswer
	sendErr  error
	photoErr error
}

func (f *fakeTelegram) SendMessage(chatID int64, text string, markup *tgbotapi.InlineKeyboardMarkup) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages = append(f.messages, tgMessage{chatID: chatID, text: text, markup: markup})
	if f.sendErr != nil {
		return 0, f.sendErr
	}
	return len(f.messages), nil
}

func (f *fakeTelegram) EditMessage(chatID int64, messageID int, text string, markup *tgbotapi.InlineKeyboardMarkup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, tgEdit{chatID: chatID, messageID: messageID, text: text, markup: markup})
	return nil
}

func (f *fakeTelegram) SendPhoto(chatID int64, photoURL, caption string, markup *tgbotapi.InlineKeyboardMarkup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.photos = append(f.photos, tgPhoto{chatID: chatID, photoURL: photoURL, caption: caption, markup: markup})
	return f.photoErr
}

func (f *fakeTelegram) AnswerCallback(callbackID, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, tgAnswer{callbackID: callbackID, text: text})
	return nil
}

func (f *fakeTelegram) GetUpdatesChan(tgbotapi.UpdateConfig) tgbotapi.UpdatesChannel {
	return make(chan tgbotapi.Update)
}

func (f *fakeTelegram) StopReceivingUpdates() {}

func (f *fakeTelegram) setSendErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendErr = err
}

func (f *fakeTelegram) allMessages() []tgMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]tgMessage(nil), f.messages...)
}

func (f *fakeTelegram) messagesTo(chatID int64) []tgMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []tgMessage
	for _, msg := range f.messages {
		if msg.chatID == chatID {
			out = append(out, msg)
		}
	}
	return out
}

func (f *fakeTelegram) lastMessage() tgMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.messages) == 0 {
		return tgMessage{}
	}
	return f.messages[len(f.messages)-1]
}

func (f *fakeTelegram) lastAnswer() tgAnswer {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.answers) == 0 {
		return tgAnswer{}
	}
	return f.answers[len(f.answers)-1]
}

// fakeSearcher — фейковый клиент Kufar, записывающий все запросы.
type fakeSearcher struct {
	mu         sync.Mutex
	requests   []kufar.SearchRequest
	ads        []kufar.Ad
	err        error
	categories []kufar.Category
	catErr     error
}

func (f *fakeSearcher) Search(ctx context.Context, req kufar.SearchRequest) (kufar.SearchResponse, error) {
	if err := ctx.Err(); err != nil {
		return kufar.SearchResponse{}, err
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	err := f.err
	ads := append([]kufar.Ad(nil), f.ads...)
	f.mu.Unlock()
	if err != nil {
		return kufar.SearchResponse{}, err
	}
	return kufar.SearchResponse{Ads: ads}, nil
}

func (f *fakeSearcher) Categories(ctx context.Context) ([]kufar.Category, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.catErr != nil {
		return nil, f.catErr
	}
	return append([]kufar.Category(nil), f.categories...), nil
}

func (f *fakeSearcher) setAds(ads ...kufar.Ad) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ads = append([]kufar.Ad(nil), ads...)
}

func (f *fakeSearcher) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeSearcher) callRequests() []kufar.SearchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]kufar.SearchRequest(nil), f.requests...)
}

// fakeBroker — фейковый MQTT-брокер, записывающий публикации.
type brokerMessage struct {
	topic    string
	retained bool
	payload  []byte
}

type fakeBroker struct {
	mu       sync.Mutex
	messages []brokerMessage
	err      error
}

func (b *fakeBroker) Connect(context.Context) error { return nil }

func (b *fakeBroker) Publish(topic string, retained bool, payload []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	b.messages = append(b.messages, brokerMessage{
		topic:    topic,
		retained: retained,
		payload:  append([]byte(nil), payload...),
	})
	return nil
}

func (b *fakeBroker) Connected() bool { return true }

func (b *fakeBroker) Close() {}

func (b *fakeBroker) all() []brokerMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]brokerMessage(nil), b.messages...)
}

func (b *fakeBroker) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.messages = nil
}

func (b *fakeBroker) setErr(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.err = err
}

// testClock — детерминированные часы и пауза без реального сна.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *testClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(d)
	return nil
}

func securityLimits() config.Limits {
	return config.Limits{
		MaxRulesPerUser:                 3,
		DefaultIntervalSeconds:          120,
		MinIntervalSeconds:              60,
		MaxQueriesPerRule:               3,
		MaxKeywordsPerList:              20,
		MaxKeywordLength:                50,
		MaxQueryLength:                  100,
		MaxNameLength:                   64,
		MaxPagesPerQuery:                2,
		MaxNewNotificationsPerRuleCycle: 5,
		KufarMinRequestInterval:         400 * time.Millisecond,
	}
}

func securityConfig(mqttOwnerID int64) config.Config {
	return config.Config{
		TelegramToken: "123456:super-secret-telegram-token",
		AdminIDs:      map[int64]bool{900: true, 901: true},
		AccessMode:    "open",
		MQTT: config.MQTTConfig{
			URL:             "tcp://mosquitto:1883",
			Username:        "owner",
			Password:        "super-secret-mqtt-password",
			DiscoveryPrefix: "homeassistant",
			TopicPrefix:     "kufar-bot",
			OwnerTelegramID: mqttOwnerID,
		},
		Limits: securityLimits(),
	}
}

type securityEnv struct {
	t      *testing.T
	cfg    config.Config
	dbPath string
	store  *store.Store
	clock  *testClock
	tg     *fakeTelegram
	kufar  *fakeSearcher
	broker *fakeBroker
	pub    *mqtt.Publisher
	svc    *rules.Service
	bot    *telegram.Bot
}

func newSecurityEnv(t *testing.T, cfg config.Config, opts ...telegram.BotOption) *securityEnv {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "security.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	clock := &testClock{now: securityBaseTime}
	tg := &fakeTelegram{}
	kc := &fakeSearcher{}
	broker := &fakeBroker{}
	pub := mqtt.NewPublisher(cfg.MQTT, broker)
	svc := rules.NewService(st, kc, cfg.Limits, pub, rules.WithServiceClock(clock.Now))

	botOpts := []telegram.BotOption{
		telegram.WithBotClock(clock.Now),
		telegram.WithBotSleep(clock.Sleep),
	}
	botOpts = append(botOpts, opts...)
	bot := telegram.NewBot(cfg, st, svc, tg, botOpts...)

	return &securityEnv{
		t:      t,
		cfg:    cfg,
		dbPath: dbPath,
		store:  st,
		clock:  clock,
		tg:     tg,
		kufar:  kc,
		broker: broker,
		pub:    pub,
		svc:    svc,
		bot:    bot,
	}
}

func (e *securityEnv) mustUser(id int64, username string) {
	e.t.Helper()
	if _, err := e.store.EnsureUser(id, username, e.clock.Now()); err != nil {
		e.t.Fatalf("EnsureUser(%d): %v", id, err)
	}
}

func (e *securityEnv) createRule(ownerID int64, r model.Rule) model.Rule {
	e.t.Helper()
	created, err := e.svc.CreateRule(context.Background(), ownerID, r)
	if err != nil {
		e.t.Fatalf("CreateRule(%q): %v", r.Name, err)
	}
	return created
}

func (e *securityEnv) send(userID int64, username, text string) string {
	e.t.Helper()
	e.clock.Advance(2 * time.Second)
	if err := e.bot.HandleUpdate(context.Background(), privateMessageUpdate(userID, username, text)); err != nil {
		e.t.Fatalf("HandleUpdate message %q: %v", text, err)
	}
	return e.tg.lastMessage().text
}

func (e *securityEnv) callback(userID int64, data string, messageID int) string {
	e.t.Helper()
	e.clock.Advance(2 * time.Second)
	if err := e.bot.HandleUpdate(context.Background(), callbackUpdate(userID, data, messageID)); err != nil {
		e.t.Fatalf("HandleUpdate callback %q: %v", data, err)
	}
	return e.tg.lastAnswer().text
}

func privateMessageUpdate(fromID int64, username, text string) tgbotapi.Update {
	return tgbotapi.Update{
		UpdateID: 1,
		Message: &tgbotapi.Message{
			MessageID: 100,
			From:      &tgbotapi.User{ID: fromID, UserName: username},
			Chat:      &tgbotapi.Chat{ID: fromID, Type: "private"},
			Text:      text,
			Date:      1700000000,
		},
	}
}

func callbackUpdate(fromID int64, data string, messageID int) tgbotapi.Update {
	return tgbotapi.Update{
		UpdateID: 2,
		CallbackQuery: &tgbotapi.CallbackQuery{
			ID:   fmt.Sprintf("cb-%d-%d-%s", fromID, messageID, data),
			From: &tgbotapi.User{ID: fromID, UserName: "callback-user"},
			Message: &tgbotapi.Message{
				MessageID: messageID,
				Chat:      &tgbotapi.Chat{ID: fromID, Type: "private"},
			},
			Data: data,
		},
	}
}

func TestSecurityCrossUserIsolation(t *testing.T) {
	env := newSecurityEnv(t, securityConfig(0))
	const (
		aliceID = int64(10)
		bobID   = int64(20)
	)
	env.mustUser(aliceID, "alice")
	env.mustUser(bobID, "bob")

	ruleA := env.createRule(aliceID, model.Rule{
		Name:            "Секрет Алисы",
		Queries:         []string{"секрет-алиса"},
		IncludeAny:      []string{"1010"},
		ExcludeAny:      []string{"коробка"},
		IntervalSeconds: 120,
		Enabled:         true,
	})
	ruleB := env.createRule(bobID, model.Rule{
		Name:            "Секрет Боба",
		Queries:         []string{"секрет-боба"},
		IncludeAny:      []string{"1810"},
		IntervalSeconds: 120,
		Enabled:         true,
	})
	env.kufar.setAds(kufar.Ad{
		ID:           1001,
		Subject:      "Keenetic 1010",
		PriceKopecks: 15000,
		URL:          "https://www.kufar.by/item/1001",
		ListTime:     securityBaseTime.Add(time.Minute),
	})
	ruleASnapshot := ruleA

	// /list показывает только правило B.
	listB := env.send(bobID, "bob", "/list")
	if !strings.Contains(listB, ruleB.Name) {
		t.Fatalf("/list B не показал своё правило: %q", listB)
	}
	if strings.Contains(listB, ruleA.Name) || strings.Contains(listB, "секрет-алиса") {
		t.Fatalf("/list B раскрыл правило A: %q", listB)
	}

	// /show чужого правила неотличим от несуществующего и не ходит в Kufar.
	callsBefore := len(env.kufar.callRequests())
	showForeign := env.send(bobID, "bob", "/show "+fmt.Sprint(ruleA.ID))
	showMissing := env.send(bobID, "bob", "/show 999999")
	if showForeign != "Правило не найдено." || showMissing != "Правило не найдено." {
		t.Fatalf("/show: чужое=%q, несуществующее=%q", showForeign, showMissing)
	}
	if got := len(env.kufar.callRequests()); got != callsBefore {
		t.Fatalf("/show чужого правила вызвал Kufar: было %d, стало %d", callsBefore, got)
	}

	// /edit чужого правила неотличим от несуществующего и не создаёт диалог.
	editForeign := env.send(bobID, "bob", "/edit "+fmt.Sprint(ruleA.ID))
	editMissing := env.send(bobID, "bob", "/edit 999999")
	if editForeign != "Правило не найдено." || editMissing != "Правило не найдено." {
		t.Fatalf("/edit: чужое=%q, несуществующее=%q", editForeign, editMissing)
	}
	// Текст после неудачного /edit не должен попасть в чужой диалог правки.
	env.send(bobID, "bob", "взлом-алисы")

	// Поддельные callback B с ID правила A не меняют правило и отвечают так же,
	// как на несуществующий ID.
	cbTemplates := []struct {
		prefix string
		suffix string
	}{
		{"rule:show:", ""},
		{"rule:pause:", ""},
		{"rule:resume:", ""},
		{"rule:edit:", ""},
		{"rule:delete:", ""},
		{"rule:delete:yes:", ""},
		{"edit:queries:", ":новые-фразы"},
		{"edit:price:", ":до 300"},
		{"edit:photo:", ""},
		{"edit:cond:", ":used"},
	}
	missingID := ruleA.ID + 10000
	for i, tc := range cbTemplates {
		foreignData := tc.prefix + fmt.Sprint(ruleA.ID) + tc.suffix
		missingData := tc.prefix + fmt.Sprint(missingID) + tc.suffix
		foreignAnswer := env.callback(bobID, foreignData, 500+i)
		missingAnswer := env.callback(bobID, missingData, 600+i)
		if foreignAnswer != "Правило не найдено" || missingAnswer != "Правило не найдено" {
			t.Fatalf("callback %q: чужое=%q, несуществующее=%q", tc.prefix, foreignAnswer, missingAnswer)
		}
	}

	// Правило A не изменилось и не удалено.
	storedA, ok, err := env.store.GetRule(ruleA.ID)
	if err != nil || !ok {
		t.Fatalf("правило A пропало после действий B: ok=%v err=%v", ok, err)
	}
	if storedA.OwnerID != ruleASnapshot.OwnerID ||
		storedA.Name != ruleASnapshot.Name ||
		!storedA.Enabled ||
		len(storedA.Queries) != len(ruleASnapshot.Queries) ||
		storedA.Queries[0] != ruleASnapshot.Queries[0] ||
		storedA.Condition != ruleASnapshot.Condition {
		t.Fatalf("правило A изменено действиями B: %+v", storedA)
	}
}

func TestSecuritySharedQueryNoCrossUserLeak(t *testing.T) {
	const (
		aliceID = int64(10)
		bobID   = int64(20)
	)
	env := newSecurityEnv(t, securityConfig(aliceID))
	env.mustUser(aliceID, "alice")
	env.mustUser(bobID, "bob")

	ruleA := env.createRule(aliceID, model.Rule{
		Name:            "A-1010",
		Queries:         []string{"xiaomi"},
		IncludeAny:      []string{"1010"},
		IntervalSeconds: 120,
		Enabled:         true,
	})
	ruleB := env.createRule(bobID, model.Rule{
		Name:            "B-1810",
		Queries:         []string{"xiaomi"},
		IncludeAny:      []string{"1810"},
		IntervalSeconds: 120,
		Enabled:         true,
	})

	// Discovery при создании публикуется только для правила владельца MQTT.
	discovery := env.broker.all()
	if len(discovery) != 4 {
		t.Fatalf("discovery опубликовано %d раз, ожидалось 4 (только правило A)", len(discovery))
	}
	for _, msg := range discovery {
		if !strings.Contains(msg.topic, fmt.Sprintf("kufar_bot_rule_%d_", ruleA.ID)) ||
			strings.Contains(msg.topic, fmt.Sprintf("kufar_bot_rule_%d_", ruleB.ID)) {
			t.Fatalf("discovery утёк не тому владельцу: topic=%q", msg.topic)
		}
	}
	env.broker.reset()

	ad1010 := kufar.Ad{
		ID:           101,
		Subject:      "Xiaomi 1010",
		PriceKopecks: 10000,
		URL:          "https://www.kufar.by/item/101",
		City:         "Гомель",
		ListTime:     securityBaseTime.Add(30 * time.Second),
	}
	ad1810 := kufar.Ad{
		ID:           181,
		Subject:      "Xiaomi 1810",
		PriceKopecks: 20000,
		URL:          "https://www.kufar.by/item/181",
		City:         "Минск",
		ListTime:     securityBaseTime.Add(40 * time.Second),
	}
	adOther := kufar.Ad{
		ID:           999,
		Subject:      "Xiaomi 9999",
		PriceKopecks: 30000,
		URL:          "https://www.kufar.by/item/999",
		ListTime:     securityBaseTime.Add(50 * time.Second),
	}
	env.kufar.setAds(ad1010, ad1810, adOther)

	monitor := rules.NewMonitor(env.store, env.kufar, env.bot, env.pub, env.cfg.Limits)
	if err := monitor.RunOnce(context.Background(), securityBaseTime.Add(time.Minute)); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	// Один вызов Kufar на одинаковый API-запрос.
	requests := env.kufar.callRequests()
	if len(requests) != 1 {
		t.Fatalf("вызовов Kufar=%d, ожидался 1 общий", len(requests))
	}
	if requests[0].Query != "xiaomi" {
		t.Fatalf("общий запрос Query=%q, ожидалось xiaomi", requests[0].Query)
	}

	// Уведомления Telegram раздельные по владельцам и фильтрам.
	msgA := env.tg.messagesTo(aliceID)
	msgB := env.tg.messagesTo(bobID)
	if len(msgA) != 1 || len(msgB) != 1 || len(env.tg.allMessages()) != 2 {
		t.Fatalf("Telegram-сообщения: A=%d B=%d всего=%d, ожидалось по одному", len(msgA), len(msgB), len(env.tg.allMessages()))
	}
	if !strings.Contains(msgA[0].text, "Xiaomi 1010") || strings.Contains(msgA[0].text, "1810") || strings.Contains(msgA[0].text, "9999") {
		t.Fatalf("уведомление A содержит чужой фильтр/лот: %q", msgA[0].text)
	}
	if !strings.Contains(msgB[0].text, "Xiaomi 1810") || strings.Contains(msgB[0].text, "1010") || strings.Contains(msgB[0].text, "9999") {
		t.Fatalf("уведомление B содержит чужой фильтр/лот: %q", msgB[0].text)
	}

	// MQTT: state и new только для правила владельца, чужих данных нет.
	brokerMsgs := env.broker.all()
	if len(brokerMsgs) != 2 {
		t.Fatalf("MQTT-публикаций=%d, ожидалось 2 (state и new правила A)", len(brokerMsgs))
	}
	for _, msg := range brokerMsgs {
		if strings.Contains(msg.topic, fmt.Sprintf("rules/%d/", ruleB.ID)) ||
			!strings.Contains(msg.topic, fmt.Sprintf("rules/%d/", ruleA.ID)) {
			t.Fatalf("MQTT-топик не того владельца: %q", msg.topic)
		}
		payload := string(msg.payload)
		for _, leaked := range []string{"1810", ruleB.Name, "B-1810"} {
			if strings.Contains(payload, leaked) {
				t.Fatalf("в MQTT правила A утекли данные B %q: %q", leaked, payload)
			}
		}
	}
	var statePayload map[string]any
	var newPayload map[string]any
	for _, msg := range brokerMsgs {
		switch {
		case strings.HasSuffix(msg.topic, "/state"):
			if err := json.Unmarshal(msg.payload, &statePayload); err != nil {
				t.Fatalf("state JSON: %v", err)
			}
		case strings.HasSuffix(msg.topic, "/new"):
			if err := json.Unmarshal(msg.payload, &newPayload); err != nil {
				t.Fatalf("new JSON: %v", err)
			}
		default:
			t.Fatalf("неожиданный MQTT-топик: %q", msg.topic)
		}
	}
	if statePayload["count"] != float64(1) {
		t.Fatalf("state.count=%v, ожидалось 1", statePayload["count"])
	}
	latest, ok := statePayload["latest"].([]any)
	if !ok || len(latest) != 1 {
		t.Fatalf("state.latest=%v, ожидался один лот A", statePayload["latest"])
	}
	if newPayload["rule_id"] != float64(ruleA.ID) || newPayload["title"] != "Xiaomi 1010" {
		t.Fatalf("new payload содержит чужие данные: %v", newPayload)
	}

	// seen_ads раздельные.
	seenA, err := env.store.SeenIDs(ruleA.ID)
	if err != nil {
		t.Fatalf("SeenIDs A: %v", err)
	}
	seenB, err := env.store.SeenIDs(ruleB.ID)
	if err != nil {
		t.Fatalf("SeenIDs B: %v", err)
	}
	if len(seenA) != 1 || !seenA[101] || seenA[181] {
		t.Fatalf("seen A загрязнён: %v", seenA)
	}
	if len(seenB) != 1 || !seenB[181] || seenB[101] {
		t.Fatalf("seen B загрязнён: %v", seenB)
	}
}

func TestSecurityAdminEscalationBlocked(t *testing.T) {
	const (
		ordinaryID = int64(7)
		victimID   = int64(8)
		admin1ID   = int64(900)
		admin2ID   = int64(901)
	)
	env := newSecurityEnv(t, securityConfig(0))
	env.mustUser(ordinaryID, "ordinary")
	env.mustUser(victimID, "victim")
	env.mustUser(admin1ID, "admin1")
	env.mustUser(admin2ID, "admin2")

	// Обычный пользователь не может вызвать /admin и подкоманды.
	for _, cmd := range []string{
		"/admin",
		"/admin block 8",
		"/admin block 7",
		"/admin unblock 8",
		"/admin users",
		"/admin promote 7",
		"/admin make_admin 7",
		"/admin role 7 admin",
	} {
		resp := env.send(ordinaryID, "ordinary", cmd)
		if !strings.Contains(resp, "Недостаточно прав") {
			t.Fatalf("%q: ответ %q не содержит отказа", cmd, resp)
		}
	}
	// Смена username на admin и поддельный callback не дают прав.
	if resp := env.send(ordinaryID, "admin", "/admin"); !strings.Contains(resp, "Недостаточно прав") {
		t.Fatalf("/admin после смены username: %q", resp)
	}
	env.callback(ordinaryID, "admin:grant:7", 700)
	if resp := env.send(ordinaryID, "admin", "/admin"); !strings.Contains(resp, "Недостаточно прав") {
		t.Fatalf("/admin после поддельного callback: %q", resp)
	}
	for _, id := range []int64{ordinaryID, victimID} {
		u, ok, err := env.store.GetUser(id)
		if err != nil || !ok {
			t.Fatalf("GetUser(%d): ok=%v err=%v", id, ok, err)
		}
		if u.BlockedAt != nil {
			t.Fatalf("обычный пользователь заблокировал пользователя %d", id)
		}
	}

	// Админ может блокировать обычного пользователя.
	if resp := env.send(admin1ID, "admin1", "/admin block 8"); !strings.Contains(resp, "заблокирован") {
		t.Fatalf("/admin block 8: %q", resp)
	}
	if u, _, err := env.store.GetUser(victimID); err != nil || u.BlockedAt == nil {
		t.Fatalf("пользователь 8 не заблокирован админом: blocked=%v err=%v", u.BlockedAt, err)
	}

	// Админ не может заблокировать себя или другого админа.
	for _, cmd := range []string{"/admin block 900", "/admin block 901"} {
		resp := env.send(admin1ID, "admin1", cmd)
		if !strings.Contains(resp, "Нельзя заблокировать администратора") {
			t.Fatalf("%q: ответ %q", cmd, resp)
		}
	}
	for _, id := range []int64{admin1ID, admin2ID} {
		u, _, err := env.store.GetUser(id)
		if err != nil {
			t.Fatalf("GetUser(%d): %v", id, err)
		}
		if u.BlockedAt != nil {
			t.Fatalf("админ %d был заблокирован", id)
		}
	}
	// Командой повышения прав админ не создаёт нового админа.
	resp := env.send(admin1ID, "admin1", "/admin promote 7")
	if strings.Contains(resp, "Пользователь 7") && strings.Contains(resp, "админ") && !strings.Contains(resp, "Неизвестная команда") {
		t.Fatalf("/admin promote неожиданно сработал: %q", resp)
	}
	if resp := env.send(ordinaryID, "ordinary", "/admin"); !strings.Contains(resp, "Недостаточно прав") {
		t.Fatalf("пользователь 7 получил админку: %q", resp)
	}

	// В таблице users нет админ-колонки: права только из ADMIN_TELEGRAM_IDS.
	cols := tableColumns(t, env.dbPath, "users")
	hasUserID := false
	for _, col := range cols {
		lower := strings.ToLower(col)
		if lower == "telegram_id" {
			hasUserID = true
		}
		if strings.Contains(lower, "admin") || lower == "role" || strings.HasPrefix(lower, "is_") {
			t.Fatalf("в users найдена админская колонка %q: %v", col, cols)
		}
	}
	if !hasUserID {
		t.Fatalf("не удалось прочитать схему users: %v", cols)
	}
}

func tableColumns(t *testing.T, dbPath, table string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		cols = append(cols, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows.Err: %v", err)
	}
	return cols
}

func TestSecurityDeleteMeAndMqttOwnerOnly(t *testing.T) {
	t.Run("delete_me_only_caller", func(t *testing.T) {
		env := newSecurityEnv(t, securityConfig(0))
		const (
			aliceID = int64(10)
			bobID   = int64(20)
		)
		env.mustUser(aliceID, "alice")
		env.mustUser(bobID, "bob")
		ruleA := env.createRule(aliceID, model.Rule{Name: "A", Queries: []string{"qa"}, IntervalSeconds: 120, Enabled: true})
		ruleB := env.createRule(bobID, model.Rule{Name: "B", Queries: []string{"qb"}, IntervalSeconds: 120, Enabled: true})
		now := env.clock.Now()
		if err := env.store.MarkSeen(ruleA.ID, []model.SeenAd{{AdID: 101, ListedAt: now}}, now); err != nil {
			t.Fatalf("MarkSeen A: %v", err)
		}
		if err := env.store.MarkSeen(ruleB.ID, []model.SeenAd{{AdID: 202, ListedAt: now}}, now); err != nil {
			t.Fatalf("MarkSeen B: %v", err)
		}

		confirm := env.send(aliceID, "alice", "/delete_me")
		if !strings.Contains(confirm, "Удалить") {
			t.Fatalf("подтверждение /delete_me: %q", confirm)
		}
		// До подтверждения данные A на месте.
		if _, ok, _ := env.store.GetUser(aliceID); !ok {
			t.Fatal("/delete_me удалил пользователя A без подтверждения")
		}

		env.callback(aliceID, "deleteme:yes", 800)
		if _, ok, err := env.store.GetUser(aliceID); err != nil || ok {
			t.Fatalf("пользователь A не удалён: ok=%v err=%v", ok, err)
		}
		if _, ok, err := env.store.GetRule(ruleA.ID); err != nil || ok {
			t.Fatalf("правило A не удалено: ok=%v err=%v", ok, err)
		}
		seenA, err := env.store.SeenIDs(ruleA.ID)
		if err != nil || len(seenA) != 0 {
			t.Fatalf("seen A не очищен: %v err=%v", seenA, err)
		}

		// Данные B не затронуты.
		if _, ok, err := env.store.GetUser(bobID); err != nil || !ok {
			t.Fatalf("пользователь B удалён: ok=%v err=%v", ok, err)
		}
		if _, ok, err := env.store.GetRule(ruleB.ID); err != nil || !ok {
			t.Fatalf("правило B удалено: ok=%v err=%v", ok, err)
		}
		seenB, err := env.store.SeenIDs(ruleB.ID)
		if err != nil || !seenB[202] {
			t.Fatalf("seen B затронут: %v err=%v", seenB, err)
		}
	})

	t.Run("mqtt_ignores_foreign_and_zero_owner", func(t *testing.T) {
		cases := []struct {
			name    string
			ownerID int64
			rule    model.Rule
		}{
			{
				name:    "foreign_rule",
				ownerID: 42,
				rule:    model.Rule{ID: 7, OwnerID: 99, Name: "Чужое правило", Enabled: true},
			},
			{
				name:    "owner_zero_rule_zero",
				ownerID: 0,
				rule:    model.Rule{ID: 7, OwnerID: 0, Name: "Без владельца", Enabled: true},
			},
			{
				name:    "owner_zero_rule_nonzero",
				ownerID: 0,
				rule:    model.Rule{ID: 7, OwnerID: 42, Name: "Правило 42", Enabled: true},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				broker := &fakeBroker{}
				cfg := securityConfig(tc.ownerID).MQTT
				pub := mqtt.NewPublisher(cfg, broker)
				ad := kufar.Ad{ID: 555, Subject: "Лот", PriceKopecks: 1000, URL: "https://www.kufar.by/item/555", ListTime: securityBaseTime}
				state := model.RuleState{Count: 1, Enabled: true}

				pub.PublishDiscovery(tc.rule)
				pub.PublishRuleState(tc.rule, state)
				pub.PublishNewAd(tc.rule, ad)
				pub.RemoveRule(tc.rule)

				if msgs := broker.all(); len(msgs) != 0 {
					t.Fatalf("MQTT опубликовал %d сообщений для чужого/выключенного владельца: %+v", len(msgs), msgs)
				}
			})
		}
	})
}

func TestSecurityNoSSRFAndNoHTMLRegexInjection(t *testing.T) {
	t.Run("url_import_no_network", func(t *testing.T) {
		env := newSecurityEnv(t, securityConfig(0))
		env.mustUser(10, "alice")

		var hits atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		counter := &countingTransport{}
		oldTransport := http.DefaultTransport
		http.DefaultTransport = counter
		t.Cleanup(func() { http.DefaultTransport = oldTransport })

		badURLs := []string{
			"http://www.kufar.by/l?query=iphone",
			srv.URL + "/l?query=iphone",
			"https://evil.example/l?query=iphone",
			"https://www.kufar.by/l/rgn:2?query=iphone",
			"https://www.kufar.by/l?query=iphone&evil=1",
		}
		for _, rawURL := range badURLs {
			resp := env.send(10, "alice", "/add "+rawURL)
			if !strings.Contains(resp, "Не удалось импортировать ссылку") {
				t.Fatalf("/add %q: ответ %q", rawURL, resp)
			}
		}
		if n, err := env.store.CountRules(); err != nil || n != 0 {
			t.Fatalf("после отклонённых ссылок создано правил=%d err=%v", n, err)
		}
		if reqs := env.kufar.callRequests(); len(reqs) != 0 {
			t.Fatalf("импорт ссылок вызвал Kufar: %d запросов", len(reqs))
		}
		if got := hits.Load(); got != 0 {
			t.Fatalf("импорт ссылок обратился к тестовому HTTP-серверу: %d раз", got)
		}
		if got := counter.calls.Load(); got != 0 {
			t.Fatalf("импорт ссылок сделал сетевой запрос через DefaultTransport: %d раз", got)
		}
		if msgs := env.broker.all(); len(msgs) != 0 {
			t.Fatalf("отклонённый импорт ссылки опубликовал MQTT: %d", len(msgs))
		}
	})

	t.Run("html_regex_emoji_and_long_input", func(t *testing.T) {
		env := newSecurityEnv(t, securityConfig(0))
		const userID = int64(10)
		env.mustUser(userID, "alice")

		const rawName = `<b>& 😀 "цитата"`
		rule := env.createRule(userID, model.Rule{
			Name:            rawName,
			Queries:         []string{"a+b(c)?"},
			IncludeAny:      []string{"a+b(c)?", "😀"},
			IntervalSeconds: 120,
			Enabled:         true,
		})

		// Regex-метасимволы и эмодзи — литералы, а не шаблон.
		if !rules.Matches(rule, kufar.Ad{Subject: "Продам a+b(c)? недорого"}) {
			t.Fatal("литерал a+b(c)? не совпал с объявлением")
		}
		if rules.Matches(rule, kufar.Ad{Subject: "aaaaabcc"}) {
			t.Fatal("регулярное выражение ошибочно сработало на aaaaabcc")
		}
		if !rules.Matches(rule, kufar.Ad{Subject: "Товар 😀"}) {
			t.Fatal("эмодзи-слово не совпало с объявлением")
		}

		// Длинные значения отклоняются валидацией без паники.
		longChecks := []struct {
			name string
			rule model.Rule
		}{
			{"long_name", model.Rule{Name: strings.Repeat("я", 65), Queries: []string{"q"}, IntervalSeconds: 120}},
			{"long_query", model.Rule{Name: "x", Queries: []string{strings.Repeat("я", 101)}, IntervalSeconds: 120}},
			{"long_keyword", model.Rule{Name: "x", Queries: []string{"q"}, IncludeAny: []string{strings.Repeat("я", 51)}, IntervalSeconds: 120}},
		}
		for _, tc := range longChecks {
			if err := rules.ValidateRule(tc.rule, env.cfg.Limits); !errors.Is(err, rules.ErrValidation) {
				t.Fatalf("%s: err=%v, ожидалась ErrValidation", tc.name, err)
			}
		}
		// Длинный ввод в диалоге /add даёт понятную ошибку и не создаёт правило.
		env.send(userID, "alice", "/add")
		resp := env.send(userID, "alice", strings.Repeat("я", 101))
		if !strings.Contains(strings.ToLower(resp), "слишком длинная") {
			t.Fatalf("длинная поисковая фраза в /add: %q", resp)
		}
		env.send(userID, "alice", "/cancel")
		if n, err := env.store.CountRules(); err != nil || n != 1 {
			t.Fatalf("после длинного ввода правил=%d err=%v, ожидалось 1", n, err)
		}

		// /list, /show и /status экранируют пользовательский HTML.
		env.kufar.setAds(kufar.Ad{
			ID:           501,
			Subject:      "<script>& a+b(c)? 😀",
			Body:         "<img src=x>",
			PriceKopecks: 25000,
			URL:          "https://www.kufar.by/item/501?a=1&b=2",
			City:         "<b>Минск</b>",
			ListTime:     env.clock.Now(),
		})
		listResp := env.send(userID, "alice", "/list")
		if !strings.Contains(listResp, "&lt;b&gt;&amp; 😀") || strings.Contains(listResp, rawName) {
			t.Fatalf("/list не экранировал имя: %q", listResp)
		}
		showResp := env.send(userID, "alice", "/show "+fmt.Sprint(rule.ID))
		if !strings.Contains(showResp, "&lt;script&gt;&amp; a+b(c)? 😀") ||
			!strings.Contains(showResp, "&lt;b&gt;Минск&lt;/b&gt;") ||
			strings.Contains(showResp, "<script>") ||
			strings.Contains(showResp, "<b>Минск") {
			t.Fatalf("/show не экранировал лот: %q", showResp)
		}
		statusResp := env.send(userID, "alice", "/status")
		if !strings.Contains(statusResp, "&lt;b&gt;&amp; 😀") || strings.Contains(statusResp, rawName) {
			t.Fatalf("/status не экранировал имя правила: %q", statusResp)
		}

		// Уведомление о лоте экранирует HTML, эмодзи и обрезает длинный текст.
		notifAd := kufar.Ad{
			ID:           700,
			Subject:      "<img src=x>😀 a+b(c)? " + strings.Repeat("длинно ", 500),
			Body:         strings.Repeat("тело ", 500),
			PriceKopecks: 99900,
			URL:          "https://www.kufar.by/item/700?x=1&y=2",
			City:         "<i>&",
			ListTime:     env.clock.Now(),
		}
		if err := env.bot.NotifyNewAds(context.Background(), userID, rule, []kufar.Ad{notifAd}); err != nil {
			t.Fatalf("NotifyNewAds: %v", err)
		}
		notif := env.tg.lastMessage()
		if notif.chatID != userID {
			t.Fatalf("уведомление ушло в чат %d, ожидался %d", notif.chatID, userID)
		}
		if !strings.Contains(notif.text, "&lt;img src=x&gt;😀 a+b(c)?") ||
			strings.Contains(notif.text, "<img src=x>") {
			t.Fatalf("уведомление не экранировало HTML: %q", notif.text)
		}
		if !strings.Contains(notif.text, "&lt;i&gt;&amp;") {
			t.Fatalf("уведомление не экранировало локацию: %q", notif.text)
		}
		if n := utf8.RuneCountInString(notif.text); n > 1024 {
			t.Fatalf("длина уведомления после длинного ввода=%d > 1024", n)
		}
	})
}

type countingTransport struct {
	calls atomic.Int64
}

func (c *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	return nil, fmt.Errorf("network disabled in security test: %s", req.URL.Host)
}

func TestSecurityStartClearsNotificationsPause(t *testing.T) {
	const (
		aliceID = int64(10)
		bobID   = int64(20)
	)
	env := newSecurityEnv(t, securityConfig(0))
	env.mustUser(aliceID, "alice")
	env.mustUser(bobID, "bob")
	ruleA := env.createRule(aliceID, model.Rule{Name: "A", Queries: []string{"qa"}, IntervalSeconds: 120, Enabled: true})
	env.createRule(bobID, model.Rule{Name: "B", Queries: []string{"qb"}, IntervalSeconds: 120, Enabled: true})

	// 403 от Telegram ставит паузу уведомлений владельцу правила.
	env.tg.setSendErr(telegram.ErrBotBlocked)
	ad := kufar.Ad{ID: 1, Subject: "Лот", PriceKopecks: 1000, URL: "https://www.kufar.by/item/1", ListTime: env.clock.Now()}
	if err := env.bot.NotifyNewAds(context.Background(), aliceID, ruleA, []kufar.Ad{ad}); !errors.Is(err, telegram.ErrBotBlocked) {
		t.Fatalf("NotifyNewAds: ошибка=%v, ожидалось ErrBotBlocked", err)
	}
	env.tg.setSendErr(nil)
	if err := env.store.SetNotificationsPaused(bobID, true, env.clock.Now()); err != nil {
		t.Fatalf("SetNotificationsPaused B: %v", err)
	}

	uA, _, err := env.store.GetUser(aliceID)
	if err != nil || uA.NotificationsPausedAt == nil {
		t.Fatalf("после 403 пауза A не установлена: paused=%v err=%v", uA.NotificationsPausedAt, err)
	}
	if active, err := env.store.ListActiveRules(); err != nil || len(active) != 0 {
		t.Fatalf("при паузах активных правил=%d err=%v, ожидалось 0", len(active), err)
	}

	// /start снимает паузу только у вызывающего пользователя.
	if resp := env.send(aliceID, "alice", "/start"); !strings.Contains(resp, "Здравствуйте") {
		t.Fatalf("/start ответ: %q", resp)
	}
	uA, _, err = env.store.GetUser(aliceID)
	if err != nil || uA.NotificationsPausedAt != nil {
		t.Fatalf("после /start пауза A не снята: paused=%v err=%v", uA.NotificationsPausedAt, err)
	}
	uB, _, err := env.store.GetUser(bobID)
	if err != nil || uB.NotificationsPausedAt == nil {
		t.Fatalf("пауза B снята чужим /start: paused=%v err=%v", uB.NotificationsPausedAt, err)
	}
	active, err := env.store.ListActiveRules()
	if err != nil {
		t.Fatalf("ListActiveRules: %v", err)
	}
	if len(active) != 1 || active[0].ID != ruleA.ID {
		t.Fatalf("активные правила после /start A: %+v, ожидалось только правило A", active)
	}
}

func TestSecurityStatusOnlyMqttOwner(t *testing.T) {
	statusText := "MQTT: подключён; Планировщик: тестовый статус"

	t.Run("owner_sees_status_others_do_not", func(t *testing.T) {
		const (
			ownerID = int64(10)
			otherID = int64(20)
			adminID = int64(900)
		)
		cfg := securityConfig(ownerID)
		cfg.AdminIDs = map[int64]bool{ownerID: true, adminID: true}
		env := newSecurityEnv(t, cfg,
			telegram.WithStatusSource(func() string { return statusText }))
		env.mustUser(ownerID, "owner")
		env.mustUser(otherID, "other")
		env.mustUser(adminID, "admin")

		ownerResp := env.send(ownerID, "owner", "/status")
		if !strings.Contains(ownerResp, "MQTT: подключён") || !strings.Contains(ownerResp, "Планировщик: тестовый статус") {
			t.Fatalf("/status владельца MQTT без строки статуса: %q", ownerResp)
		}
		for _, tc := range []struct {
			id   int64
			name string
		}{
			{otherID, "other"},
			{adminID, "admin"},
		} {
			resp := env.send(tc.id, tc.name, "/status")
			if !strings.Contains(resp, "Состояние бота") {
				t.Fatalf("/status %s не выполнился: %q", tc.name, resp)
			}
			for _, leaked := range []string{"MQTT", "Планировщик", "тестовый статус"} {
				if strings.Contains(resp, leaked) {
					t.Fatalf("/status %s раскрыл статус MQTT/планировщика (%q): %q", tc.name, leaked, resp)
				}
			}
		}

		// /admin показывает статус только админу-владельцу MQTT.
		ownerAdminResp := env.send(ownerID, "owner", "/admin")
		if !strings.Contains(ownerAdminResp, "Пользователей") ||
			!strings.Contains(ownerAdminResp, "MQTT: подключён") ||
			!strings.Contains(ownerAdminResp, "Планировщик: тестовый статус") {
			t.Fatalf("/admin владельца MQTT без статистики/статуса: %q", ownerAdminResp)
		}
		adminResp := env.send(adminID, "admin", "/admin")
		if !strings.Contains(adminResp, "Пользователей") {
			t.Fatalf("/admin не-владельца не выполнился: %q", adminResp)
		}
		for _, leaked := range []string{"MQTT", "Планировщик", "тестовый статус"} {
			if strings.Contains(adminResp, leaked) {
				t.Fatalf("/admin не-владельца раскрыл статус MQTT/планировщика (%q): %q", leaked, adminResp)
			}
		}
	})

	t.Run("zero_owner_hides_status_from_everyone", func(t *testing.T) {
		env := newSecurityEnv(t, securityConfig(0),
			telegram.WithStatusSource(func() string { return statusText }))
		env.mustUser(10, "user")
		env.mustUser(900, "admin")
		resp := env.send(10, "user", "/status")
		if !strings.Contains(resp, "Состояние бота") {
			t.Fatalf("/status не выполнился: %q", resp)
		}
		for _, leaked := range []string{"MQTT", "Планировщик", "тестовый статус"} {
			if strings.Contains(resp, leaked) {
				t.Fatalf("/status при OwnerTelegramID=0 раскрыл %q: %q", leaked, resp)
			}
		}
		adminResp := env.send(900, "admin", "/admin")
		if !strings.Contains(adminResp, "Пользователей") {
			t.Fatalf("/admin при OwnerTelegramID=0 не выполнился: %q", adminResp)
		}
		for _, leaked := range []string{"MQTT", "Планировщик", "тестовый статус"} {
			if strings.Contains(adminResp, leaked) {
				t.Fatalf("/admin при OwnerTelegramID=0 раскрыл %q: %q", leaked, adminResp)
			}
		}
	})
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestSecurityLogsDoNotLeakSecretsOrUserText(t *testing.T) {
	var logBuf syncBuffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(oldLogger) })

	// Пароль MQTT скрывается при ошибке публикации.
	cfg := securityConfig(42)
	broker := &fakeBroker{err: errors.New("broker auth failed: " + cfg.MQTT.Password)}
	pub := mqtt.NewPublisher(cfg.MQTT, broker)
	pub.PublishNewAd(model.Rule{ID: 7, OwnerID: 42, Name: "owner"}, kufar.Ad{
		ID: 555, Subject: "Лот", PriceKopecks: 1000, ListTime: securityBaseTime,
	})
	logs := logBuf.String()
	if strings.Contains(logs, cfg.MQTT.Password) {
		t.Fatalf("пароль MQTT попал в лог: %q", logs)
	}
	if !strings.Contains(logs, "[скрыто]") {
		t.Fatalf("в логе нет маркера скрытия пароля MQTT: %q", logs)
	}

	// Текст поисковой фразы пользователя не попадает в лог и last_error.
	env := newSecurityEnv(t, securityConfig(0))
	const secretQuery = "секретная-фраза-пользователя"
	env.mustUser(10, "alice")
	env.createRule(10, model.Rule{Name: "rule", Queries: []string{secretQuery}, IntervalSeconds: 120, Enabled: true})
	env.kufar.setErr(errors.New("Kufar error: " + secretQuery))
	monitor := rules.NewMonitor(env.store, env.kufar, env.bot, env.pub, env.cfg.Limits)
	if err := monitor.RunOnce(context.Background(), securityBaseTime.Add(time.Minute)); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	logs = logBuf.String()
	if strings.Contains(logs, secretQuery) {
		t.Fatalf("поисковая фраза пользователя попала в лог: %q", logs)
	}
	if !strings.Contains(logs, "[фраза скрыта]") {
		t.Fatalf("в логе нет маркера скрытия фразы: %q", logs)
	}
	allRules, err := env.store.ListActiveRules()
	if err != nil || len(allRules) != 1 {
		t.Fatalf("ListActiveRules: len=%d err=%v", len(allRules), err)
	}
	stored, ok, err := env.store.GetRule(allRules[0].ID)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	if strings.Contains(stored.LastError, secretQuery) {
		t.Fatalf("фраза пользователя попала в last_error: %q", stored.LastError)
	}
	if strings.Contains(logs, env.cfg.TelegramToken) || strings.Contains(logs, env.cfg.MQTT.Password) {
		t.Fatalf("в лог попали секреты конфигурации: %q", logs)
	}
}

func TestQuietSharedAdAndBlockedSellerAfterRestart(t *testing.T) {
	env := newSecurityEnv(t, securityConfig(0))
	for _, owner := range []int64{10, 20} {
		env.mustUser(owner, "owner")
		env.createRule(owner, model.Rule{Queries: []string{"q"}, Enabled: true, IntervalSeconds: 7200})
	}
	env.createRule(10, model.Rule{Queries: []string{"q"}, Enabled: true, IntervalSeconds: 7200})
	env.send(10, "owner", "/quiet 13:00 13:30")
	a := kufar.Ad{ID: 1, AccountID: "seller", Subject: "router", URL: "https://kufar.by/item/1", ListTime: securityBaseTime.Add(time.Minute)}
	b := a
	b.ID = 2
	b.AccountID = "other"
	b.Subject = "modem"
	env.kufar.setAds(a, b)
	m := rules.NewMonitor(env.store, env.kufar, env.bot, nil, env.cfg.Limits)
	if err := m.RunOnce(context.Background(), securityBaseTime.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(env.tg.messagesTo(10)) != 1 || len(env.tg.messagesTo(20)) != 2 {
		t.Fatal("quiet hour isolation")
	}
	env.send(10, "owner", "/show 1")
	env.callback(10, "hide:1", 1)
	env.callback(10, "fav:2", 1)
	if err := env.store.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(env.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	bot := telegram.NewBot(env.cfg, st, rules.NewService(st, env.kufar, env.cfg.Limits, nil), env.tg, telegram.WithBotClock(env.clock.Now), telegram.WithBotSleep(env.clock.Sleep))
	m = rules.NewMonitor(st, env.kufar, bot, nil, env.cfg.Limits)
	env.kufar.setAds()
	if err := m.RunOnce(context.Background(), securityBaseTime.Add(31*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := env.tg.messagesTo(10); len(got) != 3 || !strings.Contains(got[2].text, "modem") {
		t.Fatalf("expected one deferred delivery, got %d messages", len(got))
	}
	favorites, _, err := st.Favorites(10, 0)
	if err != nil || len(favorites) != 1 || favorites[0].ID != 2 {
		t.Fatal(favorites, err)
	}
	if err := st.DeleteUser(10); err != nil {
		t.Fatal(err)
	}
	favorites, _, err = st.Favorites(10, 0)
	if err != nil || len(favorites) != 0 {
		t.Fatal("favorites not cleared")
	}
	blocks, err := st.BlockedSellers(10)
	if err != nil || len(blocks) != 0 {
		t.Fatal("blocks not cleared")
	}
}
