package telegram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/config"
	"kufar-bot/internal/model"
	"kufar-bot/internal/rules"
	"kufar-bot/internal/store"
)

type sentMessage struct {
	chatID int64
	text   string
	markup *tgbotapi.InlineKeyboardMarkup
}

type editedMessage struct {
	chatID    int64
	messageID int
	text      string
	markup    *tgbotapi.InlineKeyboardMarkup
}

type answeredCallback struct {
	callbackID string
	text       string
}

type sentPhoto struct {
	chatID   int64
	photoURL string
	caption  string
	markup   *tgbotapi.InlineKeyboardMarkup
}

type fakeTelegram struct {
	mu           sync.Mutex
	messages     []sentMessage
	edits        []editedMessage
	answers      []answeredCallback
	photos       []sentPhoto
	nextID       int
	updateConfig *tgbotapi.UpdateConfig
	updates      chan tgbotapi.Update
	stopped      bool
}

func (f *fakeTelegram) SendMessage(chatID int64, text string, markup *tgbotapi.InlineKeyboardMarkup) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.messages = append(f.messages, sentMessage{chatID: chatID, text: text, markup: markup})
	return f.nextID, nil
}

func (f *fakeTelegram) EditMessage(chatID int64, messageID int, text string, markup *tgbotapi.InlineKeyboardMarkup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, editedMessage{chatID: chatID, messageID: messageID, text: text, markup: markup})
	return nil
}

func (f *fakeTelegram) SendPhoto(chatID int64, photoURL, caption string, markup *tgbotapi.InlineKeyboardMarkup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.photos = append(f.photos, sentPhoto{chatID: chatID, photoURL: photoURL, caption: caption, markup: markup})
	return nil
}

func (f *fakeTelegram) AnswerCallback(callbackID, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, answeredCallback{callbackID: callbackID, text: text})
	return nil
}

func (f *fakeTelegram) GetUpdatesChan(cfg tgbotapi.UpdateConfig) tgbotapi.UpdatesChannel {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateConfig = &cfg
	if f.updates == nil {
		f.updates = make(chan tgbotapi.Update)
	}
	return f.updates
}

func (f *fakeTelegram) StopReceivingUpdates() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
}

func (f *fakeTelegram) sentMessages() []sentMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]sentMessage, len(f.messages))
	copy(out, f.messages)
	return out
}

func (f *fakeTelegram) lastSent() sentMessage {
	msgs := f.sentMessages()
	if len(msgs) == 0 {
		return sentMessage{}
	}
	return msgs[len(msgs)-1]
}

func (f *fakeTelegram) answered() []answeredCallback {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]answeredCallback, len(f.answers))
	copy(out, f.answers)
	return out
}

func testLimits() config.Limits {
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

type testEnv struct {
	bot   *Bot
	store *store.Store
	svc   *rules.Service
	tg    *fakeTelegram
}

func newTestEnv(t *testing.T, cfg config.Config, opts ...BotOption) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := rules.NewService(st, nil, testLimits(), nil)
	tg := &fakeTelegram{}
	bot := NewBot(cfg, st, svc, tg, opts...)
	return &testEnv{bot: bot, store: st, svc: svc, tg: tg}
}

func mustUser(t *testing.T, st *store.Store, id int64, username string, now time.Time) {
	t.Helper()
	if _, err := st.EnsureUser(id, username, now); err != nil {
		t.Fatalf("EnsureUser(%d): %v", id, err)
	}
}

func privateMessageUpdate(fromID int64, username, text string) tgbotapi.Update {
	return tgbotapi.Update{
		UpdateID: 1,
		Message: &tgbotapi.Message{
			MessageID: 10,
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
			ID:   fmt.Sprintf("cb-%d-%d", fromID, messageID),
			From: &tgbotapi.User{ID: fromID, UserName: "name"},
			Message: &tgbotapi.Message{
				MessageID: messageID,
				Chat:      &tgbotapi.Chat{ID: fromID, Type: "private"},
			},
			Data: data,
		},
	}
}

func (e *testEnv) handle(t *testing.T, u tgbotapi.Update) error {
	t.Helper()
	if err := e.bot.HandleUpdate(context.Background(), u); err != nil {
		t.Fatalf("HandleUpdate: %v", err)
	}
	return nil
}

func TestAuthorizeClosedAndOpenAndBlocked(t *testing.T) {
	now := time.Unix(1700000000, 0)
	t.Run("closed", func(t *testing.T) {
		cfg := config.Config{
			AdminIDs:   map[int64]bool{99: true},
			AccessMode: "closed",
			AllowedIDs: map[int64]bool{10: true},
		}
		env := newTestEnv(t, cfg, WithBotClock(func() time.Time { return now }))

		// Чужой в closed игнорируется без ответа и без создания записи.
		env.handle(t, privateMessageUpdate(5, "stranger", "/start"))
		if got := len(env.tg.sentMessages()); got != 0 {
			t.Fatalf("closed stranger получил %d ответов, ожидалось 0", got)
		}
		if _, ok, err := env.store.GetUser(5); err != nil || ok {
			t.Fatalf("closed stranger не должен создаваться: ok=%v err=%v", ok, err)
		}

		// Разрешённый пользователь получает ответ; username обновляется.
		env.handle(t, privateMessageUpdate(10, "oldname", "/start"))
		if got := len(env.tg.sentMessages()); got != 1 {
			t.Fatalf("closed allowed получил %d ответов, ожидалось 1", got)
		}
		env.handle(t, privateMessageUpdate(10, "newname", "/start"))
		u, ok, err := env.store.GetUser(10)
		if err != nil || !ok {
			t.Fatalf("GetUser(10): ok=%v err=%v", ok, err)
		}
		if u.Username != "newname" {
			t.Fatalf("username=%q, ожидалось newname", u.Username)
		}

		// Админ разрешён всегда, даже вне AllowedIDs.
		env.handle(t, privateMessageUpdate(99, "admin", "/start"))
		if got := len(env.tg.sentMessages()); got != 3 {
			t.Fatalf("admin получил ответ? всего ответов %d, ожидалось 3", got)
		}
	})

	t.Run("open_and_blocked", func(t *testing.T) {
		cfg := config.Config{
			AdminIDs:   map[int64]bool{99: true},
			AccessMode: "open",
		}
		env := newTestEnv(t, cfg, WithBotClock(func() time.Time { return now }))

		env.handle(t, privateMessageUpdate(11, "newuser", "/start"))
		if got := len(env.tg.sentMessages()); got != 1 {
			t.Fatalf("open /start: ответов %d, ожидалось 1", got)
		}
		u, ok, err := env.store.GetUser(11)
		if err != nil || !ok {
			t.Fatalf("open /start не создал пользователя: ok=%v err=%v", ok, err)
		}
		if u.Username != "newuser" {
			t.Fatalf("username=%q, ожидалось newuser", u.Username)
		}

		if err := env.store.BlockUser(11, true, now); err != nil {
			t.Fatalf("BlockUser: %v", err)
		}
		env.handle(t, privateMessageUpdate(11, "newuser", "/start"))
		last := env.tg.lastSent()
		if !strings.Contains(last.text, "Доступ ограничен") {
			t.Fatalf("заблокированный получил %q, ожидалось «Доступ ограничен»", last.text)
		}
		if got := len(env.tg.sentMessages()); got != 2 {
			t.Fatalf("заблокированный: ответов %d, ожидалось 2", got)
		}
		u, _, err = env.store.GetUser(11)
		if err != nil {
			t.Fatalf("GetUser: %v", err)
		}
		if u.BlockedAt == nil {
			t.Fatal("блокировка пользователя пропала после его сообщения")
		}
	})
}

func TestClosedModeUnauthorizedAccessLoggedWithoutContent(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := config.Config{
		AdminIDs:   map[int64]bool{99: true},
		AccessMode: "closed",
		AllowedIDs: map[int64]bool{10: true},
	}
	env := newTestEnv(t, cfg, WithBotClock(func() time.Time { return now }))

	oldLogger := slog.Default()
	buf := &lockedBuffer{}
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(oldLogger) })

	const messageText = "секретный текст сообщения"
	env.handle(t, privateMessageUpdate(5, "stranger_name", messageText))

	logText := buf.String()
	if !strings.Contains(logText, "user_id=5") || !strings.Contains(logText, "закрытом режиме") {
		t.Fatalf("отказ в закрытом режиме не залогирован с user_id: %q", logText)
	}
	if strings.Contains(logText, messageText) || strings.Contains(logText, "stranger_name") {
		t.Fatalf("лог содержит текст/имя пользователя: %q", logText)
	}
	if got := len(env.tg.sentMessages()); got != 0 {
		t.Fatalf("закрытый режим ответил постороннему: %d сообщений", got)
	}
}

func TestNonAdminCannotUseAdminCommands(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := config.Config{
		AdminIDs:   map[int64]bool{1: true},
		AccessMode: "open",
	}
	env := newTestEnv(t, cfg, WithBotClock(func() time.Time { return now }))
	mustUser(t, env.store, 7, "ordinary", now)
	mustUser(t, env.store, 8, "victim", now)

	commands := []string{"/admin", "/admin block 8", "/admin users", "/admin unblock 8", "/admin block 7"}
	for _, cmd := range commands {
		now = now.Add(2 * time.Second)
		before := len(env.tg.sentMessages())
		env.handle(t, privateMessageUpdate(7, "ordinary", cmd))
		msgs := env.tg.sentMessages()
		if len(msgs) != before+1 {
			t.Fatalf("%q: ожидался один ответ, получено %d", cmd, len(msgs)-before)
		}
		if !strings.Contains(msgs[len(msgs)-1].text, "Недостаточно прав") {
			t.Fatalf("%q: ответ %q не содержит отказ", cmd, msgs[len(msgs)-1].text)
		}
	}

	for _, id := range []int64{7, 8} {
		u, ok, err := env.store.GetUser(id)
		if err != nil || !ok {
			t.Fatalf("GetUser(%d): ok=%v err=%v", id, ok, err)
		}
		if u.BlockedAt != nil {
			t.Fatalf("пользователь %d был заблокирован обычным пользователем", id)
		}
	}
}

func TestAdminBlockUnblockAndCannotBlockAdmin(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := config.Config{
		AdminIDs:   map[int64]bool{1: true, 2: true},
		AccessMode: "closed",
		AllowedIDs: map[int64]bool{7: true, 8: true},
		MQTT:       config.MQTTConfig{OwnerTelegramID: 1},
	}
	env := newTestEnv(t, cfg, WithStatusSource(func() string { return "MQTT: online; Monitor: ok" }), WithBotClock(func() time.Time { return now }))

	mustUser(t, env.store, 7, "user7", now)
	mustUser(t, env.store, 8, "user8", now)
	if _, err := env.svc.CreateRule(context.Background(), 7, model.Rule{Name: "r1", Queries: []string{"q1"}, IntervalSeconds: 120, Enabled: true}); err != nil {
		t.Fatalf("CreateRule r1: %v", err)
	}
	if _, err := env.svc.CreateRule(context.Background(), 7, model.Rule{Name: "r2", Queries: []string{"q2"}, IntervalSeconds: 120, Enabled: true}); err != nil {
		t.Fatalf("CreateRule r2: %v", err)
	}

	// /admin показывает статистику и подключённую строку состояния.
	env.handle(t, privateMessageUpdate(1, "admin1", "/admin"))
	if msg := env.tg.lastSent().text; !strings.Contains(msg, "Пользователей") || !strings.Contains(msg, "MQTT: online; Monitor: ok") {
		t.Fatalf("/admin ответ не содержит статистику/статус: %q", msg)
	}

	now = now.Add(2 * time.Second)
	env.handle(t, privateMessageUpdate(1, "admin1", "/admin block 7"))
	if msg := env.tg.lastSent().text; !strings.Contains(msg, "заблокирован") {
		t.Fatalf("/admin block 7 ответ: %q", msg)
	}
	if u, _, err := env.store.GetUser(7); err != nil || u.BlockedAt == nil {
		t.Fatalf("пользователь 7 не заблокирован: blocked=%v err=%v", u.BlockedAt, err)
	}

	// Админ не может заблокировать себя или другого админа.
	for _, cmd := range []string{"/admin block 1", "/admin block 2"} {
		now = now.Add(2 * time.Second)
		env.handle(t, privateMessageUpdate(1, "admin1", cmd))
		if msg := env.tg.lastSent().text; !strings.Contains(msg, "администратор") && !strings.Contains(msg, "Нельзя") {
			t.Fatalf("%s: неожиданный ответ %q", cmd, msg)
		}
	}
	if u, _, err := env.store.GetUser(1); err != nil || u.BlockedAt != nil {
		t.Fatalf("админ 1 заблокирован: blocked=%v err=%v", u.BlockedAt, err)
	}
	if u, _, err := env.store.GetUser(2); err != nil || u.BlockedAt != nil {
		t.Fatalf("админ 2 заблокирован: blocked=%v err=%v", u.BlockedAt, err)
	}
	if u, _, err := env.store.GetUser(7); err != nil || u.BlockedAt == nil {
		t.Fatalf("пользователь 7 должен остаться заблокированным")
	}

	now = now.Add(2 * time.Second)
	env.handle(t, privateMessageUpdate(1, "admin1", "/admin users"))
	usersMsg := env.tg.lastSent().text
	for _, want := range []string{"7", "user7", "2", "заблокирован", "8", "user8"} {
		if !strings.Contains(usersMsg, want) {
			t.Fatalf("/admin users не содержит %q: %q", want, usersMsg)
		}
	}

	now = now.Add(2 * time.Second)
	env.handle(t, privateMessageUpdate(1, "admin1", "/admin unblock 7"))
	if msg := env.tg.lastSent().text; !strings.Contains(msg, "разблокирован") {
		t.Fatalf("/admin unblock 7 ответ: %q", msg)
	}
	if u, _, err := env.store.GetUser(7); err != nil || u.BlockedAt != nil {
		t.Fatalf("пользователь 7 не разблокирован: blocked=%v err=%v", u.BlockedAt, err)
	}
}

func TestDeleteMeOnlyDeletesCaller(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := config.Config{
		AdminIDs:   map[int64]bool{1: true},
		AccessMode: "open",
	}
	env := newTestEnv(t, cfg, WithBotClock(func() time.Time { return now }))
	mustUser(t, env.store, 10, "alice", now)
	mustUser(t, env.store, 20, "bob", now)
	ruleA, err := env.svc.CreateRule(context.Background(), 10, model.Rule{Name: "a", Queries: []string{"a"}, IntervalSeconds: 120, Enabled: true})
	if err != nil {
		t.Fatalf("CreateRule A: %v", err)
	}
	if err := env.store.MarkSeen(ruleA.ID, []model.SeenAd{{AdID: 555, ListedAt: now}}, now); err != nil {
		t.Fatalf("MarkSeen A: %v", err)
	}
	ruleB, err := env.svc.CreateRule(context.Background(), 20, model.Rule{Name: "b", Queries: []string{"b"}, IntervalSeconds: 120, Enabled: true})
	if err != nil {
		t.Fatalf("CreateRule B: %v", err)
	}
	if err := env.store.MarkSeen(ruleB.ID, []model.SeenAd{{AdID: 777, ListedAt: now}}, now); err != nil {
		t.Fatalf("MarkSeen B: %v", err)
	}

	env.handle(t, privateMessageUpdate(10, "alice", "/delete_me"))
	confirm := env.tg.lastSent()
	if !strings.Contains(strings.ToLower(confirm.text), "удал") {
		t.Fatalf("подтверждение /delete_me: %q", confirm.text)
	}
	if confirm.markup == nil {
		t.Fatal("подтверждение /delete_me без inline-кнопок")
	}
	dataSet := map[string]bool{}
	for _, row := range confirm.markup.InlineKeyboard {
		for _, btn := range row {
			if btn.CallbackData != nil {
				dataSet[*btn.CallbackData] = true
			}
		}
	}
	if !dataSet[cbDeleteMeYes] || !dataSet[cbDeleteMeNo] {
		t.Fatalf("в подтверждении нет кнопок %q/%q: %v", cbDeleteMeYes, cbDeleteMeNo, dataSet)
	}
	if _, ok, err := env.store.GetUser(10); err != nil || !ok {
		t.Fatal("данные A удалены до подтверждения")
	}

	// Отмена не удаляет.
	env.handle(t, callbackUpdate(10, cbDeleteMeNo, 100))
	if _, ok, _ := env.store.GetUser(10); !ok {
		t.Fatal("deleteme:no удалил пользователя A")
	}
	if rulesA, _ := env.store.ListRulesByOwner(10); len(rulesA) != 1 {
		t.Fatalf("deleteme:no изменил правила A: %d", len(rulesA))
	}

	// Подтверждение удаляет только вызывающего.
	env.handle(t, callbackUpdate(10, cbDeleteMeYes, 100))
	if _, ok, err := env.store.GetUser(10); err != nil || ok {
		t.Fatalf("пользователь A не удалён: ok=%v err=%v", ok, err)
	}
	if rulesA, err := env.store.ListRulesByOwner(10); err != nil || len(rulesA) != 0 {
		t.Fatalf("правила A не удалены: len=%d err=%v", len(rulesA), err)
	}
	if _, ok, err := env.store.GetUser(20); err != nil || !ok {
		t.Fatalf("пользователь B удалён вместе с A: ok=%v err=%v", ok, err)
	}
	rulesB, err := env.store.ListRulesByOwner(20)
	if err != nil || len(rulesB) != 1 {
		t.Fatalf("правила B затронуты: len=%d err=%v", len(rulesB), err)
	}
	seenB, err := env.store.SeenIDs(ruleB.ID)
	if err != nil || !seenB[777] {
		t.Fatalf("seen_ads B затронуты: %v err=%v", seenB, err)
	}

	// Повторный callback безопасен и не задевает B.
	env.handle(t, callbackUpdate(10, cbDeleteMeYes, 100))
	if _, ok, _ := env.store.GetUser(20); !ok {
		t.Fatal("повторный callback удалил B")
	}
	if rulesB, _ := env.store.ListRulesByOwner(20); len(rulesB) != 1 {
		t.Fatal("повторный callback задел правила B")
	}
}

func TestRateLimiterDropsBurstOverflow(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := config.Config{
		AdminIDs:   map[int64]bool{1: true},
		AccessMode: "closed",
		AllowedIDs: map[int64]bool{10: true, 11: true},
	}
	env := newTestEnv(t, cfg, WithBotClock(func() time.Time { return now }))

	for i := 0; i < 6; i++ {
		env.handle(t, privateMessageUpdate(10, "u", "/start"))
	}
	if got := len(env.tg.sentMessages()); got != 5 {
		t.Fatalf("после 6 команд при том же now ответов %d, ожидалось 5", got)
	}

	// Чужой пользователь имеет собственный bucket.
	env.handle(t, privateMessageUpdate(11, "v", "/start"))
	if got := len(env.tg.sentMessages()); got != 6 {
		t.Fatalf("другой пользователь не должен страдать от лимита: ответов %d, ожидалось 6", got)
	}

	now = now.Add(time.Second)
	env.handle(t, privateMessageUpdate(10, "u", "/start"))
	if got := len(env.tg.sentMessages()); got != 7 {
		t.Fatalf("после секунды команда должна пройти: ответов %d, ожидалось 7", got)
	}
}

func TestNonPrivateAndUnsupportedUpdatesIgnored(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := config.Config{
		AdminIDs:   map[int64]bool{1: true},
		AccessMode: "open",
	}
	env := newTestEnv(t, cfg)
	mustUser(t, env.store, 5, "user5", now)

	groupMsg := privateMessageUpdate(5, "user5", "/start")
	groupMsg.Message.Chat = &tgbotapi.Chat{ID: -100500, Type: "group"}
	env.handle(t, groupMsg)

	groupCb := callbackUpdate(5, cbDeleteMeYes, 1)
	groupCb.CallbackQuery.Message.Chat = &tgbotapi.Chat{ID: -100500, Type: "supergroup"}
	env.handle(t, groupCb)

	edited := privateMessageUpdate(5, "user5", "/delete_me")
	env.handle(t, tgbotapi.Update{UpdateID: 3, EditedMessage: edited.Message})
	env.handle(t, tgbotapi.Update{UpdateID: 4})
	env.handle(t, tgbotapi.Update{UpdateID: 5, InlineQuery: &tgbotapi.InlineQuery{ID: "q", From: &tgbotapi.User{ID: 5}}})

	if got := len(env.tg.sentMessages()); got != 0 {
		t.Fatalf("неприватные/неподдерживаемые обновления дали ответы: %d", got)
	}
	if got := len(env.tg.answered()); got != 0 {
		t.Fatalf("неприватные callback были отвечены: %d", got)
	}
	if _, ok, _ := env.store.GetUser(5); !ok {
		t.Fatal("пользователь 5 должен остаться в базе")
	}
}

func TestMalformedCallbackSafe(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := config.Config{
		AdminIDs:   map[int64]bool{1: true},
		AccessMode: "open",
	}
	env := newTestEnv(t, cfg, WithBotClock(func() time.Time { return now }))
	mustUser(t, env.store, 10, "alice", now)
	if _, err := env.svc.CreateRule(context.Background(), 10, model.Rule{Name: "a", Queries: []string{"a"}, IntervalSeconds: 120, Enabled: true}); err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	inputs := []string{
		"", "deleteme:", "deleteme:yes:extra", "deleteme:YES", "rule:pause:abc",
		"rule:delete:-1", "admin", "dlg:geo:all", strings.Repeat("x", 4096), "🙂deleteme:yes",
	}
	for i, data := range inputs {
		now = now.Add(time.Second)
		env.handle(t, callbackUpdate(10, data, 200+i))
	}
	if _, ok, _ := env.store.GetUser(10); !ok {
		t.Fatal("некорректный callback удалил пользователя")
	}
	rulesA, err := env.store.ListRulesByOwner(10)
	if err != nil || len(rulesA) != 1 {
		t.Fatalf("некорректный callback изменил правила: len=%d err=%v", len(rulesA), err)
	}
	// На корректные callback-запросы отвечаем, чтобы клиент не висел.
	if got := len(env.tg.answered()); got != len(inputs) {
		t.Fatalf("отвечено callback %d, ожидалось %d", got, len(inputs))
	}
}

func TestRunConfigAndCancellation(t *testing.T) {
	cfg := config.Config{AdminIDs: map[int64]bool{1: true}, AccessMode: "closed"}
	env := newTestEnv(t, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := env.bot.Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run(ctx) error=%v, ожидалось context.Canceled", err)
	}
	env.tg.mu.Lock()
	updateCfg := env.tg.updateConfig
	stopped := env.tg.stopped
	env.tg.mu.Unlock()
	if updateCfg == nil || updateCfg.Timeout != 30 {
		t.Fatalf("UpdateConfig=%+v, ожидался Timeout 30", updateCfg)
	}
	if !stopped {
		t.Fatal("StopReceivingUpdates не вызван")
	}
}

func TestPollingTransportErrorHidesToken(t *testing.T) {
	const token = "123:super-secret-token"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"Test","username":"test_bot"}}`))
			return
		}
		// Обрываем соединение на getUpdates, чтобы клиент получил сетевую
		// ошибку, URL которой содержит токен бота.
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	api, err := tgbotapi.NewBotAPIWithClient(token, srv.URL+"/bot%s/%s", srv.Client())
	if err != nil {
		t.Fatalf("NewBotAPIWithClient: %v", err)
	}
	client := &apiClient{api: api}

	oldLogger := slog.Default()
	buf := &lockedBuffer{}
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(oldLogger) })

	updates := client.GetUpdatesChan(tgbotapi.UpdateConfig{Timeout: 30})
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(buf.String(), "ошибка получения обновлений Telegram") {
		if time.Now().After(deadline) {
			client.StopReceivingUpdates()
			t.Fatalf("ошибка опроса не залогирована: %q", buf.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	client.StopReceivingUpdates()
	client.StopReceivingUpdates() // повторная остановка безопасна
	select {
	case _, ok := <-updates:
		if ok {
			t.Fatal("неожиданное обновление в канале")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("канал обновлений не закрыт после остановки")
	}

	logText := buf.String()
	if strings.Contains(logText, token) {
		t.Fatalf("токен попал в лог: %q", logText)
	}
	if !strings.Contains(logText, "[скрыто]") {
		t.Fatalf("в логе нет замаскированного URL: %q", logText)
	}

	raw := errors.New(`Post "https://api.telegram.org/bot` + token + `/getUpdates": dial tcp: refused`)
	safe := client.sanitizePollError(raw)
	if safe == nil {
		t.Fatal("sanitizePollError вернул nil")
	}
	if strings.Contains(safe.Error(), token) {
		t.Fatalf("очищенная ошибка содержит токен: %q", safe.Error())
	}
	if !strings.Contains(safe.Error(), "[скрыто]") {
		t.Fatalf("очищенная ошибка не содержит маркер: %q", safe.Error())
	}

	if got := pollRetryDelay(&RateLimitError{RetryAfter: 7 * time.Second}); got != 7*time.Second {
		t.Fatalf("pollRetryDelay(429)=%v, ожидалось 7s", got)
	}
	if got := pollRetryDelay(errors.New("network")); got != pollErrorRetryDelay {
		t.Fatalf("pollRetryDelay(network)=%v, ожидалось %v", got, pollErrorRetryDelay)
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type apiTestServer struct {
	srv  *httptest.Server
	api  *apiClient
	mu   sync.Mutex
	mode string
	form url.Values
}

func newAPITestServer(t *testing.T) *apiTestServer {
	t.Helper()
	ts := &apiTestServer{mode: "ok"}
	ts.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"Test","username":"test_bot"}}`))
			return
		}
		_ = r.ParseForm()
		ts.mu.Lock()
		mode := ts.mode
		ts.form = r.Form
		ts.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "403":
			_, _ = w.Write([]byte(`{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`))
		case "429":
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":7}}`))
		default:
			if strings.HasSuffix(r.URL.Path, "/sendPhoto") {
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":43}}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42}}`))
		}
	}))
	t.Cleanup(ts.srv.Close)
	api, err := tgbotapi.NewBotAPIWithClient("123:secret-token", ts.srv.URL+"/bot%s/%s", ts.srv.Client())
	if err != nil {
		t.Fatalf("NewBotAPIWithClient: %v", err)
	}
	ts.api = &apiClient{api: api}
	return ts
}

func (ts *apiTestServer) setMode(mode string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.mode = mode
}

func (ts *apiTestServer) lastForm() url.Values {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.form
}

func TestTelegramClientMessagesAndErrorMapping(t *testing.T) {
	ts := newAPITestServer(t)
	markup := tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("Да", cbDeleteMeYes),
	))

	id, err := ts.api.SendMessage(7, "Привет", &markup)
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if id != 42 {
		t.Fatalf("messageID=%d, ожидалось 42", id)
	}
	form := ts.lastForm()
	if form.Get("chat_id") != "7" || form.Get("text") != "Привет" || form.Get("parse_mode") != "HTML" {
		t.Fatalf("неожиданные параметры sendMessage: %v", form)
	}
	if !strings.Contains(form.Get("reply_markup"), cbDeleteMeYes) {
		t.Fatalf("reply_markup не содержит callback: %q", form.Get("reply_markup"))
	}

	if err := ts.api.SendPhoto(7, "https://example.test/p.jpg", "<b>Лот</b>", nil); err != nil {
		t.Fatalf("SendPhoto: %v", err)
	}
	form = ts.lastForm()
	if form.Get("photo") != "https://example.test/p.jpg" || form.Get("caption") != "<b>Лот</b>" || form.Get("parse_mode") != "HTML" {
		t.Fatalf("неожиданные параметры sendPhoto: %v", form)
	}

	if err := ts.api.EditMessage(7, 42, "Новый текст", nil); err != nil {
		t.Fatalf("EditMessage: %v", err)
	}
	form = ts.lastForm()
	if form.Get("message_id") != "42" || form.Get("text") != "Новый текст" || form.Get("parse_mode") != "HTML" {
		t.Fatalf("неожиданные параметры editMessageText: %v", form)
	}

	if err := ts.api.AnswerCallback("cb-1", "Готово"); err != nil {
		t.Fatalf("AnswerCallback: %v", err)
	}
	form = ts.lastForm()
	if form.Get("callback_query_id") != "cb-1" || form.Get("text") != "Готово" {
		t.Fatalf("неожиданные параметры answerCallbackQuery: %v", form)
	}

	ts.setMode("403")
	if _, err := ts.api.SendMessage(7, "x", nil); !errors.Is(err, ErrBotBlocked) {
		t.Fatalf("403 -> %v, ожидалось ErrBotBlocked", err)
	}
	if err := ts.api.SendPhoto(7, "https://example.test/p.jpg", "c", nil); !errors.Is(err, ErrBotBlocked) {
		t.Fatalf("403 sendPhoto -> %v, ожидалось ErrBotBlocked", err)
	}

	ts.setMode("429")
	if _, err := ts.api.SendMessage(7, "x", nil); err == nil {
		t.Fatal("429 должен вернуть RateLimitError")
	} else {
		var rl *RateLimitError
		if !errors.As(err, &rl) {
			t.Fatalf("429 -> %T %v, ожидалось *RateLimitError", err, err)
		}
		if rl.RetryAfter != 7*time.Second {
			t.Fatalf("RetryAfter=%v, ожидалось 7s", rl.RetryAfter)
		}
		if rl.Error() == "" {
			t.Fatal("RateLimitError.Error() пуст")
		}
	}

	// Прямое значение tgbotapi.Error тоже должно распознаваться.
	if err := mapTelegramError(tgbotapi.Error{Code: 403, Message: "blocked"}); !errors.Is(err, ErrBotBlocked) {
		t.Fatalf("ошибка-значение 403 -> %v", err)
	}
	if err := mapTelegramError(&tgbotapi.Error{Code: 429, ResponseParameters: tgbotapi.ResponseParameters{RetryAfter: 2}}); err == nil {
		t.Fatal("ошибка-указатель 429 не распознана")
	} else {
		var rl *RateLimitError
		if !errors.As(err, &rl) || rl.RetryAfter != 2*time.Second {
			t.Fatalf("ошибка-указатель 429 -> %v", err)
		}
	}

	// Сетевая ошибка не должна раскрывать токен.
	raw := errors.New("Post https://api.telegram.org/bot123:secret-token/getMe: dial tcp: refused")
	if got := redactToken(raw.Error(), "123:secret-token"); strings.Contains(got, "123:secret-token") {
		t.Fatalf("токен не скрыт: %q", got)
	}
}
