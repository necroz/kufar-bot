package rules

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/store"
)

func monitorTestLimits() config.Limits {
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

func monitorTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func monitorTestUser(t *testing.T, st *store.Store, id int64, now time.Time) {
	t.Helper()
	if _, err := st.EnsureUser(id, fmt.Sprintf("user%d", id), now); err != nil {
		t.Fatalf("EnsureUser(%d): %v", id, err)
	}
}

func monitorInsertRule(t *testing.T, st *store.Store, r model.Rule) model.Rule {
	t.Helper()
	if r.Name == "" {
		r.Name = "rule"
	}
	if r.IntervalSeconds == 0 {
		r.IntervalSeconds = 120
	}
	r.Enabled = true
	if r.CreatedAt.IsZero() {
		r.CreatedAt = r.BaselineAt
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = r.CreatedAt
	}
	id, err := st.CreateRule(r)
	if err != nil {
		t.Fatalf("CreateRule(%s): %v", r.Name, err)
	}
	r.ID = id
	return r
}

func monitorAd(id int64, subject string, priceKopecks int64, listTime time.Time) kufar.Ad {
	return kufar.Ad{
		ID:           id,
		Subject:      subject,
		PriceKopecks: priceKopecks,
		ListTime:     listTime,
		URL:          fmt.Sprintf("https://kufar.by/item/%d", id),
		Region:       "Гомельская область",
		City:         "Гомель",
	}
}

type monitorFakeSearcher struct {
	mu    sync.Mutex
	calls []kufar.SearchRequest
	fn    func(kufar.SearchRequest) (kufar.SearchResponse, error)
}

func (f *monitorFakeSearcher) Search(ctx context.Context, req kufar.SearchRequest) (kufar.SearchResponse, error) {
	if err := ctx.Err(); err != nil {
		return kufar.SearchResponse{}, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, req)
	f.mu.Unlock()
	if f.fn != nil {
		return f.fn(req)
	}
	return kufar.SearchResponse{}, nil
}

func (f *monitorFakeSearcher) Categories(ctx context.Context) ([]kufar.Category, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, nil
}

func (f *monitorFakeSearcher) Calls() []kufar.SearchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]kufar.SearchRequest(nil), f.calls...)
}

type monitorNotifyCall struct {
	ownerID int64
	rule    model.Rule
	ads     []kufar.Ad
}

type monitorFakeNotifier struct {
	mu       sync.Mutex
	newCalls []monitorNotifyCall
	problems []string
	admins   []string
	err      error
}

func (n *monitorFakeNotifier) NotifyNewAds(ctx context.Context, ownerID int64, rule model.Rule, ads []kufar.Ad) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	copied := append([]kufar.Ad(nil), ads...)
	n.newCalls = append(n.newCalls, monitorNotifyCall{ownerID: ownerID, rule: rule, ads: copied})
	return n.err
}

func (n *monitorFakeNotifier) SetErr(err error) {
	n.mu.Lock()
	n.err = err
	n.mu.Unlock()
}

func (n *monitorFakeNotifier) NotifyOwnerProblem(ctx context.Context, ownerID int64, text string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.problems = append(n.problems, fmt.Sprintf("%d:%s", ownerID, text))
	return nil
}

func (n *monitorFakeNotifier) NotifyAdmins(ctx context.Context, text string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.admins = append(n.admins, text)
	return nil
}

func (n *monitorFakeNotifier) NewCalls() []monitorNotifyCall {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]monitorNotifyCall, len(n.newCalls))
	for i, call := range n.newCalls {
		out[i] = monitorNotifyCall{
			ownerID: call.ownerID,
			rule:    call.rule,
			ads:     append([]kufar.Ad(nil), call.ads...),
		}
	}
	return out
}

type monitorPublishedState struct {
	rule  model.Rule
	state model.RuleState
}

type monitorPublishedAd struct {
	rule model.Rule
	ad   kufar.Ad
}

type monitorFakePublisher struct {
	mu   sync.Mutex
	pub  []monitorPublishedState
	ads  []monitorPublishedAd
	disc []model.Rule
	rem  []model.Rule
}

func (p *monitorFakePublisher) PublishDiscovery(rule model.Rule) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.disc = append(p.disc, rule)
}

func (p *monitorFakePublisher) PublishRuleState(rule model.Rule, state model.RuleState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pub = append(p.pub, monitorPublishedState{rule: rule, state: state})
}

func (p *monitorFakePublisher) PublishNewAd(rule model.Rule, ad kufar.Ad) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ads = append(p.ads, monitorPublishedAd{rule: rule, ad: ad})
}

func (p *monitorFakePublisher) RemoveRule(rule model.Rule) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rem = append(p.rem, rule)
}

func (p *monitorFakePublisher) States() []monitorPublishedState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]monitorPublishedState(nil), p.pub...)
}

func (p *monitorFakePublisher) NewAds() []monitorPublishedAd {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]monitorPublishedAd(nil), p.ads...)
}

func TestMonitorSharesQueryWithoutLeakingRuleFilters(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	monitorTestUser(t, st, 2, base)

	ruleA := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "A",
		Queries:    []string{"xiaomi"},
		IncludeAny: []string{"1010"},
		BaselineAt: base,
	})
	ruleB := monitorInsertRule(t, st, model.Rule{
		OwnerID:    2,
		Name:       "B",
		Queries:    []string{"xiaomi"},
		IncludeAny: []string{"1810"},
		BaselineAt: base,
	})

	ads := []kufar.Ad{
		monitorAd(1, "Xiaomi 1010", 100000, base.Add(time.Minute)),
		monitorAd(2, "Xiaomi 1810", 200000, base.Add(2*time.Minute)),
		monitorAd(3, "Xiaomi 9999", 300000, base.Add(3*time.Minute)),
	}
	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		if req.Cursor != "" {
			t.Fatalf("неожиданный запрос второй страницы: %q", req.Cursor)
		}
		return kufar.SearchResponse{Ads: ads}, nil
	}}
	notifier := &monitorFakeNotifier{}
	pub := &monitorFakePublisher{}
	mon := NewMonitor(st, searcher, notifier, pub, monitorTestLimits(), WithMonitorClock(func() time.Time { return base }))

	if err := mon.RunOnce(context.Background(), base.Add(10*time.Minute)); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if calls := searcher.Calls(); len(calls) != 1 {
		t.Fatalf("Search вызван %d раз, ожидался 1 общий запрос", len(calls))
	}

	calls := notifier.NewCalls()
	if len(calls) != 2 {
		t.Fatalf("NotifyNewAds вызван %d раз, ожидалось 2", len(calls))
	}
	byOwner := make(map[int64]monitorNotifyCall, len(calls))
	for _, call := range calls {
		byOwner[call.ownerID] = call
	}
	callA, ok := byOwner[1]
	if !ok || callA.rule.ID != ruleA.ID {
		t.Fatalf("уведомление владельца 1 отсутствует или указывает на чужое правило: %+v", callA)
	}
	if len(callA.ads) != 1 || callA.ads[0].ID != 1 {
		t.Fatalf("владелец 1 получил %+v, ожидалось только объявление 1", callA.ads)
	}
	callB, ok := byOwner[2]
	if !ok || callB.rule.ID != ruleB.ID {
		t.Fatalf("уведомление владельца 2 отсутствует или указывает на чужое правило: %+v", callB)
	}
	if len(callB.ads) != 1 || callB.ads[0].ID != 2 {
		t.Fatalf("владелец 2 получил %+v, ожидалось только объявление 2", callB.ads)
	}

	states := pub.States()
	if len(states) != 2 {
		t.Fatalf("PublishRuleState вызван %d раз, ожидалось 2", len(states))
	}
	for _, stPub := range states {
		switch stPub.rule.ID {
		case ruleA.ID:
			if stPub.rule.OwnerID != 1 || stPub.state.Count != 1 || len(stPub.state.Latest) != 1 || stPub.state.Latest[0].ID != 1 {
				t.Fatalf("состояние A содержит чужие/лишние данные: %+v", stPub.state)
			}
		case ruleB.ID:
			if stPub.rule.OwnerID != 2 || stPub.state.Count != 1 || len(stPub.state.Latest) != 1 || stPub.state.Latest[0].ID != 2 {
				t.Fatalf("состояние B содержит чужие/лишние данные: %+v", stPub.state)
			}
		default:
			t.Fatalf("неожиданное правило в PublishRuleState: %+v", stPub.rule)
		}
	}

	newEvents := pub.NewAds()
	if len(newEvents) != 2 {
		t.Fatalf("PublishNewAd вызван %d раз, ожидалось 2", len(newEvents))
	}
	for _, ev := range newEvents {
		if ev.rule.ID == ruleA.ID && (ev.rule.OwnerID != 1 || ev.ad.ID != 1) {
			t.Fatalf("событие правила A содержит чужое объявление: %+v", ev)
		}
		if ev.rule.ID == ruleB.ID && (ev.rule.OwnerID != 2 || ev.ad.ID != 2) {
			t.Fatalf("событие правила B содержит чужое объявление: %+v", ev)
		}
	}

	seenA, err := st.SeenIDs(ruleA.ID)
	if err != nil {
		t.Fatalf("SeenIDs A: %v", err)
	}
	if len(seenA) != 1 || !seenA[1] {
		t.Fatalf("seen A = %v, ожидалось только объявление 1", seenA)
	}
	seenB, err := st.SeenIDs(ruleB.ID)
	if err != nil {
		t.Fatalf("SeenIDs B: %v", err)
	}
	if len(seenB) != 1 || !seenB[2] {
		t.Fatalf("seen B = %v, ожидалось только объявление 2", seenB)
	}
}

func TestMonitorSeparatesDifferentServerFilters(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	monitorTestUser(t, st, 2, base)

	max1 := int64(100000)
	max2 := int64(200000)
	monitorInsertRule(t, st, model.Rule{
		OwnerID:         1,
		Name:            "A",
		Queries:         []string{"xiaomi"},
		PriceMaxKopecks: &max1,
		BaselineAt:      base,
	})
	monitorInsertRule(t, st, model.Rule{
		OwnerID:         2,
		Name:            "B",
		Queries:         []string{"xiaomi"},
		PriceMaxKopecks: &max2,
		BaselineAt:      base,
	})

	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		if req.PriceMaxKopecks == nil {
			return kufar.SearchResponse{}, nil
		}
		switch *req.PriceMaxKopecks {
		case 100000:
			return kufar.SearchResponse{Ads: []kufar.Ad{
				monitorAd(1, "дешёвый", 50000, base.Add(time.Minute)),
			}}, nil
		case 200000:
			return kufar.SearchResponse{Ads: []kufar.Ad{
				monitorAd(2, "дорогой", 150000, base.Add(time.Minute)),
			}}, nil
		}
		return kufar.SearchResponse{}, nil
	}}
	notifier := &monitorFakeNotifier{}
	pub := &monitorFakePublisher{}
	mon := NewMonitor(st, searcher, notifier, pub, monitorTestLimits())

	if err := mon.RunOnce(context.Background(), base.Add(10*time.Minute)); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	calls := searcher.Calls()
	if len(calls) != 2 {
		t.Fatalf("Search вызван %d раз, ожидалось 2 из-за разных серверных фильтров", len(calls))
	}
	notifyCalls := notifier.NewCalls()
	if len(notifyCalls) != 2 {
		t.Fatalf("NotifyNewAds вызван %d раз, ожидалось 2", len(notifyCalls))
	}
	byOwner := map[int64]int64{}
	for _, call := range notifyCalls {
		if len(call.ads) != 1 {
			t.Fatalf("уведомление owner=%d содержит %d объявлений, ожидалось 1", call.ownerID, len(call.ads))
		}
		byOwner[call.ownerID] = call.ads[0].ID
	}
	if byOwner[1] != 1 || byOwner[2] != 2 {
		t.Fatalf("уведомления разошлись по серверным фильтрам неверно: %v", byOwner)
	}
}

func TestMonitorBaselineSkipsOldAndNotifiesNewOnce(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	rule := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "A",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})

	ads := []kufar.Ad{
		monitorAd(1, "iPhone старый", 10000, base.Add(-time.Hour)),
		monitorAd(2, "iPhone новый", 20000, base.Add(time.Minute)),
	}
	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: ads}, nil
	}}
	notifier := &monitorFakeNotifier{}
	pub := &monitorFakePublisher{}
	mon := NewMonitor(st, searcher, notifier, pub, monitorTestLimits())
	now := base.Add(10 * time.Minute)

	if err := mon.RunOnce(context.Background(), now); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	calls := notifier.NewCalls()
	if len(calls) != 1 {
		t.Fatalf("NotifyNewAds вызван %d раз, ожидался 1", len(calls))
	}
	if len(calls[0].ads) != 1 || calls[0].ads[0].ID != 2 {
		t.Fatalf("уведомление содержит %+v, ожидалось только новое объявление 2", calls[0].ads)
	}

	seen, err := st.SeenIDs(rule.ID)
	if err != nil {
		t.Fatalf("SeenIDs: %v", err)
	}
	if len(seen) != 2 || !seen[1] || !seen[2] {
		t.Fatalf("seen = %v, ожидались оба объявления (старое и новое)", seen)
	}
	if events := pub.NewAds(); len(events) != 1 || events[0].ad.ID != 2 {
		t.Fatalf("PublishNewAd = %+v, ожидалось только новое объявление 2", events)
	}
	states := pub.States()
	if len(states) != 1 || states[0].state.Count != 2 {
		t.Fatalf("PublishRuleState = %+v, ожидалось одно состояние с count=2", states)
	}
	if states[0].state.LastNewAt == nil || !states[0].state.LastNewAt.Equal(now) {
		t.Fatalf("LastNewAt = %v, ожидалось %v", states[0].state.LastNewAt, now)
	}

	stored, ok, err := st.GetRule(rule.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	if stored.LastPollAt == nil || !stored.LastPollAt.Equal(now) {
		t.Fatalf("LastPollAt = %v, ожидалось %v", stored.LastPollAt, now)
	}
	if stored.LastSuccessAt == nil || !stored.LastSuccessAt.Equal(now) {
		t.Fatalf("LastSuccessAt = %v, ожидалось %v", stored.LastSuccessAt, now)
	}
	if stored.LastNewAt == nil || !stored.LastNewAt.Equal(now) {
		t.Fatalf("LastNewAt = %v, ожидалось %v", stored.LastNewAt, now)
	}
	if stored.LastError != "" || stored.ConsecutiveFailures != 0 {
		t.Fatalf("после успеха LastError=%q failures=%d", stored.LastError, stored.ConsecutiveFailures)
	}

	now2 := now.Add(2 * time.Minute)
	if err := mon.RunOnce(context.Background(), now2); err != nil {
		t.Fatalf("повторный RunOnce: %v", err)
	}
	if calls2 := notifier.NewCalls(); len(calls2) != 1 {
		t.Fatalf("повторный RunOnce повторно уведомил: %+v", calls2)
	}
	if len(pub.States()) != 2 {
		t.Fatalf("PublishRuleState вызван %d раз, ожидалось 2", len(pub.States()))
	}
	stored2, ok, err := st.GetRule(rule.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule после повтора: ok=%v err=%v", ok, err)
	}
	if stored2.LastNewAt == nil || !stored2.LastNewAt.Equal(now) {
		t.Fatalf("LastNewAt после повтора = %v, ожидалось прежнее %v", stored2.LastNewAt, now)
	}
	if stored2.LastPollAt == nil || !stored2.LastPollAt.Equal(now2) {
		t.Fatalf("LastPollAt после повтора = %v, ожидалось %v", stored2.LastPollAt, now2)
	}
}

func TestMonitorPolePositionOldAdIgnored(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	rule := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "A",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})

	ads := []kufar.Ad{
		monitorAd(1, "Pole position старый", 10000, base.Add(-48*time.Hour)),
		monitorAd(2, "Новый лот", 20000, base.Add(time.Minute)),
	}
	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: ads}, nil
	}}
	notifier := &monitorFakeNotifier{}
	mon := NewMonitor(st, searcher, notifier, nil, monitorTestLimits())

	if err := mon.RunOnce(context.Background(), base.Add(10*time.Minute)); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	calls := notifier.NewCalls()
	if len(calls) != 1 {
		t.Fatalf("NotifyNewAds вызван %d раз, ожидался 1", len(calls))
	}
	if len(calls[0].ads) != 1 || calls[0].ads[0].ID != 2 {
		t.Fatalf("старый верхний лот не должен считаться новым: %+v", calls[0].ads)
	}
	seen, err := st.SeenIDs(rule.ID)
	if err != nil {
		t.Fatalf("SeenIDs: %v", err)
	}
	if !seen[1] || !seen[2] {
		t.Fatalf("seen = %v, оба лота должны быть помечены", seen)
	}
}

func TestMonitorPaginatesMaxTwoPages(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	rule := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "A",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})

	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		if req.Query != "iphone" {
			t.Fatalf("неожиданная фраза %q", req.Query)
		}
		switch req.Cursor {
		case "":
			return kufar.SearchResponse{
				Ads:        []kufar.Ad{monitorAd(1, "page 1", 10000, base.Add(time.Minute))},
				NextCursor: "c1",
			}, nil
		case "c1":
			return kufar.SearchResponse{
				Ads:        []kufar.Ad{monitorAd(2, "page 2", 20000, base.Add(2*time.Minute))},
				NextCursor: "c2",
			}, nil
		case "c2":
			return kufar.SearchResponse{
				Ads:        []kufar.Ad{monitorAd(3, "page 3", 30000, base.Add(3*time.Minute))},
				NextCursor: "c3",
			}, nil
		default:
			t.Fatalf("запрошена лишняя страница с курсором %q", req.Cursor)
			return kufar.SearchResponse{}, nil
		}
	}}
	notifier := &monitorFakeNotifier{}
	mon := NewMonitor(st, searcher, notifier, nil, monitorTestLimits())

	if err := mon.RunOnce(context.Background(), base.Add(10*time.Minute)); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	calls := searcher.Calls()
	if len(calls) != 2 {
		t.Fatalf("Search вызван %d раз, ожидалось максимум 2 страницы", len(calls))
	}
	if calls[0].Cursor != "" || calls[1].Cursor != "c1" {
		t.Fatalf("курсоры страниц = %q, %q, ожидались \"\", \"c1\"", calls[0].Cursor, calls[1].Cursor)
	}
	for i, req := range calls {
		if req.Sort != "lst.d" {
			t.Fatalf("страница %d: Sort=%q, ожидалось lst.d", i, req.Sort)
		}
		if req.Size != 50 {
			t.Fatalf("страница %d: Size=%d, ожидалось 50", i, req.Size)
		}
	}
	notifyCalls := notifier.NewCalls()
	if len(notifyCalls) != 1 || len(notifyCalls[0].ads) != 2 {
		t.Fatalf("уведомления = %+v, ожидались объявления первых двух страниц", notifyCalls)
	}
	seen, err := st.SeenIDs(rule.ID)
	if err != nil {
		t.Fatalf("SeenIDs: %v", err)
	}
	if len(seen) != 2 || !seen[1] || !seen[2] || seen[3] {
		t.Fatalf("seen = %v, третья страница не должна обрабатываться", seen)
	}
}

func TestMonitorStateCountsMergedQueriesAndPublishesState(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	rule := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "A",
		Queries:    []string{"iphone", "pixel"},
		BaselineAt: base.Add(-time.Hour),
	})

	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		switch req.Query {
		case "iphone":
			return kufar.SearchResponse{Ads: []kufar.Ad{
				monitorAd(1, "iphone 1", 10000, base.Add(-4*time.Minute)),
				monitorAd(2, "iphone 2", 5000, base.Add(-3*time.Minute)),
				monitorAd(3, "iphone 3", 7000, base.Add(-2*time.Minute)),
				monitorAd(4, "iphone 4", 4000, base.Add(-1*time.Minute)),
			}}, nil
		case "pixel":
			return kufar.SearchResponse{Ads: []kufar.Ad{
				monitorAd(4, "iphone 4 duplicate", 999999, base.Add(-time.Minute)),
				monitorAd(5, "pixel 5", 3000, base.Add(-50*time.Second)),
				monitorAd(6, "pixel 6", 2000, base.Add(-40*time.Second)),
				monitorAd(7, "pixel 7", 1500, base.Add(-30*time.Second)),
			}}, nil
		}
		t.Fatalf("неожиданная фраза %q", req.Query)
		return kufar.SearchResponse{}, nil
	}}
	notifier := &monitorFakeNotifier{}
	pub := &monitorFakePublisher{}
	mon := NewMonitor(st, searcher, notifier, pub, monitorTestLimits())

	if err := mon.RunOnce(context.Background(), base); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if calls := searcher.Calls(); len(calls) != 2 {
		t.Fatalf("Search вызван %d раз, ожидалось 2 запроса по фразам", len(calls))
	}
	notifyCalls := notifier.NewCalls()
	if len(notifyCalls) != 1 {
		t.Fatalf("NotifyNewAds вызван %d раз, ожидался 1 на правило", len(notifyCalls))
	}
	if len(notifyCalls[0].ads) != 7 {
		t.Fatalf("уведомлено %d объявлений, ожидалось 7 уникальных", len(notifyCalls[0].ads))
	}

	states := pub.States()
	if len(states) != 1 {
		t.Fatalf("PublishRuleState вызван %d раз, ожидался 1", len(states))
	}
	state := states[0].state
	if state.Count != 7 {
		t.Fatalf("Count = %d, ожидалось 7 уникальных", state.Count)
	}
	if state.MinPrice == nil || *state.MinPrice != 15.0 {
		t.Fatalf("MinPrice = %v, ожидалось 15.0 BYN", state.MinPrice)
	}
	if len(state.Latest) != 5 {
		t.Fatalf("len(Latest) = %d, ожидалось 5", len(state.Latest))
	}
	wantLatest := []int64{7, 6, 5, 4, 3}
	for i, want := range wantLatest {
		if state.Latest[i].ID != want {
			t.Fatalf("Latest[%d].ID = %d, ожидалось %d (порядок от новых к старым)", i, state.Latest[i].ID, want)
		}
	}
	first := state.Latest[0]
	if first.Title != "pixel 7" || first.Price != 15.0 || first.URL == "" || first.Location != "Гомель" || !first.ListedAt.Equal(base.Add(-30*time.Second)) {
		t.Fatalf("Latest[0] заполнен неверно: %+v", first)
	}
	if state.LastPollAt == nil || !state.LastPollAt.Equal(base) {
		t.Fatalf("LastPollAt = %v, ожидалось %v", state.LastPollAt, base)
	}
	if !state.Enabled {
		t.Fatal("Enabled должен быть true")
	}
	if state.LastNewAt == nil || !state.LastNewAt.Equal(base) {
		t.Fatalf("LastNewAt = %v, ожидалось %v", state.LastNewAt, base)
	}
	if events := pub.NewAds(); len(events) != 7 {
		t.Fatalf("PublishNewAd вызван %d раз, ожидалось 7", len(events))
	}
	seen, err := st.SeenIDs(rule.ID)
	if err != nil {
		t.Fatalf("SeenIDs: %v", err)
	}
	if len(seen) != 7 {
		t.Fatalf("seen = %d записей, ожидалось 7", len(seen))
	}
}

func TestMonitorSkipsBlockedOrPausedUsers(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	monitorTestUser(t, st, 2, base)
	monitorTestUser(t, st, 3, base)

	blockedRule := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "blocked",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})
	pausedRule := monitorInsertRule(t, st, model.Rule{
		OwnerID:    2,
		Name:       "paused",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})
	activeRule := monitorInsertRule(t, st, model.Rule{
		OwnerID:    3,
		Name:       "active",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})
	if err := st.BlockUser(1, true, base); err != nil {
		t.Fatalf("BlockUser: %v", err)
	}
	if err := st.SetNotificationsPaused(2, true, base); err != nil {
		t.Fatalf("SetNotificationsPaused: %v", err)
	}

	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: []kufar.Ad{
			monitorAd(1, "iphone", 10000, base.Add(time.Minute)),
		}}, nil
	}}
	notifier := &monitorFakeNotifier{}
	pub := &monitorFakePublisher{}
	mon := NewMonitor(st, searcher, notifier, pub, monitorTestLimits())

	if err := mon.RunOnce(context.Background(), base.Add(10*time.Minute)); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if calls := searcher.Calls(); len(calls) != 1 {
		t.Fatalf("Search вызван %d раз, ожидался 1 запрос только для активного правила", len(calls))
	}
	notifyCalls := notifier.NewCalls()
	if len(notifyCalls) != 1 || notifyCalls[0].ownerID != 3 || notifyCalls[0].rule.ID != activeRule.ID {
		t.Fatalf("уведомления = %+v, ожидался только активный владелец 3", notifyCalls)
	}
	states := pub.States()
	if len(states) != 1 || states[0].rule.ID != activeRule.ID {
		t.Fatalf("состояния = %+v, ожидалось только активное правило", states)
	}
	for _, tc := range []struct {
		name string
		id   int64
	}{
		{"blocked", blockedRule.ID},
		{"paused", pausedRule.ID},
	} {
		stored, ok, err := st.GetRule(tc.id)
		if err != nil || !ok {
			t.Fatalf("GetRule(%s): ok=%v err=%v", tc.name, ok, err)
		}
		if stored.LastPollAt != nil || stored.LastSuccessAt != nil {
			t.Fatalf("правило %s не должно опрашиваться: %+v", tc.name, stored)
		}
	}
}

func TestMonitorRestartNoDuplicate(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "monitor.db")
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	st1, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open #1: %v", err)
	}
	monitorTestUser(t, st1, 1, base)
	rule := monitorInsertRule(t, st1, model.Rule{
		OwnerID:    1,
		Name:       "A",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})
	ad := monitorAd(1, "iPhone новый", 20000, base.Add(time.Minute))
	searcher1 := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: []kufar.Ad{ad}}, nil
	}}
	notifier1 := &monitorFakeNotifier{}
	mon1 := NewMonitor(st1, searcher1, notifier1, nil, monitorTestLimits())
	if err := mon1.RunOnce(context.Background(), base); err != nil {
		t.Fatalf("RunOnce #1: %v", err)
	}
	if calls := notifier1.NewCalls(); len(calls) != 1 || len(calls[0].ads) != 1 || calls[0].ads[0].ID != 1 {
		t.Fatalf("первый запуск уведомил неверно: %+v", calls)
	}
	if err := st1.Close(); err != nil {
		t.Fatalf("Close #1: %v", err)
	}

	st2, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open #2: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	searcher2 := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: []kufar.Ad{ad}}, nil
	}}
	notifier2 := &monitorFakeNotifier{}
	mon2 := NewMonitor(st2, searcher2, notifier2, nil, monitorTestLimits())
	now2 := base.Add(2 * time.Minute)
	if err := mon2.RunOnce(context.Background(), now2); err != nil {
		t.Fatalf("RunOnce #2: %v", err)
	}
	if calls := searcher2.Calls(); len(calls) != 1 {
		t.Fatalf("после перезапуска Search вызван %d раз, ожидался 1 (правило снова due)", len(calls))
	}
	if calls := notifier2.NewCalls(); len(calls) != 0 {
		t.Fatalf("после перезапуска повторное уведомление: %+v", calls)
	}
	stored, ok, err := st2.GetRule(rule.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	if stored.LastNewAt == nil || !stored.LastNewAt.Equal(base) {
		t.Fatalf("LastNewAt после перезапуска = %v, ожидалось исходное %v", stored.LastNewAt, base)
	}
}

func TestMonitorPrunesSeenOncePerDay(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	rule := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "A",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})

	oldTime := base.Add(-100 * 24 * time.Hour)
	freshTime := base.Add(-10 * 24 * time.Hour)
	if err := st.MarkSeen(rule.ID, []model.SeenAd{{AdID: 1, ListedAt: oldTime}}, oldTime); err != nil {
		t.Fatalf("MarkSeen old: %v", err)
	}
	if err := st.MarkSeen(rule.ID, []model.SeenAd{{AdID: 2, ListedAt: freshTime}}, freshTime); err != nil {
		t.Fatalf("MarkSeen fresh: %v", err)
	}

	searcher := &monitorFakeSearcher{}
	mon := NewMonitor(st, searcher, &monitorFakeNotifier{}, nil, monitorTestLimits())
	if err := mon.RunOnce(context.Background(), base); err != nil {
		t.Fatalf("RunOnce #1: %v", err)
	}
	seen, err := st.SeenIDs(rule.ID)
	if err != nil {
		t.Fatalf("SeenIDs: %v", err)
	}
	if seen[1] {
		t.Fatal("старая запись seen (100 дней) должна быть удалена")
	}
	if !seen[2] {
		t.Fatal("свежая запись seen (10 дней) должна остаться")
	}

	if err := st.MarkSeen(rule.ID, []model.SeenAd{{AdID: 3, ListedAt: oldTime}}, oldTime); err != nil {
		t.Fatalf("MarkSeen old #2: %v", err)
	}
	if err := mon.RunOnce(context.Background(), base.Add(time.Hour)); err != nil {
		t.Fatalf("RunOnce #2: %v", err)
	}
	seen, err = st.SeenIDs(rule.ID)
	if err != nil {
		t.Fatalf("SeenIDs #2: %v", err)
	}
	if !seen[3] {
		t.Fatal("повторный RunOnce в тот же день не должен вызывать PruneSeen")
	}

	if err := mon.RunOnce(context.Background(), base.Add(24*time.Hour)); err != nil {
		t.Fatalf("RunOnce #3: %v", err)
	}
	seen, err = st.SeenIDs(rule.ID)
	if err != nil {
		t.Fatalf("SeenIDs #3: %v", err)
	}
	if seen[3] {
		t.Fatal("через сутки PruneSeen должен удалить старую запись")
	}
	if !seen[2] {
		t.Fatal("свежая запись не должна удаляться")
	}
}

func TestMonitorNotificationErrorDoesNotAbortCycle(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	monitorTestUser(t, st, 2, base)
	ruleA := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "A",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})
	ruleB := monitorInsertRule(t, st, model.Rule{
		OwnerID:    2,
		Name:       "B",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})

	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: []kufar.Ad{
			monitorAd(1, "iPhone новый", 20000, base.Add(time.Minute)),
		}}, nil
	}}
	notifier := &monitorFakeNotifier{err: errors.New("telegram: временная ошибка")}
	pub := &monitorFakePublisher{}
	mon := NewMonitor(st, searcher, notifier, pub, monitorTestLimits())
	now := base.Add(10 * time.Minute)

	if err := mon.RunOnce(context.Background(), now); err != nil {
		t.Fatalf("ошибка уведомления не должна ронять цикл: %v", err)
	}
	if calls := notifier.NewCalls(); len(calls) != 2 {
		t.Fatalf("NotifyNewAds вызван %d раз, ожидалось 2 (для обоих правил)", len(calls))
	}
	if states := pub.States(); len(states) != 2 {
		t.Fatalf("PublishRuleState вызван %d раз, ожидалось 2", len(states))
	}
	if events := pub.NewAds(); len(events) != 0 {
		t.Fatalf("PublishNewAd вызван %d раз, ожидалось 0: недоставленные лоты не публикуются", len(events))
	}
	for _, r := range []model.Rule{ruleA, ruleB} {
		seen, err := st.SeenIDs(r.ID)
		if err != nil {
			t.Fatalf("SeenIDs: %v", err)
		}
		if len(seen) != 0 {
			t.Fatalf("seen правила %d = %v, новые лоты не должны помечаться при ошибке уведомления", r.ID, seen)
		}
		stored, ok, err := st.GetRule(r.ID)
		if err != nil || !ok {
			t.Fatalf("GetRule: ok=%v err=%v", ok, err)
		}
		if stored.LastPollAt == nil || !stored.LastPollAt.Equal(now) {
			t.Fatalf("LastPollAt правила %d = %v, ожидалось %v", r.ID, stored.LastPollAt, now)
		}
		if !strings.Contains(stored.LastError, "временная ошибка") {
			t.Fatalf("LastError правила %d = %q, ожидалась ошибка уведомления", r.ID, stored.LastError)
		}
		if stored.ConsecutiveFailures != 0 {
			t.Fatalf("ConsecutiveFailures правила %d = %d, ошибка уведомления не должна менять backoff", r.ID, stored.ConsecutiveFailures)
		}
	}
}

func TestMonitorNotificationFailureRetriesNewAdsThenMarksSeen(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	rule := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "A",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})

	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: []kufar.Ad{
			monitorAd(1, "iPhone новый", 20000, base.Add(time.Minute)),
		}}, nil
	}}
	notifier := &monitorFakeNotifier{err: errors.New("telegram: сбой доставки")}
	mon := NewMonitor(st, searcher, notifier, nil, monitorTestLimits())

	first := base.Add(10 * time.Minute)
	if err := mon.RunOnce(context.Background(), first); err != nil {
		t.Fatalf("RunOnce #1: %v", err)
	}
	calls := notifier.NewCalls()
	if len(calls) != 1 || len(calls[0].ads) != 1 || calls[0].ads[0].ID != 1 {
		t.Fatalf("первая попытка уведомления = %+v, ожидался лот 1", calls)
	}
	seen, err := st.SeenIDs(rule.ID)
	if err != nil {
		t.Fatalf("SeenIDs после сбоя: %v", err)
	}
	if seen[1] {
		t.Fatal("лот не должен помечаться seen после ошибки уведомления")
	}
	stored, ok, err := st.GetRule(rule.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule после сбоя: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(stored.LastError, "сбой доставки") {
		t.Fatalf("LastError = %q, ожидалась видимая ошибка доставки", stored.LastError)
	}

	// Следующий цикл после интервала: тот же лот снова новый и доставляется.
	notifier.SetErr(nil)
	second := first.Add(2 * time.Minute)
	if err := mon.RunOnce(context.Background(), second); err != nil {
		t.Fatalf("RunOnce #2: %v", err)
	}
	calls = notifier.NewCalls()
	if len(calls) != 2 || len(calls[1].ads) != 1 || calls[1].ads[0].ID != 1 {
		t.Fatalf("повторная доставка = %+v, ожидался тот же лот 1", calls)
	}
	seen, err = st.SeenIDs(rule.ID)
	if err != nil {
		t.Fatalf("SeenIDs после успеха: %v", err)
	}
	if !seen[1] {
		t.Fatal("лот должен быть помечен seen после успешного уведомления")
	}
	stored, ok, err = st.GetRule(rule.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule после успеха: ok=%v err=%v", ok, err)
	}
	if stored.LastError != "" {
		t.Fatalf("LastError после успешной доставки = %q, ожидалась пустая строка", stored.LastError)
	}

	// Третий цикл: дублей нет, seen остаётся.
	third := second.Add(2 * time.Minute)
	if err := mon.RunOnce(context.Background(), third); err != nil {
		t.Fatalf("RunOnce #3: %v", err)
	}
	if calls := notifier.NewCalls(); len(calls) != 2 {
		t.Fatalf("третий цикл повторно уведомил: %+v", calls)
	}
	seen, err = st.SeenIDs(rule.ID)
	if err != nil || !seen[1] {
		t.Fatalf("seen после третьего цикла = %v err=%v", seen, err)
	}
}

func TestMonitorSearchFailureRecordsErrorAndContinues(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, base)
	ruleFail := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "fail",
		Queries:    []string{"секретная фраза"},
		BaselineAt: base,
	})
	ruleOK := monitorInsertRule(t, st, model.Rule{
		OwnerID:    1,
		Name:       "ok",
		Queries:    []string{"iphone"},
		BaselineAt: base,
	})

	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		if req.Query == "секретная фраза" {
			return kufar.SearchResponse{}, errors.New("kufar: HTTP 500")
		}
		return kufar.SearchResponse{Ads: []kufar.Ad{
			monitorAd(1, "iPhone новый", 20000, base.Add(time.Minute)),
		}}, nil
	}}
	notifier := &monitorFakeNotifier{}
	pub := &monitorFakePublisher{}
	mon := NewMonitor(st, searcher, notifier, pub, monitorTestLimits())

	if err := mon.RunOnce(context.Background(), base.Add(10*time.Minute)); err != nil {
		t.Fatalf("ошибка группы не должна ронять весь цикл: %v", err)
	}

	failed, ok, err := st.GetRule(ruleFail.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule fail: ok=%v err=%v", ok, err)
	}
	if failed.ConsecutiveFailures != 1 || failed.LastError == "" {
		t.Fatalf("ошибка группы не записана: failures=%d last_error=%q", failed.ConsecutiveFailures, failed.LastError)
	}
	if strings.Contains(failed.LastError, "секретная фраза") {
		t.Fatalf("last_error содержит пользовательскую фразу: %q", failed.LastError)
	}
	okRule, ok, err := st.GetRule(ruleOK.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule ok: ok=%v err=%v", ok, err)
	}
	if okRule.LastPollAt == nil {
		t.Fatal("успешное правило должно быть опрошено после ошибки другой группы")
	}
	if calls := notifier.NewCalls(); len(calls) != 1 || calls[0].rule.ID != ruleOK.ID {
		t.Fatalf("уведомления = %+v, ожидалось только успешное правило", calls)
	}
	snapshot := mon.Snapshot()
	if snapshot == "" {
		t.Fatal("Snapshot не должен быть пустым")
	}
	if strings.Contains(snapshot, "секретная фраза") {
		t.Fatalf("Snapshot содержит пользовательскую фразу: %q", snapshot)
	}
	if !strings.Contains(snapshot, "очередь") {
		t.Fatalf("Snapshot должен содержать размер очереди: %q", snapshot)
	}
}

func (p *monitorFakePublisher) PublishEnabled(rule model.Rule) {}
