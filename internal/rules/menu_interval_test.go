package rules

import (
	"errors"
	"testing"
	"time"

	"kufar-bot/internal/config"
	"kufar-bot/internal/model"
)

func TestValidateRuleIntervalBounds(t *testing.T) {
	lim := config.Limits{
		MaxQueriesPerRule:      3,
		MaxKeywordsPerList:     20,
		MaxKeywordLength:       50,
		MaxQueryLength:         100,
		MaxNameLength:          64,
		MinIntervalSeconds:     1800,
		DefaultIntervalSeconds: 3600,
	}
	for _, sec := range []int{1800, 3600, 21600} {
		r := model.Rule{Queries: []string{"Keenetic"}, IntervalSeconds: sec}
		if err := ValidateRule(r, lim); err != nil {
			t.Fatalf("интервал %d отклонён: %v", sec, err)
		}
	}
	for _, sec := range []int{60, 1799, 21601} {
		r := model.Rule{Queries: []string{"Keenetic"}, IntervalSeconds: sec}
		if err := ValidateRule(r, lim); !errors.Is(err, ErrValidation) {
			t.Fatalf("интервал %d: ошибка=%v, ожидалась ErrValidation", sec, err)
		}
	}
}

func TestNextPollDelayClampsToMinimumInterval(t *testing.T) {
	lim := config.Limits{MinIntervalSeconds: 1800, DefaultIntervalSeconds: 3600}
	if got := NextPollDelay(model.Rule{IntervalSeconds: 120}, lim); got != 1800*time.Second {
		t.Fatalf("NextPollDelay(120) = %v, ожидалось 30m (минимум)", got)
	}
	if got := NextPollDelay(model.Rule{IntervalSeconds: 0}, lim); got != 3600*time.Second {
		t.Fatalf("NextPollDelay(default) = %v, ожидалось 1h", got)
	}
	if got := NextPollDelay(model.Rule{IntervalSeconds: 7200}, lim); got != 7200*time.Second {
		t.Fatalf("NextPollDelay(7200) = %v, ожидалось 2h", got)
	}
}
