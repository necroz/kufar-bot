package rules

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

func TestPriceThreshold(t *testing.T) {
	for _, tc := range []struct {
		d        model.PriceDrop
		old, now int64
		want     bool
	}{
		{model.PriceDrop{}, 100, 50, false},
		{model.PriceDrop{Percent: 10}, 101, 91, false},
		{model.PriceDrop{Percent: 10}, 101, 90, true},
		{model.PriceDrop{Percent: 10}, 100, 90, true},
		{model.PriceDrop{Kopecks: 250}, 1000, 751, false},
		{model.PriceDrop{Kopecks: 250}, 1000, 750, true},
		{model.PriceDrop{Kopecks: 1}, 1000, 0, false},
		{model.PriceDrop{Percent: 5}, 100, 101, false},
		{model.PriceDrop{Percent: 5}, 100, 100, false},
		{model.PriceDrop{Percent: 99}, math.MaxInt64, 1, true},
	} {
		if priceDropped(tc.d, tc.old, tc.now) != tc.want {
			t.Errorf("%+v", tc)
		}
	}
}

func TestPriceDropRetriesAndKeepsHistory(t *testing.T) {
	st := monitorTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC()
	now := base
	monitorTestUser(t, st, 1, base)
	r := monitorInsertRule(t, st, model.Rule{OwnerID: 1, Queries: []string{"test"}, BaselineAt: base})
	var price int64
	search := &monitorFakeSearcher{fn: func(kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: []kufar.Ad{monitorAd(7, "item", price, base)}}, nil
	}}
	notifier := &monitorFakeNotifier{}
	pub := &monitorFakePublisher{}
	svc := NewService(st, search, monitorTestLimits(), pub, WithServiceClock(func() time.Time { return now }))
	poll := func(p int64, nt int) {
		t.Helper()
		price = p
		// Новый экземпляр монитора проверяет сохранение цены между перезапусками.
		if err := NewMonitor(st, search, notifier, pub, monitorTestLimits()).RunOnce(ctx, now); err != nil {
			t.Fatal(err)
		}
		if got := len(notifier.NewCalls()); got != nt {
			t.Fatalf("price=%d: %d calls, want %d", p, got, nt)
		}
		now = now.Add(time.Hour)
	}
	poll(10000, 1)
	poll(9500, 1)
	if err := svc.SetPriceDrop(ctx, 2, r.ID, model.PriceDrop{Percent: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := svc.SetPriceDrop(ctx, 1, r.ID, model.PriceDrop{Percent: 10}); err != nil {
		t.Fatal(err)
	}
	poll(9200, 1)
	notifier.SetErr(errors.New("telegram unavailable"))
	poll(9000, 2)
	notifier.SetErr(nil)
	poll(9000, 3)
	poll(9000, 3)
	poll(12000, 3)
	poll(8500, 3)
	poll(8100, 4)
	if len(pub.NewAds()) != 1 {
		t.Fatal("price change emitted new ad")
	}
	got, items, _, err := svc.History(ctx, 1, r.ID, 0)
	if err != nil || len(items) != 3 || items[0].PreviousPriceKopecks != 9000 || items[0].PriceKopecks != 8100 || items[1].PreviousPriceKopecks != 10000 || items[2].PreviousPriceKopecks != 0 {
		t.Fatal(items, err)
	}
	if got.LastNewAt == nil || !got.LastNewAt.Equal(base) || !got.BaselineAt.Equal(base) {
		t.Fatal(got)
	}
	if err := svc.SetPriceDrop(ctx, 1, r.ID, model.PriceDrop{}); err != nil {
		t.Fatal(err)
	}
	poll(1000, 4)
}

func TestPriceDropOnExistingAdsPartialDelivery(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Now().UTC()
	monitorTestUser(t, st, 1, base)
	r := monitorInsertRule(t, st, model.Rule{OwnerID: 1, Queries: []string{"test"}, BaselineAt: base, PriceDrop: model.PriceDrop{Kopecks: 500}})
	price := int64(10000)
	search := &monitorFakeSearcher{fn: func(kufar.SearchRequest) (kufar.SearchResponse, error) {
		old := base.Add(-time.Hour)
		return kufar.SearchResponse{Ads: []kufar.Ad{monitorAd(1, "a", price, old), monitorAd(2, "b", price, old)}}, nil
	}}
	n := &monitorFakeNotifier{}
	m := NewMonitor(st, search, n, nil, monitorTestLimits())
	for i := 0; i < 3; i++ {
		if i == 1 {
			price = 9500
			n.SetErr(&PartialNotifyError{Delivered: []int64{1}, Err: errors.New("fail")})
		}
		if i == 2 {
			n.SetErr(nil)
		}
		if err := m.RunOnce(context.Background(), base.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	calls := n.NewCalls()
	if len(calls) != 2 || len(calls[0].ads) != 2 || len(calls[1].ads) != 1 || calls[1].ads[0].ID != 2 || calls[1].ads[0].PreviousPriceKopecks != 10000 {
		t.Fatal(calls)
	}
	prices, err := st.SeenPrices(r.ID)
	if err != nil || prices[1] != 9500 || prices[2] != 9500 {
		t.Fatal(prices, err)
	}
}
