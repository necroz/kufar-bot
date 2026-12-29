package rules

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/store"
)

// ErrNotFound возвращается для несуществующего или чужого правила.
var ErrNotFound = errors.New("rules: правило не найдено")

// ErrQuotaExceeded возвращается, когда у владельца уже достигнут лимит правил.
var ErrQuotaExceeded = errors.New("rules: превышен лимит правил")

const (
	// defaultMaxRulesPerUser — лимит правил на пользователя, если он не задан.
	defaultMaxRulesPerUser = 3
	// showSortOrder — сортировка разового поиска: сначала самые дешёвые.
	showSortOrder = "prc.a"
	// maxShowPages — максимальное число страниц на одну фразу в Show.
	maxShowPages = 3
	// maxShowResults — максимальное число объявлений в выдаче Show.
	maxShowResults = 10
)

// Searcher — источник объявлений и категорий Kufar.
type Searcher interface {
	Search(ctx context.Context, req kufar.SearchRequest) (kufar.SearchResponse, error)
	Categories(ctx context.Context) ([]kufar.Category, error)
}

// Publisher — получатель событий правил для MQTT/Home Assistant.
type Publisher interface {
	PublishDiscovery(rule model.Rule)
	PublishEnabled(rule model.Rule)
	PublishRuleState(rule model.Rule, state model.RuleState)
	PublishNewAd(rule model.Rule, ad kufar.Ad)
	RemoveRule(rule model.Rule)
}

// Service — прикладной сервис управления правилами и разового поиска.
type Service struct {
	st     *store.Store
	kc     Searcher
	limits config.Limits
	pub    Publisher
	now    func() time.Time
}

// ServiceOption настраивает Service при создании.
type ServiceOption func(*Service)

// WithServiceClock заменяет часы сервиса (для тестов).
func WithServiceClock(now func() time.Time) ServiceOption {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// NewService создаёт сервис правил с проверкой владельца и квотами.
func NewService(st *store.Store, kc Searcher, limits config.Limits, pub Publisher, opts ...ServiceOption) *Service {
	s := &Service{
		st:     st,
		kc:     kc,
		limits: limits,
		pub:    pub,
		now:    time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// maxRulesPerUser возвращает действующий лимит правил владельца.
func (s *Service) maxRulesPerUser() int {
	if s.limits.MaxRulesPerUser <= 0 {
		return defaultMaxRulesPerUser
	}
	return s.limits.MaxRulesPerUser
}

// ownedRule загружает правило и проверяет, что оно принадлежит ownerID.
// Чужое и несуществующее правило неразличимы для вызывающего.
func (s *Service) ownedRule(ownerID, ruleID int64) (model.Rule, error) {
	r, ok, err := s.st.GetRule(ruleID)
	if err != nil {
		return model.Rule{}, err
	}
	if !ok || r.OwnerID != ownerID {
		return model.Rule{}, ErrNotFound
	}
	return r, nil
}

// CreateRule проверяет и сохраняет правило владельца, выставляя baseline_at
// на текущее время. OwnerID переданной структуры игнорируется.
func (s *Service) CreateRule(ctx context.Context, ownerID int64, r model.Rule) (model.Rule, error) {
	if err := ctx.Err(); err != nil {
		return model.Rule{}, err
	}
	if err := ValidateRule(r, s.limits); err != nil {
		return model.Rule{}, err
	}
	existing, err := s.st.ListRulesByOwner(ownerID)
	if err != nil {
		return model.Rule{}, err
	}
	if len(existing) >= s.maxRulesPerUser() {
		return model.Rule{}, ErrQuotaExceeded
	}

	now := s.now()
	r.ID = 0
	r.OwnerID = ownerID
	r.BaselineAt = now
	r.LastPollAt = nil
	r.LastSuccessAt = nil
	r.LastNewAt = nil
	r.LastError = ""
	r.ConsecutiveFailures = 0
	r.CreatedAt = now
	r.UpdatedAt = now
	id, err := s.st.CreateRule(r)
	if err != nil {
		return model.Rule{}, err
	}
	r.ID = id
	if s.pub != nil {
		s.pub.PublishDiscovery(r)
	}
	return r, nil
}

// ListRules возвращает правила только указанного владельца.
func (s *Service) ListRules(ctx context.Context, ownerID int64) ([]model.Rule, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.st.ListRulesByOwner(ownerID)
}

// GetRule возвращает правило владельца; чужое правило даёт ErrNotFound.
func (s *Service) GetRule(ctx context.Context, ownerID, ruleID int64) (model.Rule, error) {
	if err := ctx.Err(); err != nil {
		return model.Rule{}, err
	}
	return s.ownedRule(ownerID, ruleID)
}

// UpdateRule обновляет критерии правила, сбрасывает baseline_at и seen,
// затем публикует discovery. Чужое правило даёт ErrNotFound.
func (s *Service) UpdateRule(ctx context.Context, ownerID int64, r model.Rule) (model.Rule, error) {
	if err := ctx.Err(); err != nil {
		return model.Rule{}, err
	}
	existing, err := s.ownedRule(ownerID, r.ID)
	if err != nil {
		return model.Rule{}, err
	}
	if err := ValidateRule(r, s.limits); err != nil {
		return model.Rule{}, err
	}

	now := s.now()
	r.ID = existing.ID
	r.OwnerID = ownerID
	if err := s.st.UpdateRuleCriteria(r, now); err != nil {
		return model.Rule{}, err
	}
	updated, ok, err := s.st.GetRule(r.ID)
	if err != nil {
		return model.Rule{}, err
	}
	if !ok {
		return model.Rule{}, ErrNotFound
	}
	if s.pub != nil {
		s.pub.PublishDiscovery(updated)
	}
	return updated, nil
}

// SetEnabled включает или выключает правило владельца.
func (s *Service) SetEnabled(ctx context.Context, ownerID, ruleID int64, enabled bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rule, err := s.ownedRule(ownerID, ruleID)
	if err != nil {
		return err
	}
	if err := s.st.SetRuleEnabled(ruleID, enabled, s.now()); err != nil {
		return err
	}
	rule.Enabled = enabled
	if s.pub != nil {
		s.pub.PublishEnabled(rule)
	}
	return nil
}

// DeleteRule удаляет правило владельца и сообщает publisher об удалении.
func (s *Service) DeleteRule(ctx context.Context, ownerID, ruleID int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rule, err := s.ownedRule(ownerID, ruleID)
	if err != nil {
		return err
	}
	if err := s.st.DeleteRule(ruleID); err != nil {
		return err
	}
	if s.pub != nil {
		s.pub.RemoveRule(rule)
	}
	return nil
}

// DeleteUser удаляет данные владельца (правила, seen, пользователя) и
// сообщает publisher об удалении каждого его правила.
func (s *Service) DeleteUser(ctx context.Context, ownerID int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rules, err := s.st.ListRulesByOwner(ownerID)
	if err != nil {
		return err
	}
	if err := s.st.DeleteUser(ownerID); err != nil {
		return err
	}
	if s.pub != nil {
		for _, rule := range rules {
			s.pub.RemoveRule(rule)
		}
	}
	return nil
}

// Show выполняет разовый поиск по фразам правила: до maxShowPages страниц
// (size 50, sort prc.a) на фразу, дедупликация по Ad.ID, фильтр Matches,
// сортировка по цене и не больше maxShowResults результатов. Seen не меняется.
func (s *Service) Show(ctx context.Context, ownerID, ruleID int64) ([]kufar.Ad, error) {
	return s.search(ctx, ownerID, ruleID, false)
}

// Deals отбирает выгодные предложения до ограничения выдачи десятью лотами.
func (s *Service) Deals(ctx context.Context, ownerID, ruleID int64) ([]kufar.Ad, error) {
	return s.search(ctx, ownerID, ruleID, true)
}

func (s *Service) search(ctx context.Context, ownerID, ruleID int64, dealsOnly bool) ([]kufar.Ad, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rule, err := s.ownedRule(ownerID, ruleID)
	if err != nil {
		return nil, err
	}
	if s.kc == nil {
		return nil, errors.New("rules: поисковый клиент не настроен")
	}

	seen := make(map[int64]bool)
	var matched []kufar.Ad
	for _, query := range rule.Queries {
		cursor := ""
		for page := 0; page < maxShowPages; page++ {
			req := BuildSearchRequest(rule, query, showSortOrder, cursor)
			resp, err := s.kc.Search(ctx, req)
			if err != nil {
				return nil, fmt.Errorf("rules: поиск: %w", err)
			}
			for _, ad := range resp.Ads {
				if seen[ad.ID] {
					continue
				}
				seen[ad.ID] = true
				if Matches(rule, ad) {
					matched = append(matched, ad)
				}
			}
			if resp.NextCursor == "" {
				break
			}
			cursor = resp.NextCursor
		}
	}

	matched, err = visibleAds(s.st, ownerID, matched)
	if err != nil {
		return nil, err
	}
	markDeals(matched)
	if dealsOnly {
		deals := matched[:0]
		for _, ad := range matched {
			if ad.DealMedian > 0 {
				deals = append(deals, ad)
			}
		}
		matched = deals
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].PriceKopecks == matched[j].PriceKopecks {
			return matched[i].ID < matched[j].ID
		}
		return matched[i].PriceKopecks < matched[j].PriceKopecks
	})
	if len(matched) > maxShowResults {
		matched = matched[:maxShowResults]
	}
	return matched, nil
}

// Categories возвращает справочник категорий Kufar.
func (s *Service) Categories(ctx context.Context) ([]kufar.Category, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.kc == nil {
		return nil, errors.New("rules: поисковый клиент не настроен")
	}
	return s.kc.Categories(ctx)
}

// History выдаёт последние доставленные объявления и курсор следующей страницы.
func (s *Service) History(ctx context.Context, ownerID, ruleID, before int64) (model.Rule, []model.Delivery, int64, error) {
	const pageSize = 10
	r, err := s.GetRule(ctx, ownerID, ruleID)
	if err != nil {
		return model.Rule{}, nil, 0, err
	}
	if before == 0 {
		before = math.MaxInt64
	}
	page, err := s.st.Deliveries(ownerID, ruleID, before, pageSize+1)
	if err != nil {
		return model.Rule{}, nil, 0, err
	}
	if len(page) > pageSize {
		return r, page[:pageSize], page[pageSize-1].Cursor, nil
	}
	return r, page, 0, nil
}
