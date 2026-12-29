package rules

import (
	"context"
	"errors"
	"testing"
	"time"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/store"
)

func TestQuietQueueAcrossMidnightAndRetry(t *testing.T) {
	st := monitorTestStore(t)
	now := time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, now)
	r := monitorInsertRule(t, st, model.Rule{OwnerID: 1, Queries: []string{"q"}, BaselineAt: now, IntervalSeconds: 21600})
	q := store.QuietHours{Start: 1380, End: 480}
	if err := st.SetQuiet(1, q); err != nil {
		t.Fatal(err)
	}
	search := &monitorFakeSearcher{fn: func(kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: []kufar.Ad{monitorAd(5, "q", 100, now)}}, nil
	}}
	n := &monitorFakeNotifier{}
	run := func(after time.Duration, want int) {
		t.Helper()
		m := NewMonitor(st, search, n, nil, monitorTestLimits())
		if err := m.RunOnce(context.Background(), now.Add(after)); err != nil {
			t.Fatal(err)
		}
		if len(n.NewCalls()) != want {
			t.Fatal(after, n.NewCalls())
		}
	}
	run(0, 0)
	run(8*time.Hour, 0)
	n.SetErr(errors.New("send failed"))
	run(9*time.Hour, 1)
	run(9*time.Hour+time.Second, 1)
	n.SetErr(nil)
	run(9*time.Hour+5*time.Minute, 2)
	run(9*time.Hour+6*time.Minute, 2)
	seen, err := st.SeenIDs(r.ID)
	if err != nil || !seen[5] {
		t.Fatal(seen, err)
	}
	if len(search.Calls()) != 2 {
		t.Fatal("extra searches")
	}
}

func TestQuietRetryAndSearchDueTogether(t *testing.T) {
	st := monitorTestStore(t)
	now := time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 1, now)
	r := monitorInsertRule(t, st, model.Rule{OwnerID: 1, Queries: []string{"q"}, BaselineAt: now, IntervalSeconds: 10800})
	if err := st.SetQuiet(1, store.QuietHours{Start: 1380, End: 480}); err != nil {
		t.Fatal(err)
	}
	ads := []kufar.Ad{monitorAd(5, "q", 100, now)}
	search := &monitorFakeSearcher{fn: func(kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{Ads: ads}, nil
	}}
	n := &monitorFakeNotifier{}
	run := func(at time.Time) {
		t.Helper()
		m := NewMonitor(st, search, n, nil, monitorTestLimits())
		if err := m.RunOnce(context.Background(), at); err != nil {
			t.Fatal(err)
		}
	}
	run(now)
	run(now.Add(6 * time.Hour))
	morning := now.Add(9 * time.Hour)
	ads = append(ads, monitorAd(6, "q", 100, morning))
	n.SetErr(errors.New("send failed"))
	run(morning)
	calls := n.NewCalls()
	if len(calls) != 2 || len(calls[0].ads) != 1 || calls[0].ads[0].ID != 5 || len(calls[1].ads) != 1 || calls[1].ads[0].ID != 6 {
		t.Fatal(calls)
	}
	n.SetErr(nil)
	run(morning.Add(4 * time.Minute))
	if len(n.NewCalls()) != 2 {
		t.Fatal("ранний повтор")
	}
	run(morning.Add(5 * time.Minute))
	seen, err := st.SeenIDs(r.ID)
	if err != nil || !seen[5] || len(n.NewCalls()) != 3 {
		t.Fatal(seen, err, n.NewCalls())
	}
}
