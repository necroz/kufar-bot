package rules

import (
	"context"

	"kufar-bot/internal/model"
)

// SetPriceDrop меняет порог отдельно от критериев поиска и не сбрасывает seen.
func (s *Service) SetPriceDrop(ctx context.Context, ownerID, ruleID int64, drop model.PriceDrop) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !drop.Valid() {
		return ErrValidation
	}
	ok, err := s.st.SetPriceDrop(ownerID, ruleID, drop, s.now())
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// Сравниваем целые копейки. Процентный порог округляем вверх, разбирая
// цену на сотни и остаток, чтобы не переполнять int64.
func priceDropped(drop model.PriceDrop, previous, current int64) bool {
	if !drop.Enabled() || !drop.Valid() || current <= 0 || current >= previous {
		return false
	}
	threshold := drop.Kopecks
	if p := drop.Percent; p > 0 {
		threshold = previous/100*p + (previous%100*p+99)/100
	}
	return previous-current >= threshold
}
