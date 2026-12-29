package telegram

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/rules"
)

func TestDigestDelivery(t *testing.T) {
	b, _, tg := newNotifierTestEnv(t, config.Config{}, WithBotSleep(func(context.Context, time.Duration) error { return nil }))
	ads := make([]kufar.Ad, 50)
	for i := range ads {
		ads[i] = kufar.Ad{ID: int64(i + 1), Subject: strings.Repeat("x", 100), URL: fmt.Sprintf("https://www.kufar.by/item/%d", i+1)}
	}
	if err := b.NotifyNewAds(context.Background(), 1, model.Rule{ID: 1, OwnerID: 1}, ads); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, m := range tg.messageList() {
		count += strings.Count(m.text, "<a href=")
		if m.markup != nil && m.markup.InlineKeyboard[0][0].URL != nil {
			count++
		}
	}
	if count != len(ads) {
		t.Errorf("links %d, ads %d", count, len(ads))
	}
}

func TestHistoryOwnershipAndCursor(t *testing.T) {
	env := newRuleTestEnv(t, nil)
	mustUser(t, env.store, 10, "alice", *env.clock)
	r := mustCreateRule(t, env, 10, model.Rule{Name: "X", Queries: []string{"test"}, Enabled: true})
	add := func(id int64) {
		entry := model.SeenAd{AdID: id, ListedAt: *env.clock, Delivery: &model.Delivery{Title: fmt.Sprintf("<lot-%d>", id), URL: "https://kufar.by/item/1", PriceKopecks: 123}}
		if err := env.store.MarkSeen(r.ID, []model.SeenAd{entry}, *env.clock); err != nil {
			t.Fatal(err)
		}
	}
	for i := int64(1); i <= 11; i++ {
		add(i)
	}
	cmd := fmt.Sprintf("/history %d", r.ID)
	env.send(t, 10, "alice", cmd)
	first := env.tg.sentMessages()[0]
	if !strings.Contains(first.text, "&lt;lot-11&gt;") || strings.Contains(first.text, "lot-1&gt;") || first.markup == nil {
		t.Fatal(first.text)
	}
	more := *first.markup.InlineKeyboard[0][0].CallbackData
	add(12)
	env.callback(t, 10, more, 1)
	second := env.tg.sentMessages()[1]
	if !strings.Contains(second.text, "lot-1&gt;") || strings.Contains(second.text, "lot-2&gt;") || second.markup == nil || len(second.markup.InlineKeyboard) != 1 || *second.markup.InlineKeyboard[0][0].CallbackData != cbHome {
		t.Fatal(second.text)
	}
	env.send(t, 20, "bob", cmd)
	env.callback(t, 20, more, 2)
	for _, m := range env.tg.sentMessages()[2:] {
		if strings.Contains(m.text, "lot-") {
			t.Fatal("чужая история")
		}
	}
	if env.searcher.callCount() != 0 {
		t.Fatal("история вызвала поиск")
	}
}

func TestSecondDigestFailureOnlyConfirmsFirstPage(t *testing.T) {
	clock := newFakeNotifierClock(time.Now())
	bot, _, tg := newNotifierTestEnv(t, config.Config{}, WithBotClock(clock.Now), WithBotSleep(clock.Sleep))
	ads := make([]kufar.Ad, 60)
	for i := range ads {
		ads[i] = notifierAd(int64(i+1), strings.Repeat("x", 100))
	}
	tg.setMessageResults(nil, errors.New("offline"))
	err := bot.NotifyNewAds(context.Background(), 1, model.Rule{ID: 1, OwnerID: 1}, ads)
	var partial *rules.PartialNotifyError
	if !errors.As(err, &partial) {
		t.Fatal(err)
	}
	msgs := tg.messageList()
	if len(msgs) != 2 || len(partial.Delivered) != 5+strings.Count(msgs[0].text, "<a href=") {
		t.Fatal(partial.Delivered)
	}
	for i, id := range partial.Delivered {
		if id != int64(i+1) {
			t.Fatal(id)
		}
	}
}

func TestTelegramSendDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/getUpdates" {
			w.WriteHeader(200)
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer server.Close()
	c := &telegramHTTPClient{poll: http.Client{Timeout: time.Second}, send: http.Client{Timeout: 50 * time.Millisecond}}
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/sendMessage", nil)
	if _, err := c.Do(req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("send: %v", err)
	}
	req, _ = http.NewRequest(http.MethodGet, server.URL+"/getUpdates", nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

func TestQueuedUpdatesKeepInputOrder(t *testing.T) {
	var got string
	env := newTestEnv(t, config.Config{AccessMode: "open"}, WithCommandHandler(func(ctx context.Context, m *tgbotapi.Message, user model.User, cmd, args string) (bool, error) {
		got += args
		return true, nil
	}))
	env.tg.updates = make(chan tgbotapi.Update, 5)
	for _, arg := range []string{"1", "2", "3", "4", "5"} {
		env.tg.updates <- privateMessageUpdate(10, "alice", "/ping "+arg)
	}
	close(env.tg.updates)
	if err := env.bot.Run(context.Background()); err != nil || got != "12345" {
		t.Fatalf("order %s: %v", got, err)
	}
}
