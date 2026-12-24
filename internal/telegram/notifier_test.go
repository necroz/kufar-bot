package telegram

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/rules"
	"kufar-bot/internal/store"
)

// notifierFakeTelegram — управляемый Telegram-клиент для тестов уведомлений.
type notifierFakeTelegram struct {
	mu sync.Mutex

	messages    []sentMessage
	photos      []sentPhoto
	msgCalls    int
	photoCalls  int
	msgResults  []error
	photoResult []error
}

func (f *notifierFakeTelegram) next(queue *[]error) error {
	if len(*queue) == 0 {
		return nil
	}
	err := (*queue)[0]
	*queue = (*queue)[1:]
	return err
}

func (f *notifierFakeTelegram) SendMessage(chatID int64, text string, markup *tgbotapi.InlineKeyboardMarkup) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgCalls++
	f.messages = append(f.messages, sentMessage{chatID: chatID, text: text, markup: markup})
	if err := f.next(&f.msgResults); err != nil {
		return 0, err
	}
	return f.msgCalls, nil
}

func (f *notifierFakeTelegram) EditMessage(chatID int64, messageID int, text string, markup *tgbotapi.InlineKeyboardMarkup) error {
	return nil
}

func (f *notifierFakeTelegram) SendPhoto(chatID int64, photoURL, caption string, markup *tgbotapi.InlineKeyboardMarkup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.photoCalls++
	f.photos = append(f.photos, sentPhoto{chatID: chatID, photoURL: photoURL, caption: caption, markup: markup})
	return f.next(&f.photoResult)
}

func (f *notifierFakeTelegram) AnswerCallback(callbackID, text string) error {
	return nil
}

func (f *notifierFakeTelegram) GetUpdatesChan(cfg tgbotapi.UpdateConfig) tgbotapi.UpdatesChannel {
	return make(chan tgbotapi.Update)
}

func (f *notifierFakeTelegram) StopReceivingUpdates() {}

func (f *notifierFakeTelegram) messageList() []sentMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]sentMessage, len(f.messages))
	copy(out, f.messages)
	return out
}

func (f *notifierFakeTelegram) photoList() []sentPhoto {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]sentPhoto, len(f.photos))
	copy(out, f.photos)
	return out
}

func (f *notifierFakeTelegram) calls() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.msgCalls, f.photoCalls
}

func (f *notifierFakeTelegram) setMessageResults(results ...error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgResults = results
}

func (f *notifierFakeTelegram) setPhotoResults(results ...error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.photoResult = results
}

// fakeNotifierClock — детерминированные часы и паузы без реального сна.
type fakeNotifierClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func newFakeNotifierClock(start time.Time) *fakeNotifierClock {
	return &fakeNotifierClock{now: start}
}

func (c *fakeNotifierClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeNotifierClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

func (c *fakeNotifierClock) sleepsCopy() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]time.Duration, len(c.sleeps))
	copy(out, c.sleeps)
	return out
}

func newNotifierTestEnv(t *testing.T, cfg config.Config, opts ...BotOption) (*Bot, *store.Store, *notifierFakeTelegram) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "notifier-test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := rules.NewService(st, nil, testLimits(), nil)
	tg := &notifierFakeTelegram{}
	bot := NewBot(cfg, st, svc, tg, opts...)
	return bot, st, tg
}

func notifierAd(id int64, title string) kufar.Ad {
	return kufar.Ad{
		ID:           id,
		Subject:      title,
		Body:         "Описание лота " + title,
		PriceKopecks: 25000,
		City:         "Минск",
		ListTime:     time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC),
		URL:          "https://www.kufar.by/item/" + strings.TrimSpace(title),
		Images:       []string{"https://img.kufar.by/" + strings.TrimSpace(title) + ".jpg"},
	}
}

func TestNotifyCardEscapesHTMLAndFitsCaption(t *testing.T) {
	clock := newFakeNotifierClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	owner := int64(100)
	cfg := config.Config{AdminIDs: map[int64]bool{900: true}}
	bot, st, tg := newNotifierTestEnv(t, cfg,
		WithBotClock(clock.Now),
		WithBotSleep(clock.Sleep),
	)
	if _, err := st.EnsureUser(owner, "owner", clock.Now()); err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}

	rule := model.Rule{ID: 42, OwnerID: owner, Name: "Игровые ноутбуки <script>"}
	ad := kufar.Ad{
		ID:           1,
		Subject:      "<script>&",
		Body:         strings.Repeat("ж", 600),
		PriceKopecks: 25000,
		City:         "Минск & <b>",
		ListTime:     time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC),
		URL:          "https://www.kufar.by/item/1?x=1&y=2",
		Images:       []string{"https://img.kufar.by/1.jpg"},
	}

	if err := bot.NotifyNewAds(context.Background(), owner, rule, []kufar.Ad{ad}); err != nil {
		t.Fatalf("NotifyNewAds: %v", err)
	}

	photos := tg.photoList()
	if len(photos) != 1 {
		t.Fatalf("SendPhoto вызван %d раз, ожидался 1", len(photos))
	}
	if msgs := tg.messageList(); len(msgs) != 0 {
		t.Fatalf("SendMessage вызван %d раз, ожидалось 0", len(msgs))
	}
	p := photos[0]
	if p.chatID != owner {
		t.Fatalf("chatID=%d, ожидался %d", p.chatID, owner)
	}
	if p.photoURL != ad.Images[0] {
		t.Fatalf("photoURL=%q, ожидался %q", p.photoURL, ad.Images[0])
	}
	if !strings.Contains(p.caption, "&lt;script&gt;&amp;") {
		t.Fatalf("caption не экранирует HTML: %q", p.caption)
	}
	if strings.Contains(p.caption, "<script>") {
		t.Fatalf("caption содержит сырой HTML: %q", p.caption)
	}
	if !strings.Contains(p.caption, "250 BYN") {
		t.Fatalf("caption без цены 250 BYN: %q", p.caption)
	}
	if !strings.Contains(p.caption, "Минск &amp; &lt;b&gt;") {
		t.Fatalf("caption без экранированной локации: %q", p.caption)
	}
	if !strings.Contains(p.caption, "23.12.2026 13:00") {
		t.Fatalf("caption без времени Europe/Minsk: %q", p.caption)
	}
	if n := utf8.RuneCountInString(p.caption); n > 1024 {
		t.Fatalf("длина caption %d > 1024", n)
	}
	if strings.Contains(p.caption, strings.Repeat("ж", 301)) {
		t.Fatalf("описание не обрезано до ~300 символов")
	}
	if p.markup == nil || len(p.markup.InlineKeyboard) == 0 || len(p.markup.InlineKeyboard[0]) == 0 {
		t.Fatalf("нет inline-кнопки «Открыть на Kufar»")
	}
	btn := p.markup.InlineKeyboard[0][0]
	if btn.URL == nil || *btn.URL != ad.URL {
		t.Fatalf("кнопка URL=%v, ожидался %q", btn.URL, ad.URL)
	}
}

func TestNotifyNewAdsUsesConfiguredCardLimit(t *testing.T) {
	clock := newFakeNotifierClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	owner := int64(100)
	cfg := config.Config{Limits: config.Limits{MaxNewNotificationsPerRuleCycle: 2}}
	bot, st, tg := newNotifierTestEnv(t, cfg,
		WithBotClock(clock.Now),
		WithBotSleep(clock.Sleep),
	)
	if _, err := st.EnsureUser(owner, "owner", clock.Now()); err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	rule := model.Rule{ID: 42, OwnerID: owner, Name: "Правило"}
	ads := make([]kufar.Ad, 0, 4)
	for i := int64(1); i <= 4; i++ {
		ads = append(ads, notifierAd(i, "Лот "+string(rune('0'+i))))
	}
	if err := bot.NotifyNewAds(context.Background(), owner, rule, ads); err != nil {
		t.Fatalf("NotifyNewAds: %v", err)
	}
	if photos := tg.photoList(); len(photos) != 2 {
		t.Fatalf("SendPhoto вызван %d раз, ожидалось 2 по лимиту карточек", len(photos))
	}
	msgs := tg.messageList()
	if len(msgs) != 1 {
		t.Fatalf("SendMessage вызван %d раз, ожидался 1 дайджест", len(msgs))
	}
	if !strings.Contains(msgs[0].text, "Ещё 2") || !strings.Contains(msgs[0].text, "/show 42") {
		t.Fatalf("дайджест не соответствует лимиту 2: %q", msgs[0].text)
	}
	if !strings.Contains(msgs[0].text, "Лот 3") || !strings.Contains(msgs[0].text, "Лот 4") {
		t.Fatalf("дайджест не содержит лоты сверх лимита: %q", msgs[0].text)
	}
}

func TestNotifyDigestMoreThanFiveAds(t *testing.T) {
	t.Run("five_cards_and_digest", func(t *testing.T) {
		clock := newFakeNotifierClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
		owner := int64(100)
		bot, st, tg := newNotifierTestEnv(t, config.Config{},
			WithBotClock(clock.Now),
			WithBotSleep(clock.Sleep),
		)
		if _, err := st.EnsureUser(owner, "owner", clock.Now()); err != nil {
			t.Fatalf("EnsureUser: %v", err)
		}
		rule := model.Rule{ID: 42, OwnerID: owner, Name: "Правило <b>"}
		ads := make([]kufar.Ad, 0, 7)
		for i := int64(1); i <= 7; i++ {
			ads = append(ads, notifierAd(i, "Лот <"+string(rune('0'+i))+">"))
		}

		if err := bot.NotifyNewAds(context.Background(), owner, rule, ads); err != nil {
			t.Fatalf("NotifyNewAds: %v", err)
		}
		photos := tg.photoList()
		msgs := tg.messageList()
		if len(photos) != 5 {
			t.Fatalf("SendPhoto вызван %d раз, ожидалось 5", len(photos))
		}
		if len(msgs) != 1 {
			t.Fatalf("SendMessage вызван %d раз, ожидался 1 дайджест", len(msgs))
		}
		digest := msgs[0]
		if digest.chatID != owner {
			t.Fatalf("chatID дайджеста=%d, ожидался %d", digest.chatID, owner)
		}
		if !strings.Contains(digest.text, "Ещё 2") {
			t.Fatalf("дайджест без «Ещё 2»: %q", digest.text)
		}
		if !strings.Contains(digest.text, "/show 42") {
			t.Fatalf("дайджест без «/show 42»: %q", digest.text)
		}
		if !strings.Contains(digest.text, "&lt;b&gt;") {
			t.Fatalf("дайджест не экранирует HTML: %q", digest.text)
		}
		if strings.Contains(digest.text, "<b>") {
			t.Fatalf("дайджест содержит сырой HTML: %q", digest.text)
		}
		if !strings.Contains(digest.text, "Лот &lt;6&gt;") || !strings.Contains(digest.text, "Лот &lt;7&gt;") {
			t.Fatalf("дайджест не перечисляет оставшиеся лоты: %q", digest.text)
		}
		if n := utf8.RuneCountInString(digest.text); n > 4096 {
			t.Fatalf("длина дайджеста %d > 4096", n)
		}
	})

	t.Run("digest_fits_limit_and_actually_ignored", func(t *testing.T) {
		clock := newFakeNotifierClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
		owner := int64(100)
		bot, st, tg := newNotifierTestEnv(t, config.Config{},
			WithBotClock(clock.Now),
			WithBotSleep(clock.Sleep),
		)
		if _, err := st.EnsureUser(owner, "owner", clock.Now()); err != nil {
			t.Fatalf("EnsureUser: %v", err)
		}
		rule := model.Rule{ID: 7, OwnerID: owner, Name: strings.Repeat("Имя", 200)}
		ads := make([]kufar.Ad, 0, 7)
		for i := int64(1); i <= 7; i++ {
			ad := notifierAd(i, strings.Repeat("Заголовок <b>", 80))
			ads = append(ads, ad)
		}
		if err := bot.NotifyNewAds(context.Background(), owner, rule, ads); err != nil {
			t.Fatalf("NotifyNewAds: %v", err)
		}
		msgs := tg.messageList()
		if len(msgs) != 1 {
			t.Fatalf("SendMessage вызван %d раз, ожидался 1", len(msgs))
		}
		if n := utf8.RuneCountInString(msgs[0].text); n > 4096 {
			t.Fatalf("длина дайджеста %d > 4096", n)
		}
		if !strings.Contains(msgs[0].text, "/show 7") {
			t.Fatalf("дайджест без /show 7: %q", msgs[0].text)
		}

		// Чужой ownerID: вызов должен быть проигнорирован без отправок.
		msgBefore, photoBefore := tg.calls()
		if err := bot.NotifyNewAds(context.Background(), owner+1, rule, ads[:1]); err != nil {
			t.Fatalf("NotifyNewAds чужого ownerID: %v", err)
		}
		msgAfter, photoAfter := tg.calls()
		if msgAfter != msgBefore || photoAfter != photoBefore {
			t.Fatalf("NotifyNewAds отправил сообщения при несовпадении ownerID")
		}
	})
}

func TestNotifyPhotoFallbackAndBlocked(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	t.Run("fallback_to_message", func(t *testing.T) {
		clock := newFakeNotifierClock(base)
		owner := int64(100)
		bot, st, tg := newNotifierTestEnv(t, config.Config{},
			WithBotClock(clock.Now),
			WithBotSleep(clock.Sleep),
		)
		if _, err := st.EnsureUser(owner, "owner", clock.Now()); err != nil {
			t.Fatalf("EnsureUser: %v", err)
		}
		tg.setPhotoResults(errors.New("telegram: не удалось отправить фото"))
		rule := model.Rule{ID: 5, OwnerID: owner, Name: "Правило"}
		ad := notifierAd(1, "Ноутбук")

		if err := bot.NotifyNewAds(context.Background(), owner, rule, []kufar.Ad{ad}); err != nil {
			t.Fatalf("NotifyNewAds: %v", err)
		}
		photos := tg.photoList()
		msgs := tg.messageList()
		if len(photos) != 1 || len(msgs) != 1 {
			t.Fatalf("ожидалось 1 фото и 1 fallback-сообщение, получено фото=%d сообщений=%d", len(photos), len(msgs))
		}
		msg := msgs[0]
		if msg.chatID != owner {
			t.Fatalf("chatID fallback=%d, ожидался %d", msg.chatID, owner)
		}
		if !strings.Contains(msg.text, "Ноутбук") || !strings.Contains(msg.text, "250 BYN") {
			t.Fatalf("fallback без информации о лоте: %q", msg.text)
		}
		if msg.markup == nil || len(msg.markup.InlineKeyboard) == 0 || len(msg.markup.InlineKeyboard[0]) == 0 ||
			msg.markup.InlineKeyboard[0][0].URL == nil || *msg.markup.InlineKeyboard[0][0].URL != ad.URL {
			t.Fatalf("fallback без кнопки на лот")
		}
	})

	t.Run("blocked_pauses_and_stops", func(t *testing.T) {
		clock := newFakeNotifierClock(base)
		owner := int64(100)
		bot, st, tg := newNotifierTestEnv(t, config.Config{},
			WithBotClock(clock.Now),
			WithBotSleep(clock.Sleep),
		)
		if _, err := st.EnsureUser(owner, "owner", clock.Now()); err != nil {
			t.Fatalf("EnsureUser: %v", err)
		}
		tg.setPhotoResults(ErrBotBlocked)
		rule := model.Rule{ID: 5, OwnerID: owner, Name: "Правило"}
		ads := []kufar.Ad{notifierAd(1, "Первый"), notifierAd(2, "Второй"), notifierAd(3, "Третий")}

		err := bot.NotifyNewAds(context.Background(), owner, rule, ads)
		if !errors.Is(err, ErrBotBlocked) {
			t.Fatalf("NotifyNewAds: ошибка=%v, ожидалось ErrBotBlocked", err)
		}
		var partial *rules.PartialNotifyError
		if !errors.As(err, &partial) || len(partial.Delivered) != 0 {
			t.Fatalf("ожидался PartialNotifyError без доставленных лотов, получено %#v", err)
		}
		gotMsgs, gotPhotos := tg.calls()
		if gotPhotos != 1 {
			t.Fatalf("SendPhoto вызван %d раз, ожидался 1 (остальные не отправляются)", gotPhotos)
		}
		if gotMsgs != 0 {
			t.Fatalf("SendMessage вызван %d раз, ожидалось 0 после ErrBotBlocked", gotMsgs)
		}
		u, ok, err := st.GetUser(owner)
		if err != nil || !ok {
			t.Fatalf("GetUser: ok=%v err=%v", ok, err)
		}
		if u.NotificationsPausedAt == nil {
			t.Fatal("notifications_paused не установлен после ErrBotBlocked")
		}
		if !u.NotificationsPausedAt.Equal(base) {
			t.Fatalf("notifications_paused_at=%v, ожидалось %v", u.NotificationsPausedAt, base)
		}
	})
}

func TestNotifyAdminsAndRateLimit(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	t.Run("admins_and_owner_problem", func(t *testing.T) {
		clock := newFakeNotifierClock(base)
		cfg := config.Config{AdminIDs: map[int64]bool{101: true, 102: true}}
		bot, _, tg := newNotifierTestEnv(t, cfg,
			WithBotClock(clock.Now),
			WithBotSleep(clock.Sleep),
		)

		if err := bot.NotifyAdmins(context.Background(), "Kufar: сбой"); err != nil {
			t.Fatalf("NotifyAdmins: %v", err)
		}
		msgs := tg.messageList()
		if len(msgs) != 2 {
			t.Fatalf("NotifyAdmins отправил %d сообщений, ожидалось 2", len(msgs))
		}
		recipients := map[int64]string{}
		for _, m := range msgs {
			recipients[m.chatID] = m.text
		}
		for _, id := range []int64{101, 102} {
			if text, ok := recipients[id]; !ok || text != "Kufar: сбой" {
				t.Fatalf("админ %d не получил уведомление: %q (ok=%v)", id, text, ok)
			}
		}

		if err := bot.NotifyOwnerProblem(context.Background(), 555, "Kufar: проблема"); err != nil {
			t.Fatalf("NotifyOwnerProblem: %v", err)
		}
		msgs = tg.messageList()
		last := msgs[len(msgs)-1]
		if last.chatID != 555 || last.text != "Kufar: проблема" {
			t.Fatalf("NotifyOwnerProblem отправил %+v", last)
		}
	})

	t.Run("rate_limit_retry", func(t *testing.T) {
		clock := newFakeNotifierClock(base)
		bot, _, tg := newNotifierTestEnv(t, config.Config{},
			WithBotClock(clock.Now),
			WithBotSleep(clock.Sleep),
		)
		tg.setMessageResults(&RateLimitError{RetryAfter: 2 * time.Second}, nil)

		if err := bot.NotifyOwnerProblem(context.Background(), 555, "повтор"); err != nil {
			t.Fatalf("NotifyOwnerProblem: %v", err)
		}
		gotMsgs, _ := tg.calls()
		if gotMsgs != 2 {
			t.Fatalf("SendMessage вызван %d раз, ожидалось 2 (429 + повтор)", gotMsgs)
		}
		sleeps := clock.sleepsCopy()
		if len(sleeps) != 1 || sleeps[0] < 2*time.Second {
			t.Fatalf("паузы=%v, ожидалась одна пауза RetryAfter ≥ 2s", sleeps)
		}
		msgs := tg.messageList()
		last := msgs[len(msgs)-1]
		if last.chatID != 555 || last.text != "повтор" {
			t.Fatalf("после повтора отправлено %+v", last)
		}
	})
}
