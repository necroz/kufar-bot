package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/rules"
)

func dealLabel(a kufar.Ad) string {
	if a.DealMedian <= 0 {
		return ""
	}
	return fmt.Sprintf(" 🔥 Медиана %s · продавцов: %d", formatPrice(a.DealMedian), a.DealSellers)
}

func (b *Bot) handleDeals(ctx context.Context, owner int64, args string) error {
	id, ok := ParseCallbackRuleID("id:"+strings.TrimSpace(args), "id:")
	if !ok {
		return b.sendText(owner, "Укажите номер поиска из /list. Например, /deals 7.", nil)
	}
	r, err := b.ownedRule(ctx, owner, id)
	if errors.Is(err, rules.ErrNotFound) {
		return b.sendText(owner, "Правило не найдено.", nil)
	}
	if err != nil {
		return err
	}
	ads, err := b.svc.Deals(ctx, owner, id)
	if err != nil {
		return b.sendText(owner, "Не удалось получить объявления. Попробуйте позже.", nil)
	}
	if len(ads) == 0 {
		return b.sendText(owner, "Пока нет лотов на 20% дешевле медианы или недостаточно похожих объявлений от разных продавцов.", backKeyboard())
	}
	return b.sendSearchResults(owner, r, ads)
}
