package telegram

import (
	"fmt"
	"html"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

func adActions(a kufar.Ad, label string) []tgbotapi.InlineKeyboardButton {
	return tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("⭐ "+label, fmt.Sprintf("fav:%d", a.ID)))
}

func (b *Bot) sendSearchResults(owner int64, r model.Rule, ads []kufar.Ad) error {
	if err := b.store.RememberAds(owner, ads, b.now()); err != nil {
		return err
	}
	var keys tgbotapi.InlineKeyboardMarkup
	for i, a := range ads {
		if a.ID > 0 {
			keys.InlineKeyboard = append(keys.InlineKeyboard, adActions(a, fmt.Sprintf("№%d", i+1)))
		}
	}
	if len(keys.InlineKeyboard) == 0 {
		return b.sendText(owner, formatAdsList(r, ads), nil)
	}
	return b.sendText(owner, formatAdsList(r, ads), &keys)
}

func (b *Bot) sendFavorites(owner, before int64) error {
	ads, next, err := b.store.Favorites(owner, before)
	if err != nil {
		return err
	}
	if len(ads) == 0 {
		return b.sendText(owner, "В избранном пока нет объявлений. Нажмите ⭐ под лотом или в /show.", nil)
	}
	var sb strings.Builder
	sb.WriteString("<b>⭐ Избранное</b>")
	var keys tgbotapi.InlineKeyboardMarkup
	for i, a := range ads {
		title := html.EscapeString(truncateRunes(a.Subject, 120))
		if title == "" {
			title = "Без названия"
		}
		if a.URL != "" {
			title = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(a.URL), title)
		}
		fmt.Fprintf(&sb, "\n\n%d. %s — %s", i+1, title, formatPrice(a.PriceKopecks))
		keys.InlineKeyboard = append(keys.InlineKeyboard, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("Убрать №%d", i+1), fmt.Sprintf("unfav:%d", a.ID))))
	}
	if next > 0 {
		keys.InlineKeyboard = append(keys.InlineKeyboard, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("Дальше", fmt.Sprintf("favorites:%d", next))))
	}
	return b.sendText(owner, sb.String(), &keys)
}

func (b *Bot) libraryCallback(q *tgbotapi.CallbackQuery) (bool, error) {
	owner := q.From.ID
	for _, prefix := range []string{"fav:", "unfav:", "favorites:"} {
		if !strings.HasPrefix(q.Data, prefix) {
			continue
		}
		id, ok := ParseCallbackRuleID(q.Data, prefix)
		if !ok {
			return true, b.answerMalformedRuleCallback(q)
		}
		if prefix == "favorites:" {
			if err := b.tg.AnswerCallback(q.ID, ""); err != nil {
				return true, err
			}
			return true, b.sendFavorites(owner, id)
		}
		saved, err := b.store.Favorite(owner, id, prefix == "fav:")
		if err != nil {
			return true, err
		}
		msg := "Добавлено в избранное"
		if prefix == "unfav:" {
			msg = "Убрано из избранного"
		}
		if !saved {
			msg = "Объявление недоступно"
		}
		return true, b.tg.AnswerCallback(q.ID, msg)
	}
	return false, nil
}
