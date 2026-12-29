package rules

import (
	"time"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

// Сравниваем только с подтверждёнными доставками того же пользователя.
// Если другое правило уже показало лот, запоминаем его цену и здесь.
func (m *Monitor) uniqueAds(rule model.Rule, ads []kufar.Ad, now time.Time) ([]kufar.Ad, error) {
	previous, err := m.st.OtherDeliveries(rule.OwnerID, rule.ID)
	if err != nil {
		return nil, err
	}
	var seen []model.SeenAd
	var send []kufar.Ad
	for _, ad := range ads {
		price, exists := previous[ad.ID]
		if !exists {
			send = append(send, ad)
			continue
		}
		if ad.PreviousPriceKopecks == 0 && priceDropped(rule.PriceDrop, price, ad.PriceKopecks) {
			ad.PreviousPriceKopecks = price
		}
		if ad.PreviousPriceKopecks > 0 && (price == 0 || ad.PriceKopecks < price) {
			send = append(send, ad)
			continue
		}
		seen = append(seen, model.SeenAd{AdID: ad.ID, ListedAt: ad.ListTime, ReferencePrice: price})
	}
	return send, m.st.MarkSeen(rule.ID, seen, now)
}
