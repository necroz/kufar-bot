package rules

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/store"
)

func serviceTestLimits() config.Limits {
	return config.Limits{
		MaxRulesPerUser:                 3,
		DefaultIntervalSeconds:          120,
		MinIntervalSeconds:              60,
		MaxQueriesPerRule:               3,
		MaxKeywordsPerList:              20,
		MaxKeywordLength:                50,
		MaxQueryLength:                  100,
		MaxNameLength:                   64,
		MaxPagesPerQuery:                3,
		MaxNewNotificationsPerRuleCycle: 5,
		KufarMinRequestInterval:         400 * time.Millisecond,
	}
}

func newServiceTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func mustServiceUser(t *testing.T, st *store.Store, id int64, name string, now time.Time) {
	t.Helper()
	if _, err := st.EnsureUser(id, name, now); err != nil {
		t.Fatalf("EnsureUser(%d): %v", id, err)
	}
}

func serviceValidRule(name string, queries ...string) model.Rule {
	return model.Rule{
		Name:            name,
		Queries:         queries,
		IntervalSeconds: 120,
		Enabled:         true,
	}
}

type fakeSearcher struct {
	mu    sync.Mutex
	calls []kufar.SearchRequest
	pages map[string]map[string]kufar.SearchResponse
	cats  []kufar.Category
	err   error
}

func (f *fakeSearcher) Search(ctx context.Context, req kufar.SearchRequest) (kufar.SearchResponse, error) {
	if err := ctx.Err(); err != nil {
		return kufar.SearchResponse{}, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, req)
	f.mu.Unlock()
	if f.err != nil {
		return kufar.SearchResponse{}, f.err
	}
	if byCursor, ok := f.pages[req.Query]; ok {
		resp, ok := byCursor[req.Cursor]
		if !ok {
			return kufar.SearchResponse{}, fmt.Errorf("неожиданный курсор %q для фразы %q", req.Cursor, req.Query)
		}
		return resp, nil
	}
	return kufar.SearchResponse{}, nil
}

func (f *fakeSearcher) Categories(ctx context.Context) ([]kufar.Category, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.cats, f.err
}

type publishedState struct {
	rule  model.Rule
	state model.RuleState
}

type publishedAd struct {
	rule model.Rule
	ad   kufar.Ad
}

type fakePublisher struct {
	discoveries []model.Rule
	states      []publishedState
	newAds      []publishedAd
	removed     []model.Rule
}

func (p *fakePublisher) PublishDiscovery(rule model.Rule) {
	p.discoveries = append(p.discoveries, rule)
}
func (p *fakePublisher) PublishRuleState(rule model.Rule, state model.RuleState) {
	p.states = append(p.states, publishedState{rule: rule, state: state})
}
func (p *fakePublisher) PublishNewAd(rule model.Rule, ad kufar.Ad) {
	p.newAds = append(p.newAds, publishedAd{rule: rule, ad: ad})
}
func (p *fakePublisher) RemoveRule(rule model.Rule) { p.removed = append(p.removed, rule) }

func TestServiceCreateRuleSetsOwnerAndBaseline(t *testing.T) {
	st := newServiceTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	mustServiceUser(t, st, 42, "alice", now)
	svc := NewService(st, &fakeSearcher{}, serviceTestLimits(), nil, WithServiceClock(func() time.Time { return now }))

	input := serviceValidRule("iphone", "iphone")
	input.OwnerID = 999
	input.BaselineAt = now.Add(-time.Hour)

	created, err := svc.CreateRule(context.Background(), 42, input)
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if created.ID <= 0 {
		t.Fatalf("ожидался положительный ID, получено %d", created.ID)
	}
	if created.OwnerID != 42 {
		t.Fatalf("OwnerID = %d, ожидалось 42", created.OwnerID)
	}
	if !created.BaselineAt.Equal(now) {
		t.Fatalf("BaselineAt = %v, ожидалось %v", created.BaselineAt, now)
	}

	stored, ok, err := st.GetRule(created.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	if stored.OwnerID != 42 {
		t.Fatalf("сохранённый OwnerID = %d, ожидалось 42", stored.OwnerID)
	}
	if !stored.BaselineAt.Equal(now) {
		t.Fatalf("сохранённый BaselineAt = %v, ожидалось %v", stored.BaselineAt, now)
	}
}

func TestServiceCreateRulePublishesDiscovery(t *testing.T) {
	st := newServiceTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	mustServiceUser(t, st, 42, "alice", now)
	pub := &fakePublisher{}
	svc := NewService(st, &fakeSearcher{}, serviceTestLimits(), pub, WithServiceClock(func() time.Time { return now }))

	created, err := svc.CreateRule(context.Background(), 42, serviceValidRule("iphone", "iphone"))
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if len(pub.discoveries) != 1 {
		t.Fatalf("PublishDiscovery вызван %d раз, ожидалось 1", len(pub.discoveries))
	}
	published := pub.discoveries[0]
	if published.ID != created.ID || published.ID <= 0 {
		t.Fatalf("PublishDiscovery получил ID=%d, ожидался %d", published.ID, created.ID)
	}
	if published.OwnerID != 42 || published.Name != "iphone" || !published.BaselineAt.Equal(now) {
		t.Fatalf("PublishDiscovery получил %+v", published)
	}
}

func TestServiceQuotaAndOwnership(t *testing.T) {
	st := newServiceTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	mustServiceUser(t, st, 1, "alice", now)
	mustServiceUser(t, st, 2, "bob", now)
	svc := NewService(st, &fakeSearcher{}, serviceTestLimits(), nil, WithServiceClock(func() time.Time { return now }))
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if _, err := svc.CreateRule(ctx, 1, serviceValidRule(fmt.Sprintf("r%d", i), "iphone")); err != nil {
			t.Fatalf("CreateRule #%d: %v", i, err)
		}
	}
	if _, err := svc.CreateRule(ctx, 1, serviceValidRule("r4", "iphone")); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("четвёртое правило: ошибка = %v, ожидалась ErrQuotaExceeded", err)
	}

	ruleA, err := st.ListRulesByOwner(1)
	if err != nil {
		t.Fatalf("ListRulesByOwner: %v", err)
	}
	ruleForB, err := svc.CreateRule(ctx, 2, serviceValidRule("b1", "iphone"))
	if err != nil {
		t.Fatalf("CreateRule для B: %v", err)
	}
	target := ruleA[0]

	if _, err := svc.GetRule(ctx, 2, target.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetRule чужого правила: ошибка = %v, ожидалась ErrNotFound", err)
	}
	foreignUpdate := target
	foreignUpdate.Name = "взлом"
	foreignUpdate.OwnerID = 2
	if _, err := svc.UpdateRule(ctx, 2, foreignUpdate); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateRule чужого правила: ошибка = %v, ожидалась ErrNotFound", err)
	}
	if err := svc.SetEnabled(ctx, 2, target.ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetEnabled чужого правила: ошибка = %v, ожидалась ErrNotFound", err)
	}
	if err := svc.DeleteRule(ctx, 2, target.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteRule чужого правила: ошибка = %v, ожидалась ErrNotFound", err)
	}
	if _, err := svc.Show(ctx, 2, target.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Show чужого правила: ошибка = %v, ожидалась ErrNotFound", err)
	}
	if _, err := svc.GetRule(ctx, 2, 99999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetRule несуществующего правила: ошибка = %v, ожидалась ErrNotFound", err)
	}

	after, ok, err := st.GetRule(target.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule после чужого доступа: ok=%v err=%v", ok, err)
	}
	if after.Name != target.Name || !after.Enabled || after.OwnerID != 1 {
		t.Fatalf("правило A изменилось от действий B: %+v", after)
	}
	if ruleForB.OwnerID != 2 {
		t.Fatalf("правило B: OwnerID = %d, ожидалось 2", ruleForB.OwnerID)
	}
}

func TestServiceUpdateResetsSeenAndPublishesDiscovery(t *testing.T) {
	st := newServiceTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	updatedAt := now.Add(2 * time.Hour)
	mustServiceUser(t, st, 1, "alice", now)
	svc := NewService(st, &fakeSearcher{}, serviceTestLimits(), nil, WithServiceClock(func() time.Time { return now }))

	created, err := svc.CreateRule(context.Background(), 1, serviceValidRule("old", "iphone"))
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if err := st.MarkSeen(created.ID, []model.SeenAd{{AdID: 10, ListedAt: now}, {AdID: 20, ListedAt: now}}, now); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}

	pub := &fakePublisher{}
	svc = NewService(st, &fakeSearcher{}, serviceTestLimits(), pub, WithServiceClock(func() time.Time { return updatedAt }))

	update := serviceValidRule("new", "iphone 15")
	update.ID = created.ID
	update.OwnerID = 999
	update.IncludeAny = []string{"256gb"}

	updated, err := svc.UpdateRule(context.Background(), 1, update)
	if err != nil {
		t.Fatalf("UpdateRule: %v", err)
	}
	if updated.ID != created.ID || updated.OwnerID != 1 {
		t.Fatalf("после обновления ID=%d OwnerID=%d, ожидались %d и 1", updated.ID, updated.OwnerID, created.ID)
	}
	if updated.Name != "new" || !updated.BaselineAt.Equal(updatedAt) {
		t.Fatalf("после обновления Name=%q BaselineAt=%v, ожидались new и %v", updated.Name, updated.BaselineAt, updatedAt)
	}

	seen, err := st.SeenIDs(created.ID)
	if err != nil {
		t.Fatalf("SeenIDs: %v", err)
	}
	if len(seen) != 0 {
		t.Fatalf("seen после обновления = %v, ожидалось пусто", seen)
	}
	if len(pub.discoveries) != 1 {
		t.Fatalf("PublishDiscovery вызван %d раз, ожидалось 1", len(pub.discoveries))
	}
	if pub.discoveries[0].ID != created.ID || pub.discoveries[0].OwnerID != 1 || pub.discoveries[0].Name != "new" {
		t.Fatalf("PublishDiscovery получил %+v", pub.discoveries[0])
	}
}

func TestServiceShowMergesDedupesFiltersAndSorts(t *testing.T) {
	st := newServiceTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	mustServiceUser(t, st, 1, "alice", now)

	makeAd := func(id int64, price int64, subject, body string) kufar.Ad {
		return kufar.Ad{ID: id, PriceKopecks: price, Subject: subject, Body: body}
	}
	searcher := &fakeSearcher{pages: map[string]map[string]kufar.SearchResponse{
		"iphone": {
			"": {
				Ads: []kufar.Ad{
					makeAd(1, 1000, "iPhone 13", "ok"),
					makeAd(2, 500, "iPhone 11", "ok"),
					makeAd(3, 300, "iPhone broken", "ok"),
					makeAd(4, 700, "Samsung", "ok"),
				},
				NextCursor: "c1",
			},
			"c1": {
				Ads: []kufar.Ad{
					makeAd(2, 500, "iPhone 11", "ok"),
					makeAd(5, 900, "IPHONE 14", "ok"),
					makeAd(6, 200, "iphone se", "ok"),
				},
				NextCursor: "c2",
			},
			"c2": {
				Ads: []kufar.Ad{
					makeAd(7, 600, "iphone xr", "ok"),
					makeAd(8, 400, "iphone 12", "ok"),
					makeAd(12, 1100, "iphone 15", "ok"),
					makeAd(13, 1200, "iphone 16", "ok"),
					makeAd(14, 1300, "iphone 17", "ok"),
					makeAd(15, 140, "iphone mini", "ok"),
				},
				NextCursor: "c3",
			},
		},
		"pixel": {
			"": {
				Ads: []kufar.Ad{
					makeAd(9, 800, "iphone from pixel query", "ok"),
					makeAd(10, 100, "iphone cheap", "ok"),
					makeAd(11, 50, "iphone broken", "ok"),
					makeAd(1, 1000, "iPhone 13", "ok"),
				},
				NextCursor: "p1",
			},
			"p1": {
				Ads: []kufar.Ad{
					makeAd(16, 450, "iphone", "ok"),
				},
				NextCursor: "p2",
			},
			"p2": {
				Ads: []kufar.Ad{
					makeAd(17, 50, "iphone 50", "ok"),
				},
				NextCursor: "p3",
			},
		},
	}}

	svc := NewService(st, searcher, serviceTestLimits(), nil, WithServiceClock(func() time.Time { return now }))
	rule := serviceValidRule("show", "iphone", "pixel")
	rule.IncludeAny = []string{"iphone"}
	rule.ExcludeAny = []string{"broken"}
	rule.Category = "mobile"
	rule.PhotoOnly = true
	created, err := svc.CreateRule(context.Background(), 1, rule)
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if err := st.MarkSeen(created.ID, []model.SeenAd{{AdID: 999, ListedAt: now}}, now); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}

	ads, err := svc.Show(context.Background(), 1, created.ID)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}

	if len(ads) != 10 {
		t.Fatalf("Show вернул %d объявлений, ожидалось 10", len(ads))
	}
	seenIDs := make(map[int64]bool)
	for _, ad := range ads {
		if seenIDs[ad.ID] {
			t.Fatalf("дубликат ad_id %d в выдаче", ad.ID)
		}
		seenIDs[ad.ID] = true
	}
	for _, banned := range []int64{1, 3, 4, 11, 13, 14} {
		if seenIDs[banned] {
			t.Fatalf("ad_id %d не должен быть в выдаче", banned)
		}
	}
	for _, want := range []int64{17, 10, 15, 6, 8, 16, 2, 7, 9, 5} {
		if !seenIDs[want] {
			t.Fatalf("ad_id %d отсутствует в выдаче: %v", want, seenIDs)
		}
	}
	for i := 1; i < len(ads); i++ {
		if ads[i-1].PriceKopecks > ads[i].PriceKopecks {
			t.Fatalf("выдача не отсортирована по цене: %d > %d", ads[i-1].PriceKopecks, ads[i].PriceKopecks)
		}
	}

	afterSeen, err := st.SeenIDs(created.ID)
	if err != nil {
		t.Fatalf("SeenIDs: %v", err)
	}
	if len(afterSeen) != 1 || !afterSeen[999] {
		t.Fatalf("Show изменил seen: %v", afterSeen)
	}

	callsByQuery := make(map[string][]kufar.SearchRequest)
	for _, req := range searcher.calls {
		callsByQuery[req.Query] = append(callsByQuery[req.Query], req)
	}
	for _, query := range []string{"iphone", "pixel"} {
		calls := callsByQuery[query]
		if len(calls) != 3 {
			t.Fatalf("фраза %q: запрошено %d страниц, ожидалось 3", query, len(calls))
		}
		for _, req := range calls {
			if req.Sort != "prc.a" {
				t.Fatalf("фраза %q: Sort = %q, ожидалось prc.a", query, req.Sort)
			}
			if req.Size != 50 {
				t.Fatalf("фраза %q: Size = %d, ожидалось 50", query, req.Size)
			}
			if req.Category != "mobile" || !req.PhotoOnly {
				t.Fatalf("фраза %q: фильтры правила не переданы: %+v", query, req)
			}
		}
		expectedCursors := map[string][]string{
			"iphone": {"", "c1", "c2"},
			"pixel":  {"", "p1", "p2"},
		}[query]
		for i, wantCursor := range expectedCursors {
			if calls[i].Cursor != wantCursor {
				t.Fatalf("фраза %q: курсор страницы %d = %q, ожидался %q", query, i, calls[i].Cursor, wantCursor)
			}
		}
	}
}

func TestServiceDeleteUserOnlyOwnData(t *testing.T) {
	st := newServiceTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	mustServiceUser(t, st, 1, "alice", now)
	mustServiceUser(t, st, 2, "bob", now)
	pub := &fakePublisher{}
	svc := NewService(st, &fakeSearcher{}, serviceTestLimits(), pub, WithServiceClock(func() time.Time { return now }))
	ctx := context.Background()

	a1, err := svc.CreateRule(ctx, 1, serviceValidRule("a1", "iphone"))
	if err != nil {
		t.Fatalf("CreateRule a1: %v", err)
	}
	a2, err := svc.CreateRule(ctx, 1, serviceValidRule("a2", "iphone"))
	if err != nil {
		t.Fatalf("CreateRule a2: %v", err)
	}
	b1, err := svc.CreateRule(ctx, 2, serviceValidRule("b1", "iphone"))
	if err != nil {
		t.Fatalf("CreateRule b1: %v", err)
	}
	if err := st.MarkSeen(a1.ID, []model.SeenAd{{AdID: 10, ListedAt: now}}, now); err != nil {
		t.Fatalf("MarkSeen a1: %v", err)
	}
	if err := st.MarkSeen(a2.ID, []model.SeenAd{{AdID: 11, ListedAt: now}}, now); err != nil {
		t.Fatalf("MarkSeen a2: %v", err)
	}
	if err := st.MarkSeen(b1.ID, []model.SeenAd{{AdID: 20, ListedAt: now}}, now); err != nil {
		t.Fatalf("MarkSeen b1: %v", err)
	}

	if err := svc.DeleteUser(ctx, 1); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}

	if _, ok, err := st.GetUser(1); err != nil || ok {
		t.Fatalf("пользователь A должен быть удалён: ok=%v err=%v", ok, err)
	}
	for _, id := range []int64{a1.ID, a2.ID} {
		if _, ok, err := st.GetRule(id); err != nil || ok {
			t.Fatalf("правило A %d должно быть удалено: ok=%v err=%v", id, ok, err)
		}
		seen, err := st.SeenIDs(id)
		if err != nil || len(seen) != 0 {
			t.Fatalf("seen правила A %d должен быть удалён: %v err=%v", id, seen, err)
		}
	}
	if _, ok, err := st.GetUser(2); err != nil || !ok {
		t.Fatalf("пользователь B должен остаться: ok=%v err=%v", ok, err)
	}
	if _, ok, err := st.GetRule(b1.ID); err != nil || !ok {
		t.Fatalf("правило B должно остаться: ok=%v err=%v", ok, err)
	}
	seenB, err := st.SeenIDs(b1.ID)
	if err != nil || !seenB[20] {
		t.Fatalf("seen правила B должен остаться: %v err=%v", seenB, err)
	}

	removed := make(map[int64]model.Rule)
	for _, r := range pub.removed {
		if r.OwnerID != 1 {
			t.Fatalf("RemoveRule вызван для чужого правила: %+v", r)
		}
		removed[r.ID] = r
	}
	if len(removed) != 2 || removed[a1.ID].ID == 0 || removed[a2.ID].ID == 0 {
		t.Fatalf("RemoveRule вызван для %+v, ожидались только %d и %d", pub.removed, a1.ID, a2.ID)
	}
}

func TestServiceDeleteRuleChecksOwnerAndPublishes(t *testing.T) {
	st := newServiceTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	mustServiceUser(t, st, 1, "alice", now)
	mustServiceUser(t, st, 2, "bob", now)
	pub := &fakePublisher{}
	svc := NewService(st, &fakeSearcher{}, serviceTestLimits(), pub, WithServiceClock(func() time.Time { return now }))
	ctx := context.Background()

	ruleA, err := svc.CreateRule(ctx, 1, serviceValidRule("a", "iphone"))
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if err := svc.DeleteRule(ctx, 2, ruleA.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteRule чужого: ошибка = %v, ожидалась ErrNotFound", err)
	}
	if len(pub.removed) != 0 {
		t.Fatalf("RemoveRule не должен вызываться для чужого правила: %+v", pub.removed)
	}
	if err := svc.DeleteRule(ctx, 1, ruleA.ID); err != nil {
		t.Fatalf("DeleteRule своего: %v", err)
	}
	if len(pub.removed) != 1 || pub.removed[0].ID != ruleA.ID || pub.removed[0].OwnerID != 1 {
		t.Fatalf("RemoveRule получил %+v", pub.removed)
	}
	if _, ok, err := st.GetRule(ruleA.ID); err != nil || ok {
		t.Fatalf("правило должно быть удалено: ok=%v err=%v", ok, err)
	}
}

func TestServiceValidationRejectsInvalidRules(t *testing.T) {
	st := newServiceTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	mustServiceUser(t, st, 1, "alice", now)
	svc := NewService(st, &fakeSearcher{}, serviceTestLimits(), nil, WithServiceClock(func() time.Time { return now }))
	ctx := context.Background()

	invalid := model.Rule{Name: "bad", IntervalSeconds: 5}
	if _, err := svc.CreateRule(ctx, 1, invalid); !errors.Is(err, ErrValidation) {
		t.Fatalf("CreateRule невалидного: ошибка = %v, ожидалась ErrValidation", err)
	}
	created, err := svc.CreateRule(ctx, 1, serviceValidRule("ok", "iphone"))
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	badUpdate := created
	badUpdate.Queries = nil
	if _, err := svc.UpdateRule(ctx, 1, badUpdate); !errors.Is(err, ErrValidation) {
		t.Fatalf("UpdateRule невалидного: ошибка = %v, ожидалась ErrValidation", err)
	}
	after, ok, err := st.GetRule(created.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	if after.Name != created.Name || len(after.Queries) != 1 {
		t.Fatalf("невалидное обновление изменило правило: %+v", after)
	}
}

func (p *fakePublisher) PublishEnabled(rule model.Rule) {}
