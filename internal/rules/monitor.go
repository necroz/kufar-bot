package rules

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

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
	// maxPollBackoff — потолок экспоненциального backoff опроса правила.
	maxPollBackoff = 30 * time.Minute
	// breakerFailureThreshold — число подряд ошибок Search до предохранителя.
	breakerFailureThreshold = 5
	// breakerInitialCooldown — начальная пауза глобального предохранителя.
	breakerInitialCooldown = 30 * time.Second
	// breakerMaxCooldown — максимальная пауза глобального предохранителя.
	breakerMaxCooldown = 15 * time.Minute

	// Тексты уведомлений не содержат поисковых фраз и названий правил.
	ownerPollProblemText   = "Kufar: не удалось получить объявления по вашему правилу после трёх ошибок подряд."
	ownerPollRecoveredText = "Kufar: получение объявлений по вашему правилу восстановлено."
	breakerOutageText      = "Kufar: 5 ошибок запросов подряд, опрос правил приостановлен."
	breakerRecoveredText   = "Kufar: доступ к объявлениям восстановлен, опрос правил возобновлён."
)

// Notifier отправляет уведомления владельцам правил и администраторам.
type Notifier interface {
	NotifyNewAds(ctx context.Context, ownerID int64, rule model.Rule, ads []kufar.Ad) error
	NotifyOwnerProblem(ctx context.Context, ownerID int64, text string) error
	NotifyAdmins(ctx context.Context, text string) error
}

// PartialNotifyError сообщает, что часть новых лотов уже доставлена, а
// остальные — нет. Delivered содержит ID доставленных объявлений, чтобы
// монитор пометил их seen и не слал повторно при следующем цикле.
type PartialNotifyError struct {
	Delivered []int64
	Err       error
}

func (e *PartialNotifyError) Error() string {
	if e == nil || e.Err == nil {
		return "rules: частичная доставка уведомлений"
	}
	return e.Err.Error()
}

func (e *PartialNotifyError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// MonitorOption настраивает Monitor при создании.
type MonitorOption func(*Monitor)

// WithMonitorClock заменяет часы монитора (для тестов).
func WithMonitorClock(now func() time.Time) MonitorOption {
	return func(m *Monitor) {
		if now != nil {
			m.now = now
			m.customClock = true
		}
	}
}

// Monitor опрашивает активные правила, объединяет одинаковые запросы к Kufar,
// считает новизну и публикует состояние/события.
type Monitor struct {
	st          *store.Store
	kc          Searcher
	n           Notifier
	pub         Publisher
	limits      config.Limits
	now         func() time.Time
	customClock bool

	mu        sync.Mutex
	lastRun   time.Time
	lastError string
	queueSize int
	lastPrune time.Time

	breakerFailures int
	breakerUntil    time.Time
	breakerAlerted  bool
	breakerCooldown time.Duration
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

// NextPollDelay добавляет после сбоев 1, 2, 4, ... минут, максимум 30 минут.
func NextPollDelay(rule model.Rule, limits config.Limits) time.Duration {
	interval := time.Duration(rule.IntervalSeconds) * time.Second
	if rule.IntervalSeconds <= 0 && limits.DefaultIntervalSeconds > 0 {
		interval = time.Duration(limits.DefaultIntervalSeconds) * time.Second
	}
	if limits.MinIntervalSeconds > 0 {
		if minInterval := time.Duration(limits.MinIntervalSeconds) * time.Second; interval < minInterval {
			interval = minInterval
		}
	}
	if interval < 0 {
		interval = 0
	}
	if rule.ConsecutiveFailures <= 0 || interval == 0 {
		return interval
	}

	extra := time.Minute
	for i := 1; i < rule.ConsecutiveFailures && extra < maxPollBackoff; i++ {
		extra *= 2
	}
	return interval + min(extra, maxPollBackoff)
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

	blocked, probe := m.breakerState(now)
	if blocked {
		return nil
	}

	rules, err := m.st.ListActiveRules()
	if err != nil {
		m.setLastError(err)
		return fmt.Errorf("rules: список активных правил: %w", err)
	}
	if probe {
		return m.probeBreaker(ctx, rules, now)
	}

	due := make([]monitorDueRule, 0, len(rules))
	for _, rule := range rules {
		if rule.LastPollAt == nil {
			due = append(due, monitorDueRule{rule: rule})
			continue
		}
		dueTime := rule.LastPollAt.Add(NextPollDelay(rule, m.limits))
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
	failures := make(map[int64]string)
	skipped := make(map[int64]bool)
	ownerWarned := make(map[int64]bool)
	for groupIdx, group := range groups {
		if err := ctx.Err(); err != nil {
			return err
		}
		ads, err := m.fetchGroup(ctx, group.req, maxPages, now)
		if err != nil {
			ids := make([]int64, 0, len(group.rules))
			for _, rule := range group.rules {
				ids = append(ids, rule.ID)
			}
			text := monitorErrorText(err, group.rules)
			m.setLastErrorText(text)
			slog.Error("ошибка опроса Kufar", "rule_ids", ids, "error", text)
			for _, rule := range group.rules {
				failures[rule.ID] = text
			}
			if m.breakerBlocked(now) {
				// Предохранитель сработал: оставшиеся группы в этом цикле
				// не опрашиваем и не считаем их успешными.
				for _, rest := range groups[groupIdx+1:] {
					for _, rule := range rest.rules {
						skipped[rule.ID] = true
					}
				}
				break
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
		if _, failed := failures[item.rule.ID]; skipped[item.rule.ID] && !failed {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var matched []kufar.Ad
		if obs := observed[item.rule.ID]; obs != nil {
			matched = obs.ads
		}
		failure, failed := failures[item.rule.ID]
		if failed && failure == "" {
			failure = "Ошибка поиска Kufar"
		}
		m.finalizeRule(ctx, item.rule, matched, now, failure, ownerWarned)
	}
	return nil
}

func (m *Monitor) fetchGroup(ctx context.Context, base kufar.SearchRequest, maxPages int, now time.Time) ([]kufar.Ad, error) {
	if m.kc == nil {
		m.registerBreakerFailure(ctx, now)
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
			if ctx.Err() == nil && kufar.IsOutage(err) {
				m.registerBreakerFailure(ctx, now)
			}
			return nil, err
		}
		m.registerBreakerSuccess(ctx)
		ads = append(ads, resp.Ads...)
		if resp.NextCursor == "" {
			break
		}
		cursor = resp.NextCursor
	}
	return ads, nil
}

// probeBreaker выполняет ровно один пробный Search после cooldown. Он не
// запускает полный опрос правил: при успехе предохранитель сбрасывается и
// администраторы получают сообщение о восстановлении, при ошибке cooldown
// удваивается.
func (m *Monitor) probeBreaker(ctx context.Context, rules []model.Rule, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	req, ok := monitorProbeRequest(rules)
	if !ok {
		return nil
	}
	if m.kc == nil {
		m.registerBreakerFailure(ctx, now)
		text := "rules: поисковый клиент не настроен"
		m.setLastErrorText(text)
		slog.Error("пробный запрос Kufar не удался", "error", text)
		return nil
	}
	if _, err := m.kc.Search(ctx, req); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if kufar.IsOutage(err) {
			m.registerBreakerFailure(ctx, now)
		} else {
			// Сервис отвечает, ошибка относится только к пробному запросу.
			m.registerBreakerSuccess(ctx)
		}
		text := monitorErrorText(err, rules)
		m.setLastErrorText(text)
		slog.Error("пробный запрос Kufar не удался", "error", text)
		return nil
	}
	m.registerBreakerSuccess(ctx)
	return nil
}

func monitorProbeRequest(rules []model.Rule) (kufar.SearchRequest, bool) {
	for _, rule := range rules {
		for _, query := range rule.Queries {
			if strings.TrimSpace(query) == "" {
				continue
			}
			req := BuildSearchRequest(rule, query, "lst.d", "")
			req.Size = defaultSearchSize
			return req, true
		}
	}
	return kufar.SearchRequest{}, false
}

func (m *Monitor) breakerState(now time.Time) (blocked, probe bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.breakerUntil.IsZero() {
		return false, false
	}
	if now.Before(m.breakerUntil) {
		return true, false
	}
	return false, true
}

func (m *Monitor) breakerBlocked(now time.Time) bool {
	blocked, _ := m.breakerState(now)
	return blocked
}

// breakerFailure учитывает очередную ошибку Search и сообщает, нужно ли
// впервые уведомить администраторов о срабатывании предохранителя.
func (m *Monitor) breakerFailure(now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.breakerFailures++
	if m.breakerAlerted {
		if m.breakerCooldown <= 0 {
			m.breakerCooldown = breakerInitialCooldown
		}
		m.breakerCooldown *= 2
		if m.breakerCooldown > breakerMaxCooldown {
			m.breakerCooldown = breakerMaxCooldown
		}
		m.breakerUntil = now.Add(m.breakerCooldown)
		return false
	}
	if m.breakerFailures < breakerFailureThreshold {
		return false
	}
	m.breakerAlerted = true
	if m.breakerCooldown <= 0 {
		m.breakerCooldown = breakerInitialCooldown
	}
	m.breakerUntil = now.Add(m.breakerCooldown)
	return true
}

func (m *Monitor) breakerNow(fallback time.Time) time.Time {
	if m != nil && m.customClock && m.now != nil {
		if current := m.now(); !current.IsZero() {
			return current
		}
	}
	if fallback.IsZero() {
		return time.Now()
	}
	// Без внедрённых часов в тестах используем переданный момент, чтобы
	// детерминированно проверять cooldown; в production RunOnce передаёт now.
	if m != nil && !m.customClock {
		if m.now != nil {
			return m.now()
		}
	}
	return fallback
}

func (m *Monitor) registerBreakerFailure(ctx context.Context, now time.Time) {
	if m.breakerFailure(m.breakerNow(now)) {
		m.notifyAdmins(ctx, breakerOutageText)
	}
}

func (m *Monitor) registerBreakerSuccess(ctx context.Context) {
	m.mu.Lock()
	wasAlerted := m.breakerAlerted
	m.breakerFailures = 0
	m.breakerUntil = time.Time{}
	m.breakerAlerted = false
	m.breakerCooldown = 0
	m.mu.Unlock()
	if wasAlerted {
		m.notifyAdmins(ctx, breakerRecoveredText)
	}
}

func (m *Monitor) notifyOwnerProblem(ctx context.Context, ownerID int64, text string) {
	if m.n == nil {
		return
	}
	if err := m.n.NotifyOwnerProblem(ctx, ownerID, text); err != nil {
		slog.Error("не удалось отправить предупреждение владельцу", "owner_id", ownerID, "error", err)
	}
}

func (m *Monitor) notifyAdmins(ctx context.Context, text string) {
	if m.n == nil {
		return
	}
	if err := m.n.NotifyAdmins(ctx, text); err != nil {
		slog.Error("не удалось отправить уведомление администраторам", "error", err)
	}
}

func (m *Monitor) finalizeRule(ctx context.Context, rule model.Rule, matched []kufar.Ad, now time.Time, failure string, ownerWarned map[int64]bool) {
	if fresh, ok, err := m.st.GetRule(rule.ID); err != nil {
		m.setLastErrorText(monitorErrorText(err, []model.Rule{rule}))
		slog.Error("не удалось перечитать правило", "rule_id", rule.ID, "error", err)
		return
	} else if !ok || !fresh.Enabled || fresh.UpdatedAt.After(rule.UpdatedAt) {
		// Правило удалено, выключено или изменено параллельно — не шлём
		// уведомления и не публикуем устаревшее состояние.
		return
	}

	matched, err := visibleAds(m.st, rule.OwnerID, matched)
	if err != nil {
		m.setLastError(err)
		return
	}
	prices, err := m.st.SeenPrices(rule.ID)
	if err != nil {
		m.setLastErrorText(monitorErrorText(err, []model.Rule{rule}))
		slog.Error("не удалось прочитать seen", "rule_id", rule.ID, "error", err)
		return
	}

	// Старые/уже виденные лоты помечаем сразу; новые — только после успешной
	// доставки уведомления, иначе при сбое Telegram они остаются новыми и
	// повторяются в следующем цикле.
	seenAds := make([]model.SeenAd, 0, len(matched))
	pending := make([]kufar.Ad, 0)
	for _, ad := range matched {
		entry := model.SeenAd{AdID: ad.ID, ListedAt: ad.ListTime}
		previous, seen := prices[ad.ID]
		if !seen && !ad.ListTime.Before(rule.BaselineAt) {
			pending = append(pending, ad)
			continue
		}
		if m.n != nil && priceDropped(rule.PriceDrop, previous, ad.PriceKopecks) {
			ad.PreviousPriceKopecks = previous
			pending = append(pending, ad)
			continue
		}
		if rule.PriceDrop.Enabled() && previous == 0 {
			entry.ReferencePrice = ad.PriceKopecks
		}
		seenAds = append(seenAds, entry)
	}

	if err := m.st.MarkSeen(rule.ID, seenAds, now); err != nil {
		m.setLastErrorText(monitorErrorText(err, []model.Rule{rule}))
		slog.Error("не удалось сохранить seen", "rule_id", rule.ID, "error", err)
		return
	}

	postErrorText := ""
	var deliveredAds []kufar.Ad
	if len(pending) > 0 {
		if m.n != nil {
			err := m.n.NotifyNewAds(ctx, rule.OwnerID, rule, pending)
			if err != nil {
				postErrorText = monitorErrorText(err, []model.Rule{rule})
				var partial *PartialNotifyError
				if errors.As(err, &partial) {
					deliveredAds = filterAdsByIDs(pending, partial.Delivered)
				}
				m.setLastErrorText(postErrorText)
				slog.Error("не удалось отправить уведомление о лотах",
					"rule_id", rule.ID, "owner_id", rule.OwnerID, "error", postErrorText)
			} else {
				deliveredAds = pending
			}
		} else {
			deliveredAds = pending
		}
	}

	// В seen попадают только реально доставленные новые лоты. При частичной
	// доставке оставшиеся остаются новыми и повторяются в следующем цикле;
	// уже доставленные не дублируются.
	var publishedNewAds []kufar.Ad
	if len(deliveredAds) > 0 {
		deliveredSeenAds := make([]model.SeenAd, 0, len(deliveredAds))
		for _, ad := range deliveredAds {
			entry := model.SeenAd{AdID: ad.ID, ListedAt: ad.ListTime}
			if m.n != nil {
				entry.Delivery = &model.Delivery{Title: ad.Subject, URL: ad.URL, PriceKopecks: ad.PriceKopecks, PreviousPriceKopecks: ad.PreviousPriceKopecks}
			}
			deliveredSeenAds = append(deliveredSeenAds, entry)
		}
		if err := m.st.MarkSeen(rule.ID, deliveredSeenAds, now); err != nil {
			postErrorText = monitorErrorText(err, []model.Rule{rule})
			m.setLastErrorText(postErrorText)
			slog.Error("не удалось сохранить seen новых лотов", "rule_id", rule.ID, "error", postErrorText)
		} else {
			// Снижение цены не является новым лотом для MQTT и LastNewAt.
			for _, ad := range deliveredAds {
				if ad.PreviousPriceKopecks == 0 {
					publishedNewAds = append(publishedNewAds, ad)
				}
			}
		}
	}

	state := buildRuleState(rule, matched, len(publishedNewAds) > 0, now)
	if m.pub != nil {
		if failure == "" {
			m.pub.PublishRuleState(rule, state)
		}
		for _, ad := range publishedNewAds {
			m.pub.PublishNewAd(rule, ad)
		}
	}

	var lastNew *time.Time
	if len(publishedNewAds) > 0 {
		t := now
		lastNew = &t
	}
	if failure != "" {
		if postErrorText != "" {
			failure += ". Доставка: " + postErrorText
		}
		count, err := m.st.RecordIncompletePoll(rule.ID, now, failure, lastNew)
		if err != nil {
			slog.Error("не удалось записать ошибку опроса", "rule_id", rule.ID, "error", err)
			return
		}
		if count == 3 && !ownerWarned[rule.OwnerID] {
			ownerWarned[rule.OwnerID] = true
			m.notifyOwnerProblem(ctx, rule.OwnerID, ownerPollProblemText)
		}
		return
	}
	if err := m.st.RecordPollSuccess(rule.ID, now, lastNew); err != nil {
		m.setLastErrorText(monitorErrorText(err, []model.Rule{rule}))
		slog.Error("не удалось записать успешный опрос", "rule_id", rule.ID, "error", err)
	} else if rule.ConsecutiveFailures >= 3 {
		m.notifyOwnerProblem(ctx, rule.OwnerID, ownerPollRecoveredText)
	}
	// Ошибку доставки уведомления фиксируем в last_error после успешного
	// опроса, чтобы она была видна в /status, но не сбрасывалась
	// RecordPollSuccess и не меняла backoff/предупреждения по ошибкам Kufar.
	if postErrorText != "" {
		if err := m.st.RecordRuleError(rule.ID, postErrorText, now); err != nil {
			slog.Error("не удалось записать ошибку уведомления", "rule_id", rule.ID, "error", err)
		}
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

// filterAdsByIDs оставляет объявления с указанными ID в исходном порядке.
func filterAdsByIDs(ads []kufar.Ad, ids []int64) []kufar.Ad {
	if len(ads) == 0 || len(ids) == 0 {
		return nil
	}
	wanted := make(map[int64]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	out := make([]kufar.Ad, 0, len(ids))
	for _, ad := range ads {
		if wanted[ad.ID] {
			out = append(out, ad)
		}
	}
	return out
}

// isDigitsOnly сообщает, состоит ли строка только из цифр (например, «500»).
func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// monitorErrorText убирает пользовательские фразы правил из текста ошибки,
// чтобы логи и last_error не содержали пользовательский ввод. Чисто цифровые
// короткие фразы не заменяются, чтобы не портить HTTP-коды вроде «HTTP 500».
func monitorErrorText(err error, rules []model.Rule) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	for _, rule := range rules {
		for _, query := range rule.Queries {
			query = strings.TrimSpace(query)
			if query == "" || isDigitsOnly(query) {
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
	m.mu.Unlock()

	if _, err := m.st.PruneSeen(now.Add(-seenRetention)); err != nil {
		m.setLastErrorText(err.Error())
		slog.Error("не удалось очистить старые seen", "error", err)
		return
	}
	m.mu.Lock()
	m.lastPrune = now
	m.mu.Unlock()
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
