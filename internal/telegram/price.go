package telegram

import (
	"context"
	"errors"
	"fmt"
	"html"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/model"
	"kufar-bot/internal/rules"
)

const cbPriceDrop = "rule:drop:"
const dropHint = "Введите сумму в BYN (например, 10 или 2,50), целый процент от 1% до 99% или «выкл». Для отмены — /cancel."

func parseDrop(raw string) (model.PriceDrop, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "off" || s == "выкл" {
		return model.PriceDrop{}, true
	}
	if value, ok := strings.CutSuffix(s, "%"); ok {
		value = strings.TrimSpace(value)
		percent, err := strconv.ParseInt(value, 10, 64)
		return model.PriceDrop{Percent: percent}, allDigits(value) && err == nil && percent > 0 && percent < 100
	}
	value, err := parseBynToKopecks(strings.TrimSuffix(s, "byn"))
	return model.PriceDrop{Kopecks: value}, err == nil && value > 0
}

func dropLabel(d model.PriceDrop) string {
	if d.Percent > 0 {
		return fmt.Sprintf("от %d%%", d.Percent)
	}
	if d.Kopecks > 0 {
		return "от " + formatPrice(d.Kopecks)
	}
	return "выключено"
}

func priceSummary(previous, current int64) string {
	if previous > 0 {
		return "📉 " + formatPrice(previous) + " → " + formatPrice(current)
	}
	return formatPrice(current)
}

func (b *Bot) handleDropCommand(ctx context.Context, owner int64, args string) error {
	fields := strings.Fields(args)
	if len(fields) > 0 {
		if id, ok := ParseCallbackRuleID("id:"+fields[0], "id:"); ok {
			if len(fields) == 1 {
				return b.promptDrop(ctx, owner, id)
			}
			return b.saveDrop(ctx, owner, id, strings.Join(fields[1:], " "))
		}
	}
	return b.sendText(owner, "Укажите номер правила из /list. Например, /drop 7 10% или /drop 7 off.", nil)
}

func (b *Bot) promptDrop(ctx context.Context, owner, id int64) error {
	rule, err := b.ownedRule(ctx, owner, id)
	if errors.Is(err, rules.ErrNotFound) {
		return b.sendText(owner, "Правило не найдено.", nil)
	}
	if err != nil {
		return err
	}
	b.setDialog(owner, &dialogState{mode: dialogModeDrop, ruleID: id})
	text := fmt.Sprintf("<b>Снижение цены · %s</b>\nСейчас %s.\n\nСравниваю с ценой из последнего уведомления или первой известной ценой. Проверяю только лоты в текущей выдаче.\n\n%s", html.EscapeString(ruleDisplayName(rule)), dropLabel(rule.PriceDrop), dropHint)
	prefix := fmt.Sprintf("menu:drop:%d:", id)
	k := tgbotapi.NewInlineKeyboardMarkup(
		[]tgbotapi.InlineKeyboardButton{action("5%", prefix+"5%"), action("10%", prefix+"10%"), action("20%", prefix+"20%")},
		[]tgbotapi.InlineKeyboardButton{action("5 BYN", prefix+"5"), action("10 BYN", prefix+"10"), action("20 BYN", prefix+"20")},
		[]tgbotapi.InlineKeyboardButton{action("Выключить", prefix+"off")}, homeRow())
	return b.sendText(owner, text, &k)
}

func (b *Bot) saveDrop(ctx context.Context, owner, id int64, raw string) error {
	d, ok := parseDrop(raw)
	if !ok {
		return b.sendText(owner, dropHint, nil)
	}
	err := b.svc.SetPriceDrop(ctx, owner, id, d)
	if err != nil && !errors.Is(err, rules.ErrNotFound) {
		return err
	}
	b.takeDialog(owner, func(st *dialogState) bool { return st.mode == dialogModeDrop && st.ruleID == id })
	if err != nil {
		return b.sendText(owner, "Правило не найдено.", nil)
	}
	r, err := b.ownedRule(ctx, owner, id)
	if err != nil {
		return err
	}
	return b.sendText(owner, "Настройки сохранены.\n\n"+formatRuleCard(r), ruleKeyboard(r))
}
