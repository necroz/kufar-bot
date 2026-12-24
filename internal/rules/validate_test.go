package rules

import (
	"errors"
	"strings"
	"testing"

	"kufar-bot/internal/config"
	"kufar-bot/internal/model"
)

func testLimits() config.Limits {
	return config.Limits{
		MaxRulesPerUser:        3,
		DefaultIntervalSeconds: 120,
		MinIntervalSeconds:     60,
		MaxQueriesPerRule:      3,
		MaxKeywordsPerList:     20,
		MaxKeywordLength:       50,
		MaxQueryLength:         100,
		MaxNameLength:          64,
		MaxPagesPerQuery:       2,
	}
}

func validRule() model.Rule {
	return model.Rule{
		Name:            "Keenetic до 300",
		Queries:         []string{"Keenetic"},
		IncludeAny:      []string{"1010", "1810"},
		ExcludeAny:      []string{"коробка"},
		MatchIn:         "title_body",
		Category:        "123",
		Condition:       "used",
		Seller:          "private",
		Region:          intPtr(2),
		Areas:           []int{5, 6},
		PriceMinKopecks: int64Ptr(10000),
		PriceMaxKopecks: int64Ptr(30000),
		IntervalSeconds: 120,
	}
}

func TestValidateRuleAcceptsValid(t *testing.T) {
	if err := ValidateRule(validRule(), testLimits()); err != nil {
		t.Fatalf("валидное правило отклонено: %v", err)
	}

	t.Run("минимальные поля и границы интервала", func(t *testing.T) {
		r := model.Rule{Queries: []string{"Keenetic"}, IntervalSeconds: 60}
		if err := ValidateRule(r, testLimits()); err != nil {
			t.Fatalf("минимальное правило отклонено: %v", err)
		}
		r.IntervalSeconds = 21600
		if err := ValidateRule(r, testLimits()); err != nil {
			t.Fatalf("интервал 21600 (6 ч) отклонён: %v", err)
		}
	})

	t.Run("условия и продавцы по умолчанию", func(t *testing.T) {
		r := validRule()
		r.MatchIn = ""
		r.Condition = ""
		r.Seller = ""
		r.Areas = nil
		r.Region = nil
		r.PriceMinKopecks = nil
		r.PriceMaxKopecks = nil
		if err := ValidateRule(r, testLimits()); err != nil {
			t.Fatalf("пустые необязательные фильтры отклонены: %v", err)
		}
	})

	t.Run("длины считаются в рунах", func(t *testing.T) {
		r := model.Rule{
			Name:            strings.Repeat("я", 64),
			Queries:         []string{strings.Repeat("я", 100)},
			IncludeAny:      []string{strings.Repeat("я", 50)},
			IntervalSeconds: 120,
		}
		if err := ValidateRule(r, testLimits()); err != nil {
			t.Fatalf("кириллица в пределах лимита отклонена: %v", err)
		}
	})
}

func TestValidateRuleRejectsBadInput(t *testing.T) {
	cases := map[string]func(*model.Rule){
		"пустые queries":        func(r *model.Rule) { r.Queries = nil },
		"пустой массив queries": func(r *model.Rule) { r.Queries = []string{} },
		"пустая фраза":          func(r *model.Rule) { r.Queries = []string{"   "} },
		"больше 3 фраз":         func(r *model.Rule) { r.Queries = []string{"a", "b", "c", "d"} },
		"фраза длиннее 100":     func(r *model.Rule) { r.Queries = []string{strings.Repeat("a", 101)} },
		"слов больше 20": func(r *model.Rule) {
			words := make([]string, 21)
			for i := range words {
				words[i] = "w"
			}
			r.IncludeAny = words
		},
		"исключений больше 20": func(r *model.Rule) {
			words := make([]string, 21)
			for i := range words {
				words[i] = "w"
			}
			r.ExcludeAny = words
		},
		"пустое слово include":  func(r *model.Rule) { r.IncludeAny = []string{"1010", "  "} },
		"пустое слово exclude":  func(r *model.Rule) { r.ExcludeAny = []string{""} },
		"слово длиннее 50":      func(r *model.Rule) { r.IncludeAny = []string{strings.Repeat("a", 51)} },
		"исключение длиннее 50": func(r *model.Rule) { r.ExcludeAny = []string{strings.Repeat("a", 51)} },
		"интервал 59":           func(r *model.Rule) { r.IntervalSeconds = 59 },
		"интервал 21601":        func(r *model.Rule) { r.IntervalSeconds = 21601 },
		"интервал 0":            func(r *model.Rule) { r.IntervalSeconds = 0 },
		"цена min больше max":   func(r *model.Rule) { r.PriceMinKopecks = int64Ptr(40000) },
		"отрицательная цена":    func(r *model.Rule) { r.PriceMinKopecks = int64Ptr(-1) },
		"areas без region":      func(r *model.Rule) { r.Region = nil },
		"чужой area":            func(r *model.Rule) { r.Areas = []int{5, 1} },
		"неизвестный region":    func(r *model.Rule) { r.Region = intPtr(999); r.Areas = nil },
		"condition bogus":       func(r *model.Rule) { r.Condition = "bogus" },
		"seller bogus":          func(r *model.Rule) { r.Seller = "bogus" },
		"match_in bogus":        func(r *model.Rule) { r.MatchIn = "body" },
		"имя длиннее 64":        func(r *model.Rule) { r.Name = strings.Repeat("я", 65) },
	}

	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r := validRule()
			mutate(&r)
			err := ValidateRule(r, testLimits())
			if err == nil {
				t.Fatal("ожидалась ошибка валидации")
			}
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("ошибка не оборачивает ErrValidation: %v", err)
			}
		})
	}
}
