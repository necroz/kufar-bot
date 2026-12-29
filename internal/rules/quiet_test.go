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
