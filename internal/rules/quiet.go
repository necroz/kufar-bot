package rules

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

func (m *Monitor) deliver(ctx context.Context, rule model.Rule, pending []kufar.Ad, now time.Time) ([]kufar.Ad, string) {
	if len(pending) == 0 {
		return nil, ""
	}
	pending, err := m.uniqueAds(rule, pending, now)
	if err != nil {
		return nil, err.Error()
	}
	if len(pending) == 0 {
		return nil, ""
	}
	q, err := m.st.Quiet(rule.OwnerID)
	if err != nil {
		return nil, err.Error()
	}
	if q.Active(now) {
		if err := m.st.DeferAds(rule.ID, pending); err != nil {
			return nil, err.Error()
		}
		return nil, ""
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

	return publishedNewAds, postErrorText
}

func (m *Monitor) flushPending(ctx context.Context, now time.Time) error {
	if m.n == nil {
		return nil
	}
	ids, err := m.st.ReadyRules(now)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		rule, ok, err := m.st.GetRule(id)
		if err != nil {
			return err
		}
		if !ok || !rule.Enabled {
			continue
		}
		ads, err := m.st.Pending(id, now)
		if err != nil {
			return err
		}
		allowed, err := visibleAds(m.st, rule.OwnerID, ads)
		if err != nil {
			return err
		}
		keep := make(map[int64]bool)
		var pending []kufar.Ad
		for _, ad := range allowed {
			if ad.PreviousPriceKopecks != 0 && !priceDropped(rule.PriceDrop, ad.PreviousPriceKopecks, ad.PriceKopecks) {
				continue
			}
			keep[ad.ID] = true
			pending = append(pending, ad)
		}
		for _, ad := range ads {
			if !keep[ad.ID] {
				if err := m.st.DropPending(id, ad.ID); err != nil {
					return err
				}
			}
		}
		delivered, msg := m.deliver(ctx, rule, pending, now)
		if msg != "" {
			if err := m.st.RetryPending(id, now.Add(5*time.Minute)); err != nil {
				return err
			}
			if err := m.st.RecordRuleError(id, msg, now); err != nil {
				return err
			}
		}
		if len(delivered) > 0 {
			if err := m.st.RecordDeferredNew(id, now); err != nil {
				return err
			}
			if m.pub != nil {
				for _, ad := range delivered {
					m.pub.PublishNewAd(rule, ad)
				}
			}
		}
	}
	return nil
}
