package rules

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

func TestMonitorErrorTextKeepsHTTP500AndRedactsUserQuery(t *testing.T) {
	err := errors.New("kufar: HTTP 500: секретная фраза")
	rules := []model.Rule{{Queries: []string{"500", "секретная фраза"}}}
	got := monitorErrorText(err, rules)
	if !strings.Contains(got, "HTTP 500") {
		t.Fatalf("monitorErrorText испортил HTTP-код: %q", got)
	}
	if strings.Contains(got, "секретная фраза") {
		t.Fatalf("поисковая фраза не скрыта: %q", got)
	}
	if !strings.Contains(got, "[фраза скрыта]") {
		t.Fatalf("нет маркера скрытия фразы: %q", got)
	}
}

func TestMonitorPartialNotificationDeliveredSeenAndRetried(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	rule := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "A",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})

	ad1 := monitorAd(1, "iPhone первый", 20000, base.Add(time.Minute))
	ad2 := monitorAd(2, "iPhone второй", 25000, base.Add(2*time.Minute))
	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: []kufar.Ad{ad1, ad2}}, nil
	}}
	notifier := &monitorFakeNotifier{err: &PartialNotifyError{
		Delivered: []int64{1},
		Err:       errors.New("telegram: частичный сбой"),
	}}
	pub := &monitorFakePublisher{}
	mon := NewMonitor(st, searcher, notifier, pub, monitorTestLimits())

	first := base.Add(10 * time.Minute)
	if err := mon.RunOnce(context.Background(), first); err != nil {
		t.Fatalf("RunOnce #1: %v", err)
	}
	calls := notifier.NewCalls()
	if len(calls) != 1 || len(calls[0].ads) != 2 {
		t.Fatalf("первая попытка: %+v, ожидались оба новых лота", calls)
	}
	seen, err := st.SeenIDs(rule.ID)
	if err != nil {
		t.Fatalf("SeenIDs #1: %v", err)
	}
	if !seen[1] || seen[2] {
		t.Fatalf("seen после частичной доставки = %v, ожидалось {1:true, 2:false}", seen)
	}
	events := pub.NewAds()
	if len(events) != 1 || events[0].ad.ID != 1 {
		t.Fatalf("PublishNewAd = %+v, ожидалось только доставленное объявление 1", events)
	}
	stored, ok, err := st.GetRule(rule.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(stored.LastError, "частичный сбой") {
		t.Fatalf("LastError = %q, ожидалась ошибка частичной доставки", stored.LastError)
	}

	// Второй цикл: доставляется только недоставленный лот 2, дублей нет.
	notifier.SetErr(nil)
	second := first.Add(2 * time.Minute)
	if err := mon.RunOnce(context.Background(), second); err != nil {
		t.Fatalf("RunOnce #2: %v", err)
	}
	calls = notifier.NewCalls()
	if len(calls) != 2 || len(calls[1].ads) != 1 || calls[1].ads[0].ID != 2 {
		t.Fatalf("вторая попытка = %+v, ожидался только лот 2", calls)
	}
	seen, err = st.SeenIDs(rule.ID)
	if err != nil {
		t.Fatalf("SeenIDs #2: %v", err)
	}
	if !seen[1] || !seen[2] {
		t.Fatalf("seen после успеха = %v, ожидались оба лота", seen)
	}
	events = pub.NewAds()
	if len(events) != 2 || events[0].ad.ID != 1 || events[1].ad.ID != 2 {
		t.Fatalf("PublishNewAd всего = %+v, ожидались 1 и 2 без дублей", events)
	}

	// Третий цикл не должен ничего переотправлять.
	third := second.Add(2 * time.Minute)
	if err := mon.RunOnce(context.Background(), third); err != nil {
		t.Fatalf("RunOnce #3: %v", err)
	}
	if got := notifier.NewCalls(); len(got) != 2 {
		t.Fatalf("третий цикл повторно уведомил: %+v", got)
	}
}

func TestMonitorBreakerUsesFailureTime(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	for _, query := range []string{"one", "two", "three", "four", "five"} {
		monitorInsertRule(t, st, model.Rule{
			OwnerID:    1,
			Name:       query,
			Queries:    []string{query},
			BaselineAt: base,
		})
	}
	current := base
	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		current = current.Add(time.Minute)
		return kufar.SearchResponse{}, errors.New("kufar: HTTP 503")
	}}
	notifier := &monitorFakeNotifier{}
	mon := NewMonitor(st, searcher, notifier, nil, monitorTestLimits(),
		WithMonitorClock(func() time.Time { return current }))

	if err := mon.RunOnce(context.Background(), base); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	mon.mu.Lock()
	until := mon.breakerUntil
	mon.mu.Unlock()
	want := current.Add(breakerInitialCooldown)
	if !until.Equal(want) {
		t.Fatalf("breakerUntil = %v, ожидалось время последней ошибки + cooldown %v", until, want)
	}
}
