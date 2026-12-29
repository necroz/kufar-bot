package rules

import (
	"context"
	"testing"
	"time"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

func TestOwnerDuplicatesAcrossCyclesAndPriceChanges(t *testing.T) {
	st := monitorTestStore(t)
	now := time.Now().UTC()
	for _, owner := range []int64{1, 2} {
		monitorTestUser(t, st, owner, now)
	}
	var ids []int64
	for i, owner := range []int64{1, 1, 2} {
		r := monitorInsertRule(t, st, model.Rule{OwnerID: owner, Queries: []string{"test"}, BaselineAt: now, PriceDrop: model.PriceDrop{Percent: 10}, IntervalSeconds: 120 * (i + 1)})
		ids = append(ids, r.ID)
	}
	price := int64(10000)
	search := &monitorFakeSearcher{fn: func(kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: []kufar.Ad{monitorAd(7, "test", price, now)}}, nil
	}}
	n := &monitorFakeNotifier{}
	for i, minutes := range []int{0, 2, 4, 6} {
		if i == 1 {
			price = 9000
		}
		m := NewMonitor(st, search, n, nil, monitorTestLimits())
		if err := m.RunOnce(context.Background(), now.Add(time.Duration(minutes)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	calls := n.NewCalls()
	if len(calls) != 4 {
		t.Fatal(calls)
	}
	for _, id := range ids {
		prices, err := st.SeenPrices(id)
		if err != nil || prices[7] != 9000 {
			t.Fatal(id, prices, err)
		}
	}
	if len(search.Calls()) != 4 {
		t.Fatal(search.Calls())
	}
}
