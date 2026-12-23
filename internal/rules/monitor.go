package rules

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/store"
)

const (
	// monitorTickInterval — период тика планировщика.
	monitorTickInterval = time.Second
	// defaultMaxPagesPerQuery — число страниц на запрос, если лимит не задан.
	defaultMaxPagesPerQuery = 2
	// seenRetention — сколько хранить записи seen_ads.
	seenRetention = 90 * 24 * time.Hour
	// seenPruneInterval — как часто запускать очистку seen_ads.
	seenPruneInterval = 24 * time.Hour
	// latestAdsLimit — максимум объявлений в состоянии правила.
	latestAdsLimit = 5
)

// Notifier отправляет уведомления владельцам правил и администраторам.
type Notifier interface {
	NotifyNewAds(ctx context.Context, ownerID int64, rule model.Rule, ads []kufar.Ad) error
	NotifyOwnerProblem(ctx context.Context, ownerID int64, text string) error
	NotifyAdmins(ctx context.Context, text string) error
}

// MonitorOption настраивает Monitor при создании.
type MonitorOption func(*Monitor)

// WithMonitorClock заменяет часы монитора (для тестов).
func WithMonitorClock(now func() time.Time) MonitorOption {
	return func(m *Monitor) {
		if now != nil {
			m.now = now
		}
	}
}

// Monitor опрашивает активные правила, объединяет одинаковые запросы к Kufar,
// считает новизну и публикует состояние/события.
type Monitor struct {
	st     *store.Store
	kc     Searcher
	n      Notifier
	pub    Publisher
	limits config.Limits
	now    func() time.Time

	mu        sync.Mutex
	lastRun   time.Time
	lastError string
	queueSize int
	lastPrune time.Time
}

// NewMonitor создаёт планировщик опроса правил.
func NewMonitor(st *store.Store, kc Searcher, n Notifier, pub Publisher, limits config.Limits, opts ...MonitorOption) *Monitor {
	m := &Monitor{
		st:     st,
		kc:     kc,
		n:      n,
		pub:    pub,
		limits: limits,
		now:    time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// Run тикает раз в секунду и вызывает RunOnce до отмены контекста.
func (m *Monitor) Run(ctx context.Context) error {
	ticker := time.NewTicker(monitorTickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := m.RunOnce(ctx, m.now()); err != nil && ctx.Err() == nil {
				slog.Error("ошибка цикла планировщика", "error", err)
			}
		}
	}
}

// Snapshot возвращает краткую строку состояния планировщика для /admin.
func (m *Monitor) Snapshot() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	if m.lastRun.IsZero() {
		b.WriteString("Планировщик: ещё не запускался")
	} else {
		fmt.Fprintf(&b, "Планировщик: последний запуск %s UTC, очередь: %d",
			m.lastRun.UTC().Format(time.RFC3339), m.queueSize)
	}
	if m.lastError != "" {
		fmt.Fprintf(&b, "; последняя ошибка: %s", m.lastError)
	}
	return b.String()
}

type monitorDueRule struct {
	rule model.Rule
	due  time.Time
}

type monitorQueryGroup struct {
	req     kufar.SearchRequest
	rules   []model.Rule
	ruleSet map[int64]bool
}

type monitorObserved struct {
	byID map[int64]bool
	ads  []kufar.Ad
}

// RunOnce выполняет один цикл опроса due-правил на момент now.
func (m *Monitor) RunOnce(ctx context.Context, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.setLastRun(now)
	m.pruneSeenOnce(now)

	rules, err := m.st.ListActiveRules()
	if err != nil {
		m.setLastError(err)
		return fmt.Errorf("rules: список активных правил: %w", err)
	}

	due := make([]monitorDueRule, 0, len(rules))
	for _, rule := range rules {
		interval := time.Duration(rule.IntervalSeconds) * time.Second
		if interval < 0 {
			interval = 0
		}
		if rule.LastPollAt == nil {
			due = append(due, monitorDueRule{rule: rule})
			continue
		}
		dueTime := rule.LastPollAt.Add(interval)
		if !now.Before(dueTime) {
			due = append(due, monitorDueRule{rule: rule, due: dueTime})
		}
	}
	sort.SliceStable(due, func(i, j int) bool {
		if due[i].due.Equal(due[j].due) {
			return due[i].rule.ID < due[j].rule.ID
		}
		return due[i].due.Before(due[j].due)
	})
	m.setQueue(len(due))
	defer m.setQueue(0)
	if len(due) == 0 {
		return nil
	}

	groups := make([]*monitorQueryGroup, 0)
	byKey := make(map[string]*monitorQueryGroup)
	for _, item := range due {
		for _, query := range item.rule.Queries {
			req := BuildSearchRequest(item.rule, query, "lst.d", "")
			key := RequestKey(req)
			group := byKey[key]
			if group == nil {
				group = &monitorQueryGroup{
					req:     req,
					ruleSet: make(map[int64]bool),
				}
				byKey[key] = group
				groups = append(groups, group)
			}
			if !group.ruleSet[item.rule.ID] {
				group.ruleSet[item.rule.ID] = true
				group.rules = append(group.rules, item.rule)
			}
		}
	}

	maxPages := m.limits.MaxPagesPerQuery
	if maxPages <= 0 {
		maxPages = defaultMaxPagesPerQuery
	}

	observed := make(map[int64]*monitorObserved)
	ruleFailed := make(map[int64]bool)
	for _, group := range groups {
		if err := ctx.Err(); err != nil {
			return err
		}
		ads, err := m.fetchGroup(ctx, group.req, maxPages)
		if err != nil {
			ids := make([]int64, 0, len(group.rules))
			for _, rule := range group.rules {
				ids = append(ids, rule.ID)
			}
			text := monitorErrorText(err, group.rules)
			m.setLastErrorText(text)
			slog.Error("ошибка опроса Kufar", "rule_ids", ids, "error", text)
			for _, rule := range group.rules {
				ruleFailed[rule.ID] = true
				if _, recErr := m.st.RecordPollFailure(rule.ID, now, text); recErr != nil {
					slog.Error("не удалось записать ошибку опроса", "rule_id", rule.ID, "error", recErr)
				}
			}
			continue
		}
		for _, rule := range group.rules {
			obs := observed[rule.ID]
			if obs == nil {
				obs = &monitorObserved{byID: make(map[int64]bool)}
				observed[rule.ID] = obs
			}
			for _, ad := range ads {
				if obs.byID[ad.ID] {
					continue
				}
				if !Matches(rule, ad) {
					continue
				}
				obs.byID[ad.ID] = true
				obs.ads = append(obs.ads, ad)
			}
		}
	}

	for _, item := range due {
		if ruleFailed[item.rule.ID] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var matched []kufar.Ad
		if obs := observed[item.rule.ID]; obs != nil {
			matched = obs.ads
		}
		m.finalizeRule(ctx, item.rule, matched, now)
	}
	return nil
}

func (m *Monitor) fetchGroup(ctx context.Context, base kufar.SearchRequest, maxPages int) ([]kufar.Ad, error) {
	if m.kc == nil {
		return nil, fmt.Errorf("rules: поисковый клиент не настроен")
	}
	var ads []kufar.Ad
	cursor := ""
	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req := base
		req.Sort = "lst.d"
		req.Size = defaultSearchSize
		req.Cursor = cursor
		resp, err := m.kc.Search(ctx, req)
		if err != nil {
			return nil, err
		}
		ads = append(ads, resp.Ads...)
		if resp.NextCursor == "" {
			break
		}
		cursor = resp.NextCursor
	}
	return ads, nil
}

func (m *Monitor) finalizeRule(ctx context.Context, rule model.Rule, matched []kufar.Ad, now time.Time) {
	seenIDs, err := m.st.SeenIDs(rule.ID)
	if err != nil {
		m.setLastErrorText(monitorErrorText(err, []model.Rule{rule}))
		slog.Error("не удалось прочитать seen", "rule_id", rule.ID, "error", err)
		return
	}

	seenAds := make([]model.SeenAd, 0, len(matched))
	newAds := make([]kufar.Ad, 0)
	for _, ad := range matched {
		seenAds = append(seenAds, model.SeenAd{AdID: ad.ID, ListedAt: ad.ListTime})
		if !seenIDs[ad.ID] && !ad.ListTime.Before(rule.BaselineAt) {
			newAds = append(newAds, ad)
		}
	}

	if err := m.st.MarkSeen(rule.ID, seenAds, now); err != nil {
		m.setLastErrorText(monitorErrorText(err, []model.Rule{rule}))
		slog.Error("не удалось сохранить seen", "rule_id", rule.ID, "error", err)
		return
	}

	if len(newAds) > 0 && m.n != nil {
		if err := m.n.NotifyNewAds(ctx, rule.OwnerID, rule, newAds); err != nil {
			text := monitorErrorText(err, []model.Rule{rule})
			m.setLastErrorText(text)
			slog.Error("не удалось отправить уведомление о новых лотах",
				"rule_id", rule.ID, "owner_id", rule.OwnerID, "error", text)
		}
	}

	state := buildRuleState(rule, matched, len(newAds) > 0, now)
	if m.pub != nil {
		m.pub.PublishRuleState(rule, state)
		for _, ad := range newAds {
			m.pub.PublishNewAd(rule, ad)
		}
	}

	var lastNew *time.Time
	if len(newAds) > 0 {
		t := now
		lastNew = &t
	}
	if err := m.st.RecordPollSuccess(rule.ID, now, lastNew); err != nil {
		m.setLastErrorText(monitorErrorText(err, []model.Rule{rule}))
		slog.Error("не удалось записать успешный опрос", "rule_id", rule.ID, "error", err)
	}
}

func buildRuleState(rule model.Rule, ads []kufar.Ad, hadNew bool, now time.Time) model.RuleState {
	pollAt := now
	state := model.RuleState{
		Count:      len(ads),
		LastNewAt:  rule.LastNewAt,
		LastPollAt: &pollAt,
		Enabled:    rule.Enabled,
		Latest:     make([]model.AdSummary, 0),
	}
	if hadNew {
		newAt := now
		state.LastNewAt = &newAt
	}
	if len(ads) == 0 {
		return state
	}

	minPrice := float64(ads[0].PriceKopecks) / 100
	for _, ad := range ads[1:] {
		price := float64(ad.PriceKopecks) / 100
		if price < minPrice {
			minPrice = price
		}
	}
	state.MinPrice = &minPrice

	sorted := append([]kufar.Ad(nil), ads...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].ListTime.Equal(sorted[j].ListTime) {
			return sorted[i].ID > sorted[j].ID
		}
		return sorted[i].ListTime.After(sorted[j].ListTime)
	})
	limit := latestAdsLimit
	if len(sorted) < limit {
		limit = len(sorted)
	}
	latest := make([]model.AdSummary, 0, limit)
	for _, ad := range sorted[:limit] {
		location := ad.City
		if location == "" {
			location = ad.Region
		}
		latest = append(latest, model.AdSummary{
			ID:       ad.ID,
			Title:    ad.Subject,
			Price:    float64(ad.PriceKopecks) / 100,
			URL:      ad.URL,
			Location: location,
			ListedAt: ad.ListTime,
		})
	}
	state.Latest = latest
	return state
}

// monitorErrorText убирает пользовательские фразы правил из текста ошибки,
// чтобы логи и last_error не содержали пользовательский ввод.
func monitorErrorText(err error, rules []model.Rule) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	for _, rule := range rules {
		for _, query := range rule.Queries {
			query = strings.TrimSpace(query)
			if query == "" {
				continue
			}
			text = strings.ReplaceAll(text, query, "[фраза скрыта]")
		}
	}
	return text
}

func (m *Monitor) pruneSeenOnce(now time.Time) {
	m.mu.Lock()
	if !m.lastPrune.IsZero() && now.Before(m.lastPrune.Add(seenPruneInterval)) {
		m.mu.Unlock()
		return
	}
	m.lastPrune = now
	m.mu.Unlock()

	if _, err := m.st.PruneSeen(now.Add(-seenRetention)); err != nil {
		m.setLastErrorText(err.Error())
		slog.Error("не удалось очистить старые seen", "error", err)
	}
}

func (m *Monitor) setLastRun(now time.Time) {
	m.mu.Lock()
	m.lastRun = now
	m.mu.Unlock()
}

func (m *Monitor) setQueue(size int) {
	m.mu.Lock()
	m.queueSize = size
	m.mu.Unlock()
}

func (m *Monitor) setLastError(err error) {
	if err == nil {
		return
	}
	m.setLastErrorText(err.Error())
}

func (m *Monitor) setLastErrorText(text string) {
	m.mu.Lock()
	m.lastError = text
	m.mu.Unlock()
}
