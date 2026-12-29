package rules

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

// ErrValidation — базовая ошибка проверки параметров правила.
var ErrValidation = errors.New("rule validation failed")

const (
	// maxRuleIntervalSeconds — верхняя граница интервала опроса правила (6 часов).
	maxRuleIntervalSeconds = 6 * 60 * 60

	// Значения по умолчанию, если поле Limits не заполнено.
	defaultMaxQueriesPerRule  = 3
	defaultMaxKeywordsPerList = 20
	defaultMaxKeywordLength   = 50
	defaultMaxQueryLength     = 100
	defaultMaxNameLength      = 64
	defaultMinIntervalSeconds = 1800
)

// resolvedLimits подставляет значения по умолчанию для незаполненных полей
// лимитов (нулевые или отрицательные значения считаются незаданными).
func resolvedLimits(limits config.Limits) config.Limits {
	if limits.MaxQueriesPerRule <= 0 {
		limits.MaxQueriesPerRule = defaultMaxQueriesPerRule
	}
	if limits.MaxKeywordsPerList <= 0 {
		limits.MaxKeywordsPerList = defaultMaxKeywordsPerList
	}
	if limits.MaxKeywordLength <= 0 {
		limits.MaxKeywordLength = defaultMaxKeywordLength
	}
	if limits.MaxQueryLength <= 0 {
		limits.MaxQueryLength = defaultMaxQueryLength
	}
	if limits.MaxNameLength <= 0 {
		limits.MaxNameLength = defaultMaxNameLength
	}
	if limits.MinIntervalSeconds <= 0 {
		limits.MinIntervalSeconds = defaultMinIntervalSeconds
	}
	return limits
}

// ValidateRule проверяет правило на соответствие лимитам конфигурации и
// справочникам Kufar. Все возвращаемые ошибки оборачивают ErrValidation.
func ValidateRule(r model.Rule, limits config.Limits) error {
	limits = resolvedLimits(limits)
	if !r.PriceDrop.Valid() {
		return fmt.Errorf("%w: некорректный порог снижения цены", ErrValidation)
	}

	if len(r.Queries) == 0 {
		return fmt.Errorf("%w: нужна хотя бы одна поисковая фраза", ErrValidation)
	}
	if len(r.Queries) > limits.MaxQueriesPerRule {
		return fmt.Errorf("%w: поисковых фраз %d, допустимо не больше %d", ErrValidation, len(r.Queries), limits.MaxQueriesPerRule)
	}
	for i, query := range r.Queries {
		trimmed := strings.TrimSpace(query)
		if trimmed == "" {
			return fmt.Errorf("%w: поисковая фраза №%d пуста", ErrValidation, i+1)
		}
		if utf8.RuneCountInString(trimmed) > limits.MaxQueryLength {
			return fmt.Errorf("%w: поисковая фраза №%d длиннее %d символов", ErrValidation, i+1, limits.MaxQueryLength)
		}
	}

	if err := validateKeywordList("include_any", r.IncludeAny, limits); err != nil {
		return err
	}
	if err := validateKeywordList("exclude_any", r.ExcludeAny, limits); err != nil {
		return err
	}

	if utf8.RuneCountInString(strings.TrimSpace(r.Name)) > limits.MaxNameLength {
		return fmt.Errorf("%w: имя правила длиннее %d символов", ErrValidation, limits.MaxNameLength)
	}

	switch r.MatchIn {
	case "", "title_body", "title":
	default:
		return fmt.Errorf("%w: неизвестное значение match_in", ErrValidation)
	}
	switch r.Condition {
	case "", "used", "new":
	default:
		return fmt.Errorf("%w: неизвестное значение condition", ErrValidation)
	}
	switch r.Seller {
	case "", "private", "company":
	default:
		return fmt.Errorf("%w: неизвестное значение seller", ErrValidation)
	}

	if r.IntervalSeconds < limits.MinIntervalSeconds || r.IntervalSeconds > maxRuleIntervalSeconds {
		return fmt.Errorf("%w: интервал должен быть от %d до %d секунд (от 30 минут до 6 часов)", ErrValidation, limits.MinIntervalSeconds, maxRuleIntervalSeconds)
	}

	if r.Region != nil {
		if _, ok := kufar.RegionByID(*r.Region); !ok {
			return fmt.Errorf("%w: неизвестный регион %d", ErrValidation, *r.Region)
		}
	}
	if len(r.Areas) > 0 {
		if r.Region == nil {
			return fmt.Errorf("%w: районы/города требуют указания региона", ErrValidation)
		}
		for _, areaID := range r.Areas {
			if _, ok := kufar.AreaByID(*r.Region, areaID); !ok {
				return fmt.Errorf("%w: район %d не относится к региону %d", ErrValidation, areaID, *r.Region)
			}
		}
	}

	if r.PriceMinKopecks != nil && *r.PriceMinKopecks < 0 {
		return fmt.Errorf("%w: минимальная цена не может быть отрицательной", ErrValidation)
	}
	if r.PriceMaxKopecks != nil && *r.PriceMaxKopecks < 0 {
		return fmt.Errorf("%w: максимальная цена не может быть отрицательной", ErrValidation)
	}
	if r.PriceMinKopecks != nil && r.PriceMaxKopecks != nil && *r.PriceMinKopecks > *r.PriceMaxKopecks {
		return fmt.Errorf("%w: минимальная цена больше максимальной", ErrValidation)
	}

	return nil
}

// validateKeywordList проверяет список слов include/exclude: количество,
// непустоту и длину каждого слова.
func validateKeywordList(field string, keywords []string, limits config.Limits) error {
	if len(keywords) > limits.MaxKeywordsPerList {
		return fmt.Errorf("%w: %s содержит %d слов, допустимо не больше %d", ErrValidation, field, len(keywords), limits.MaxKeywordsPerList)
	}
	for i, keyword := range keywords {
		trimmed := strings.TrimSpace(keyword)
		if trimmed == "" {
			return fmt.Errorf("%w: %s: слово №%d пусто", ErrValidation, field, i+1)
		}
		if utf8.RuneCountInString(trimmed) > limits.MaxKeywordLength {
			return fmt.Errorf("%w: %s: слово №%d длиннее %d символов", ErrValidation, field, i+1, limits.MaxKeywordLength)
		}
	}
	return nil
}
