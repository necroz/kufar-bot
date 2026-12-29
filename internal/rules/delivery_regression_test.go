package rules

import (
	"context"
	"errors"
	"testing"
	"time"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

func TestOneFailurePerPoll(t *testing.T) {
	now := time.Now()
	st := monitorTestStore(t)
	monitorTestUser(t, st, 1, now)
	r := monitorInsertRule(t, st, model.Rule{OwnerID: 1, Queries: []string{"apple", "banana", "pear"}, BaselineAt: now, IntervalSeconds: 7200})
	kc := &monitorFakeSearcher{fn: func(kufar.SearchRequest) (kufar.SearchResponse, error) {
		return kufar.SearchResponse{}, errors.New("offline")
	}}
	if err := NewMonitor(st, kc, nil, nil, monitorTestLimits()).RunOnce(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.GetRule(r.ID)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if got.ConsecutiveFailures != 1 {
		t.Errorf("failures %d after one cycle", got.ConsecutiveFailures)
	}
}

func TestBackoff(t *testing.T) {
	for _, s := range []int{1800, 3600, 7200, 21600} {
		r := model.Rule{IntervalSeconds: s}
		l := config.Limits{MinIntervalSeconds: 1800}
		base := NextPollDelay(r, l)
		r.ConsecutiveFailures = 3
		if got := NextPollDelay(r, l); got <= base {
			t.Errorf("base %v, after 3 failures %v", base, got)
		}
	}
}

func TestBadRequestDoesNotBlockOtherRules(t *testing.T) {
	now := time.Now()
	st := monitorTestStore(t)
	for i, q := range []string{"bad1", "bad2", "bad3", "bad4", "bad5", "good"} {
		id := int64(i + 1)
		monitorTestUser(t, st, id, now)
		monitorInsertRule(t, st, model.Rule{OwnerID: id, Queries: []string{q}, BaselineAt: now, IntervalSeconds: 7200})
	}
	reached := false
	kc := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		if req.Query == "good" {
			reached = true
			return kufar.SearchResponse{}, nil
		}
		return kufar.SearchResponse{}, &kufar.HTTPError{Status: 400}
	}}
	m := NewMonitor(st, kc, nil, nil, monitorTestLimits(), WithMonitorClock(func() time.Time { return now }))
	for i := 0; i < 4; i++ {
		if err := m.RunOnce(context.Background(), now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(16 * time.Minute)
	}
	if !reached {
		for _, c := range kc.Calls() {
			t.Log(c.Query)
		}
		t.Error("valid rule never checked")
	}
}

func TestPartialPollDeliversSuccessfulQueryAndRecordsHistory(t *testing.T) {
	st := monitorTestStore(t)
	now := time.Now().UTC()
	monitorTestUser(t, st, 1, now)
	r := monitorInsertRule(t, st, model.Rule{OwnerID: 1, Queries: []string{"broken", "ok"}, BaselineAt: now})
	kc := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		if req.Query == "broken" {
			return kufar.SearchResponse{}, &kufar.HTTPError{Status: 400}
		}
		return kufar.SearchResponse{Ads: []kufar.Ad{monitorAd(1, "old", 1, now.Add(-time.Hour)), monitorAd(2, "new", 123, now)}}, nil
	}}
	n := &monitorFakeNotifier{}
	if err := NewMonitor(st, kc, n, nil, monitorTestLimits()).RunOnce(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.GetRule(r.ID)
	if err != nil || !ok || got.LastSuccessAt != nil || got.LastNewAt == nil || got.ConsecutiveFailures != 1 {
		t.Fatalf("rule %+v, %v", got, err)
	}
	_, items, _, err := NewService(st, kc, monitorTestLimits(), nil).History(context.Background(), 1, r.ID, 0)
	if err != nil || len(items) != 1 || items[0].Title != "new" || items[0].PriceKopecks != 123 {
		t.Fatalf("history %+v, %v", items, err)
	}
}
