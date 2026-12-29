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
	row := tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("⭐ "+label, fmt.Sprintf("fav:%d", a.ID)))
	if a.AccountID != "" {
		text := "Скрыть продавца"
		if strings.HasPrefix(label, "№") {
			text += " " + label
		}
		row = append(row, tgbotapi.NewInlineKeyboardButtonData(text, fmt.Sprintf("hide:%d", a.ID)))
	}
	return row
}

func (b *Bot) sendSearchResults(owner int64, r model.Rule, ads []kufar.Ad) error {
	if err := b.store.RememberAds(owner, ads, b.now()); err != nil {
		return err
	}
	keys := listActions(ads, 0)
	if keys == nil {
		keys = backKeyboard()
	} else {
		keys.InlineKeyboard = append(keys.InlineKeyboard, homeRow())
	}
	return b.sendText(owner, formatAdsList(r, ads), keys)
}

func listActions(ads []kufar.Ad, offset int) *tgbotapi.InlineKeyboardMarkup {
	var keys tgbotapi.InlineKeyboardMarkup
	for i, a := range ads {
		if a.ID > 0 {
			keys.InlineKeyboard = append(keys.InlineKeyboard, adActions(a, fmt.Sprintf("№%d", offset+i+1)))
		}
	}
	if len(keys.InlineKeyboard) == 0 {
		return nil
	}
	return &keys
}

func (b *Bot) sendFavorites(owner, before int64) error {
	ads, next, err := b.store.Favorites(owner, before)
	if err != nil {
		return err
	}
	if len(ads) == 0 {
		return b.sendText(owner, "В избранном пока нет объявлений. Нажмите ⭐ под лотом или в /show.", backKeyboard())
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
	keys.InlineKeyboard = append(keys.InlineKeyboard, homeRow())
	return b.sendText(owner, sb.String(), &keys)
}

func (b *Bot) libraryCallback(q *tgbotapi.CallbackQuery) (bool, error) {
	owner := q.From.ID
	for _, prefix := range []string{"fav:", "unfav:", "favorites:", "hide:", "restore:", "sellers:"} {
		if !strings.HasPrefix(q.Data, prefix) {
			continue
		}
		id, ok := ParseCallbackRuleID(q.Data, prefix)
		if !ok {
			return true, b.answerMalformedRuleCallback(q)
		}
		switch prefix {
		case "hide:":
			changed, err := b.store.BlockSeller(owner, id)
			if err != nil {
				return true, err
			}
			msg := "Продавец скрыт. Отменить можно в /blocked"
			if !changed {
				msg = "Продавец уже скрыт или лот недоступен"
			}
			return true, b.tg.AnswerCallback(q.ID, msg)
		case "restore:":
			if err := b.store.UnblockSeller(owner, id); err != nil {
				return true, err
			}
			return true, b.tg.AnswerCallback(q.ID, "Блокировка снята")
		case "sellers:":
			if err := b.tg.AnswerCallback(q.ID, ""); err != nil {
				return true, err
			}
			return true, b.sendSellers(owner, id)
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

func (b *Bot) sendSellers(owner, before int64) error {
	list, err := b.store.BlockedSellers(owner)
	if err != nil {
		return err
	}
	var keys tgbotapi.InlineKeyboardMarkup
	var sb strings.Builder
	sb.WriteString("<b>Скрытые продавцы</b>\nПоказаны объявления, по которым вы скрыли продавца.")
	var last int64
	for _, v := range list {
		if before > 0 && v.ID >= before {
			continue
		}
		if len(keys.InlineKeyboard) == 10 {
			keys.InlineKeyboard = append(keys.InlineKeyboard, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("Дальше", fmt.Sprintf("sellers:%d", last))))
			break
		}
		last = v.ID
		i := len(keys.InlineKeyboard) + 1
		fmt.Fprintf(&sb, "\n%d. %s", i, html.EscapeString(truncateRunes(v.Title, 90)))
		keys.InlineKeyboard = append(keys.InlineKeyboard, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("Вернуть продавца №%d", i), fmt.Sprintf("restore:%d", v.ID))))
	}
	if last == 0 {
		return b.sendText(owner, "Скрытых продавцов нет. Чтобы убрать лоты продавца из поиска, нажмите «Скрыть продавца» под объявлением.", backKeyboard())
	}
	keys.InlineKeyboard = append(keys.InlineKeyboard, homeRow())
	return b.sendText(owner, sb.String(), &keys)
}
