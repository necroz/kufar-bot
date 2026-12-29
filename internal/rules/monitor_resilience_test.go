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

func monitorNotifierProblems(n *monitorFakeNotifier) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.problems...)
}

func monitorNotifierAdmins(n *monitorFakeNotifier) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.admins...)
}

func TestNextPollDelayBackoffAndCap(t *testing.T) {
	limits := monitorTestLimits()
	cases := []struct {
		name     string
		interval int
		failures int
		want     time.Duration
	}{
		{"без ошибок", 120, 0, 120 * time.Second},
		{"одна ошибка", 120, 1, 180 * time.Second},
		{"две ошибки", 120, 2, 240 * time.Second},
		{"три ошибки", 120, 3, 360 * time.Second},
		{"четыре ошибки", 120, 4, 600 * time.Second},
		{"много ошибок", 120, 20, 1920 * time.Second},
		{"часовой интервал", 3600, 3, time.Hour + 4*time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule := model.Rule{IntervalSeconds: tc.interval, ConsecutiveFailures: tc.failures}
			if got := NextPollDelay(rule, limits); got != tc.want {
				t.Fatalf("NextPollDelay() = %s, ожидалось %s", got, tc.want)
			}
		})
	}
}

func TestMonitorWarnsOwnerAfter3FailuresAndRecovers(t *testing.T) {
	st := monitorTestStore(t)
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	monitorTestUser(t, st, 7, base)
	rule := monitorInsertRule(t, st, model.Rule{
		OwnerID:    7,
		Name:       "A",
		Queries:    []string{"секретная фраза"},
		BaselineAt: base,
	})

	failing := true
	searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
		if failing {
			return kufar.SearchResponse{}, errors.New("kufar: HTTP 500: секретная фраза")
		}
		return kufar.SearchResponse{}, nil
	}}
	notifier := &monitorFakeNotifier{}
	current := base
	mon := NewMonitor(st, searcher, notifier, nil, monitorTestLimits(), WithMonitorClock(func() time.Time { return current }))

	now := base
	for i := 0; i < 3; i++ {
		if i > 0 {
			stored, ok, err := st.GetRule(rule.ID)
			if err != nil || !ok {
				t.Fatalf("GetRule: ok=%v err=%v", ok, err)
			}
			if stored.LastPollAt == nil {
				t.Fatal("ожидался LastPollAt после неудачного опроса")
			}
			now = stored.LastPollAt.Add(NextPollDelay(stored, monitorTestLimits()))
		}
		current = now
		if err := mon.RunOnce(context.Background(), now); err != nil {
			t.Fatalf("RunOnce #%d: %v", i+1, err)
		}
		problems := monitorNotifierProblems(notifier)
		if i < 2 && len(problems) != 0 {
			t.Fatalf("после %d ошибок не должно быть предупреждений: %v", i+1, problems)
		}
	}

	problems := monitorNotifierProblems(notifier)
	if len(problems) != 1 {
		t.Fatalf("предупреждений владельцу = %d, ожидалось 1: %v", len(problems), problems)
	}
	if !strings.HasPrefix(problems[0], "7:") || !strings.Contains(problems[0], "не удалось") {
		t.Fatalf("неожиданное предупреждение владельцу: %q", problems[0])
	}
	if strings.Contains(problems[0], "секретная фраза") {
		t.Fatalf("предупреждение содержит поисковую фразу: %q", problems[0])
	}

	failing = false
	stored, ok, err := st.GetRule(rule.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	now = stored.LastPollAt.Add(NextPollDelay(stored, monitorTestLimits()))
	current = now
	if err := mon.RunOnce(context.Background(), now); err != nil {
		t.Fatalf("RunOnce восстановления: %v", err)
	}

	problems = monitorNotifierProblems(notifier)
	if len(problems) != 2 {
		t.Fatalf("уведомлений владельцу = %d, ожидалось 2: %v", len(problems), problems)
	}
	if !strings.HasPrefix(problems[1], "7:") || !strings.Contains(problems[1], "восстановлено") {
		t.Fatalf("неожиданное уведомление о восстановлении: %q", problems[1])
	}
	stored, ok, err = st.GetRule(rule.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule после восстановления: ok=%v err=%v", ok, err)
	}
	if stored.ConsecutiveFailures != 0 {
		t.Fatalf("ConsecutiveFailures = %d после успеха, ожидался 0", stored.ConsecutiveFailures)
	}

	if stored.LastPollAt == nil {
		t.Fatal("ожидался LastPollAt после успеха")
	}
	now = stored.LastPollAt.Add(NextPollDelay(stored, monitorTestLimits()))
	current = now
	if err := mon.RunOnce(context.Background(), now); err != nil {
		t.Fatalf("RunOnce после восстановления: %v", err)
	}
	if got := monitorNotifierProblems(notifier); len(got) != 2 {
		t.Fatalf("повторное уведомление о восстановлении: %v", got)
	}
}

func TestMonitorGlobalBreaker(t *testing.T) {
	t.Run("outage cooldown and recovery", func(t *testing.T) {
		st := monitorTestStore(t)
		base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
		monitorTestUser(t, st, 1, base)
		var inserted []model.Rule
		for _, query := range []string{"one", "two", "three", "four", "five", "six", "seven"} {
			inserted = append(inserted, monitorInsertRule(t, st, model.Rule{
				OwnerID:    1,
				Name:       query,
				Queries:    []string{query},
				BaselineAt: base,
			}))
		}
		failing := true
		searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
			if failing {
				return kufar.SearchResponse{}, &kufar.HTTPError{Status: 503}
			}
			return kufar.SearchResponse{}, nil
		}}
		notifier := &monitorFakeNotifier{}
		current := base
		mon := NewMonitor(st, searcher, notifier, nil, monitorTestLimits(), WithMonitorClock(func() time.Time { return current }))

		if err := mon.RunOnce(context.Background(), base); err != nil {
			t.Fatalf("RunOnce #1: %v", err)
		}
		if calls := len(searcher.Calls()); calls != 5 {
			t.Fatalf("Search вызван %d раз, ожидалось 5 до срабатывания предохранителя", calls)
		}
		admins := monitorNotifierAdmins(notifier)
		if len(admins) != 1 {
			t.Fatalf("NotifyAdmins вызван %d раз, ожидался 1: %v", len(admins), admins)
		}
		for _, skipped := range inserted[5:] {
			stored, ok, err := st.GetRule(skipped.ID)
			if err != nil || !ok {
				t.Fatalf("GetRule пропущенного правила: ok=%v err=%v", ok, err)
			}
			if stored.LastPollAt != nil || stored.ConsecutiveFailures != 0 {
				t.Fatalf("пропущенное правило %d не должно считаться опрошенным: %+v", skipped.ID, stored)
			}
		}

		current = base.Add(10 * time.Second)
		if err := mon.RunOnce(context.Background(), current); err != nil {
			t.Fatalf("RunOnce в cooldown: %v", err)
		}
		if calls := len(searcher.Calls()); calls != 5 {
			t.Fatalf("в cooldown Search вызван ещё раз: всего %d", calls)
		}
		if admins := monitorNotifierAdmins(notifier); len(admins) != 1 {
			t.Fatalf("повторное предупреждение админам в cooldown: %v", admins)
		}

		failing = false
		current = base.Add(30 * time.Second)
		if err := mon.RunOnce(context.Background(), current); err != nil {
			t.Fatalf("пробный RunOnce: %v", err)
		}
		if calls := len(searcher.Calls()); calls != 6 {
			t.Fatalf("после cooldown ожидался ровно один пробный Search, всего вызовов %d", calls)
		}
		admins = monitorNotifierAdmins(notifier)
		if len(admins) != 2 || !strings.Contains(admins[1], "восстановлен") {
			t.Fatalf("неожиданные уведомления админам после восстановления: %v", admins)
		}

		current = base.Add(240 * time.Second)
		if err := mon.RunOnce(context.Background(), current); err != nil {
			t.Fatalf("RunOnce после восстановления: %v", err)
		}
		if calls := len(searcher.Calls()); calls != 13 {
			t.Fatalf("после сброса предохранителя ожидались обычные запросы, всего вызовов %d", calls)
		}
		if admins := monitorNotifierAdmins(notifier); len(admins) != 2 {
			t.Fatalf("лишние уведомления админам после восстановления: %v", admins)
		}
	})

	t.Run("failed probe doubles cooldown up to 15m", func(t *testing.T) {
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
		searcher := &monitorFakeSearcher{fn: func(req kufar.SearchRequest) (kufar.SearchResponse, error) {
			return kufar.SearchResponse{}, &kufar.HTTPError{Status: 503}
		}}
		notifier := &monitorFakeNotifier{}
		current := base
		mon := NewMonitor(st, searcher, notifier, nil, monitorTestLimits(), WithMonitorClock(func() time.Time { return current }))

		if err := mon.RunOnce(context.Background(), base); err != nil {
			t.Fatalf("RunOnce #1: %v", err)
		}
		if calls := len(searcher.Calls()); calls != 5 {
			t.Fatalf("Search вызван %d раз, ожидалось 5", calls)
		}
		if admins := monitorNotifierAdmins(notifier); len(admins) != 1 {
			t.Fatalf("NotifyAdmins вызван %d раз, ожидался 1", len(admins))
		}

		mon.mu.Lock()
		cooldown := mon.breakerCooldown
		until := mon.breakerUntil
		mon.mu.Unlock()
		if cooldown != 30*time.Second || !until.Equal(base.Add(30*time.Second)) {
			t.Fatalf("начальный cooldown=%s until=%s, ожидались 30s и %s", cooldown, until, base.Add(30*time.Second))
		}

		calls := 5
		for _, wantCooldown := range []time.Duration{60 * time.Second, 120 * time.Second, 240 * time.Second, 480 * time.Second, 15 * time.Minute, 15 * time.Minute} {
			current = until.Add(-time.Second)
			if err := mon.RunOnce(context.Background(), current); err != nil {
				t.Fatalf("RunOnce до cooldown: %v", err)
			}
			if got := len(searcher.Calls()); got != calls {
				t.Fatalf("до cooldown Search вызван: было %d, стало %d", calls, got)
			}

			current = until
			if err := mon.RunOnce(context.Background(), current); err != nil {
				t.Fatalf("пробный RunOnce: %v", err)
			}
			calls++
			if got := len(searcher.Calls()); got != calls {
				t.Fatalf("пробный Search не выполнен ровно один раз: ожидалось %d, стало %d", calls, got)
			}
			if admins := monitorNotifierAdmins(notifier); len(admins) != 1 {
				t.Fatalf("повторное предупреждение админам при неудачной пробе: %v", admins)
			}

			mon.mu.Lock()
			cooldown = mon.breakerCooldown
			until = mon.breakerUntil
			mon.mu.Unlock()
			if cooldown != wantCooldown {
				t.Fatalf("cooldown = %s, ожидалось %s", cooldown, wantCooldown)
			}
			if !until.Equal(current.Add(wantCooldown)) {
				t.Fatalf("breakerUntil = %s, ожидалось %s", until, current.Add(wantCooldown))
			}
		}
	})
}
