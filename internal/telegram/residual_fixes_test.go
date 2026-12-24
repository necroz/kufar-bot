package telegram

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/rules"
)

func TestNotifyNewAdsPartialDelivery(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	clock := newFakeNotifierClock(base)
	owner := int64(100)
	bot, _, tg := newNotifierTestEnv(t, config.Config{},
		WithBotClock(clock.Now),
		WithBotSleep(clock.Sleep),
	)
	rule := model.Rule{ID: 5, OwnerID: owner, Name: "Правило"}
	ads := []kufar.Ad{notifierAd(1, "Первый"), notifierAd(2, "Второй"), notifierAd(3, "Третий")}
	// Первый лот доставлен фото; второй: фото упало, fallback тоже упал.
	tg.setPhotoResults(nil, errors.New("photo failed"))
	tg.setMessageResults(errors.New("fallback failed"))

	err := bot.NotifyNewAds(context.Background(), owner, rule, ads)
	var partial *rules.PartialNotifyError
	if !errors.As(err, &partial) {
		t.Fatalf("ожидался PartialNotifyError, получено %v", err)
	}
	if len(partial.Delivered) != 1 || partial.Delivered[0] != 1 {
		t.Fatalf("Delivered = %v, ожидалось [1]", partial.Delivered)
	}
	gotMsgs, gotPhotos := tg.calls()
	if gotPhotos != 2 || gotMsgs != 1 {
		t.Fatalf("вызовов: фото=%d сообщений=%d, ожидалось 2 и 1 (третий лот не пробуем)", gotPhotos, gotMsgs)
	}
}

func TestNotifyNewAdsPartialDigestFailure(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	clock := newFakeNotifierClock(base)
	owner := int64(100)
	cfg := config.Config{Limits: config.Limits{MaxNewNotificationsPerRuleCycle: 2}}
	bot, _, tg := newNotifierTestEnv(t, cfg,
		WithBotClock(clock.Now),
		WithBotSleep(clock.Sleep),
	)
	rule := model.Rule{ID: 5, OwnerID: owner, Name: "Правило"}
	ads := []kufar.Ad{
		notifierAd(1, "Первый"), notifierAd(2, "Второй"),
		notifierAd(3, "Третий"), notifierAd(4, "Четвёртый"),
	}
	tg.setMessageResults(errors.New("digest failed"))

	err := bot.NotifyNewAds(context.Background(), owner, rule, ads)
	var partial *rules.PartialNotifyError
	if !errors.As(err, &partial) {
		t.Fatalf("ожидался PartialNotifyError, получено %v", err)
	}
	if len(partial.Delivered) != 2 || partial.Delivered[0] != 1 || partial.Delivered[1] != 2 {
		t.Fatalf("Delivered = %v, ожидались карточки [1 2]", partial.Delivered)
	}
	_, gotPhotos := tg.calls()
	if gotPhotos != 2 {
		t.Fatalf("фото отправлено %d, ожидалось 2 карточки", gotPhotos)
	}
}

func TestNotifyNewAdsBlockedMidBatchReturnsDelivered(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	clock := newFakeNotifierClock(base)
	owner := int64(100)
	bot, st, tg := newNotifierTestEnv(t, config.Config{},
		WithBotClock(clock.Now),
		WithBotSleep(clock.Sleep),
	)
	if _, err := st.EnsureUser(owner, "owner", clock.Now()); err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	rule := model.Rule{ID: 5, OwnerID: owner, Name: "Правило"}
	ads := []kufar.Ad{notifierAd(1, "Первый"), notifierAd(2, "Второй"), notifierAd(3, "Третий")}
	tg.setPhotoResults(nil, ErrBotBlocked, nil)

	err := bot.NotifyNewAds(context.Background(), owner, rule, ads)
	if !errors.Is(err, ErrBotBlocked) {
		t.Fatalf("ожидалась ErrBotBlocked, получено %v", err)
	}
	var partial *rules.PartialNotifyError
	if !errors.As(err, &partial) || len(partial.Delivered) != 1 || partial.Delivered[0] != 1 {
		t.Fatalf("Delivered = %#v, ожидалось [1]", err)
	}
	u, ok, err := st.GetUser(owner)
	if err != nil || !ok || u.NotificationsPausedAt == nil {
		t.Fatalf("пауза уведомлений не установлена: %+v ok=%v err=%v", u, ok, err)
	}
	_, gotPhotos := tg.calls()
	if gotPhotos != 2 {
		t.Fatalf("фото отправлено %d, ожидалось 2 (второй лот получил 403, третий не пробуем)", gotPhotos)
	}
}

func TestLimitersEvictIdleBuckets(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	rl := newRateLimiter(func() time.Time { return now })
	if !rl.Allow(1) {
		t.Fatal("Allow(1) должен пройти")
	}
	now = now.Add(rateBucketIdleTTL + time.Minute)
	if !rl.Allow(2) {
		t.Fatal("Allow(2) должен пройти")
	}
	rl.mu.Lock()
	_, hasOld := rl.buckets[1]
	_, hasNew := rl.buckets[2]
	n := len(rl.buckets)
	rl.mu.Unlock()
	if hasOld || !hasNew || n != 1 {
		t.Fatalf("buckets после очистки: n=%d hasOld=%v hasNew=%v", n, hasOld, hasNew)
	}

	clock := newNotifierTestClock(now)
	sl := newSendLimiter(clock.Now, clock.Sleep)
	if err := sl.wait(context.Background(), 1); err != nil {
		t.Fatalf("sendLimiter.wait(1): %v", err)
	}
	clock.advance(rateBucketIdleTTL + time.Minute)
	if err := sl.wait(context.Background(), 2); err != nil {
		t.Fatalf("sendLimiter.wait(2): %v", err)
	}
	sl.mu.Lock()
	_, hasOld = sl.last[1]
	_, hasNew = sl.last[2]
	n = len(sl.last)
	sl.mu.Unlock()
	if hasOld || !hasNew || n != 1 {
		t.Fatalf("sendLimiter.last после очистки: n=%d hasOld=%v hasNew=%v", n, hasOld, hasNew)
	}
}

type notifierTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newNotifierTestClock(start time.Time) *notifierTestClock {
	return &notifierTestClock{now: start}
}

func (c *notifierTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *notifierTestClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return ctx.Err()
}

func (c *notifierTestClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestCallbacksWithoutMessageIgnored(t *testing.T) {
	cfg := config.Config{AdminIDs: map[int64]bool{1: true}, AccessMode: "open"}
	env := newTestEnv(t, cfg)
	u := tgbotapi.Update{UpdateID: 1, CallbackQuery: &tgbotapi.CallbackQuery{
		ID: "cb-nil", From: &tgbotapi.User{ID: 10, UserName: "u"}, Data: cbDeleteMeYes,
	}}
	if err := env.bot.HandleUpdate(context.Background(), u); err != nil {
		t.Fatalf("HandleUpdate: %v", err)
	}
	if len(env.tg.answered()) != 0 || len(env.tg.sentMessages()) != 0 {
		t.Fatalf("callback без Message не должен обрабатываться: answers=%d messages=%d",
			len(env.tg.answered()), len(env.tg.sentMessages()))
	}
}

func TestRunProcessesDifferentUsersConcurrentlyAndSerializesSameUser(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := config.Config{AdminIDs: map[int64]bool{1: true}, AccessMode: "open"}

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	user2Done := make(chan struct{})
	user1Done := make(chan struct{})
	var mu sync.Mutex
	var order []string
	record := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}

	env := newTestEnv(t, cfg,
		WithBotClock(func() time.Time { return now }),
		WithCommandHandler(func(ctx context.Context, m *tgbotapi.Message, user model.User, cmd, args string) (bool, error) {
			switch cmd {
			case "slow":
				record("slow-start-10")
				started <- struct{}{}
				<-release
				record("slow-end-10")
				return true, nil
			case "ping":
				record("ping-" + args)
				if args == "20" {
					close(user2Done)
				} else if args == "10" {
					close(user1Done)
				}
				return true, nil
			}
			return false, nil
		}),
	)

	env.tg.mu.Lock()
	env.tg.updates = make(chan tgbotapi.Update, 10)
	updates := env.tg.updates
	env.tg.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- env.bot.Run(ctx) }()

	updates <- privateMessageUpdate(10, "u1", "/slow")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow-команда не запустилась")
	}
	updates <- privateMessageUpdate(20, "u2", "/ping 20")
	select {
	case <-user2Done:
	case <-time.After(2 * time.Second):
		t.Fatal("команда другого пользователя заблокирована медленным обработчиком")
	}
	updates <- privateMessageUpdate(10, "u1", "/ping 10")
	select {
	case <-user1Done:
		t.Fatal("вторая команда того же пользователя не должна обрабатываться до завершения первой")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-user1Done:
	case <-time.After(2 * time.Second):
		t.Fatal("вторая команда того же пользователя не выполнилась после освобождения")
	}
	cancel()
	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, ожидалось context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run не завершился после отмены")
	}
	mu.Lock()
	got := append([]string(nil), order...)
	mu.Unlock()
	want := []string{"slow-start-10", "ping-20", "slow-end-10", "ping-10"}
	if len(got) != len(want) {
		t.Fatalf("порядок = %v, ожидалось %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("порядок = %v, ожидалось %v", got, want)
		}
	}
}

func TestRawPlaceholdersEscapedInHTMLErrors(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := config.Config{
		AdminIDs:   map[int64]bool{1: true},
		AccessMode: "closed",
		AllowedIDs: map[int64]bool{10: true},
	}
	env := newTestEnv(t, cfg, WithBotClock(func() time.Time { return now }))
	if _, err := env.store.EnsureUser(10, "u", now); err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	// Правило для команды /edit <id>.
	_, err := env.svc.CreateRule(context.Background(), 10, model.Rule{
		Name: "R", Queries: []string{"q"}, IntervalSeconds: 120, Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	commands := []struct {
		user int64
		text string
	}{
		{10, "/show"},
		{10, "/edit"},
		{1, "/admin nope"},
	}
	for _, tc := range commands {
		env.handle(t, privateMessageUpdate(tc.user, "u", tc.text))
	}
	msgs := env.tg.sentMessages()
	if len(msgs) != len(commands) {
		t.Fatalf("ответов %d, ожидалось %d", len(msgs), len(commands))
	}
	for _, m := range msgs {
		if !strings.Contains(m.text, "&lt;") {
			t.Fatalf("сообщение не содержит HTML-экранированной подсказки: %q", m.text)
		}
		for _, raw := range []string{"<id>", "<text>", "<текст>", "<telegram_id>"} {
			if strings.Contains(m.text, raw) {
				t.Fatalf("сырой placeholder %q в сообщении: %q", raw, m.text)
			}
		}
	}
}

func TestParseIntervalInputRejectsOverflow(t *testing.T) {
	if _, err := parseIntervalInput(strings.Repeat("9", 40)+"м", 60); err == nil {
		t.Fatal("огромный интервал в минутах должен отклоняться")
	}
	if _, err := parseIntervalInput(strings.Repeat("9", 40), 60); err == nil {
		t.Fatal("огромный интервал в секундах должен отклоняться")
	}
}

func TestEditClearsStaleDialog(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := config.Config{AdminIDs: map[int64]bool{1: true}, AccessMode: "open"}
	env := newTestEnv(t, cfg, WithBotClock(func() time.Time { return now }))
	if _, err := env.store.EnsureUser(10, "u", now); err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	rule, err := env.svc.CreateRule(context.Background(), 10, model.Rule{
		Name: "R", Queries: []string{"q"}, IntervalSeconds: 120, Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	env.bot.setDialog(10, &dialogState{
		mode: dialogModeAdd, step: stepConfirm, draft: model.Rule{Name: "stale"},
	})
	env.handle(t, privateMessageUpdate(10, "u", "/edit "+strconv.FormatInt(rule.ID, 10)))
	if _, ok := env.bot.snapshotDialog(10); ok {
		t.Fatal("/edit должен сбрасывать старое состояние диалога")
	}
}
