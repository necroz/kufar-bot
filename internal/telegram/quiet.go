package telegram

import (
	"fmt"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/store"
)

func quietLabel(q store.QuietHours) string {
	if q.Start == q.End {
		return "выключены"
	}
	return fmt.Sprintf("%02d:%02d–%02d:%02d по Минску", q.Start/60, q.Start%60, q.End/60, q.End%60)
}

func (b *Bot) quietCommand(owner int64, args string) error {
	const hint = "Например, /quiet 23:00 08:00 по Минску. Отключить — /quiet off."
	fields := strings.Fields(args)
	var q store.QuietHours
	switch {
	case len(fields) == 0:
		current, err := b.store.Quiet(owner)
		if err != nil {
			return err
		}
		k := tgbotapi.NewInlineKeyboardMarkup(
			[]tgbotapi.InlineKeyboardButton{action("22:00 – 07:00", "menu:quiet:22:00 07:00"), action("23:00 – 08:00", "menu:quiet:23:00 08:00")},
			[]tgbotapi.InlineKeyboardButton{action("Своё время", "menu:quiet:custom"), action("Выключить", "menu:quiet:off")}, homeRow())
		return b.sendText(owner, "<b>🌙 Тихие часы</b>\nСейчас "+quietLabel(current)+".\n\nПоиск продолжится, а лоты пришлю после паузы. Выберите время по Минску.", &k)
	case len(fields) == 1 && (strings.EqualFold(fields[0], "off") || fields[0] == "выкл"):
	case len(fields) == 2:
		start, err1 := time.Parse("15:04", fields[0])
		end, err2 := time.Parse("15:04", fields[1])
		if err1 != nil || err2 != nil || start.Equal(end) {
			return b.sendText(owner, hint, nil)
		}
		q.Start = start.Hour()*60 + start.Minute()
		q.End = end.Hour()*60 + end.Minute()
	default:
		return b.sendText(owner, hint, nil)
	}
	if err := b.store.SetQuiet(owner, q); err != nil {
		return err
	}
	b.takeDialog(owner, func(st *dialogState) bool { return st.mode == dialogModeQuiet })
	return b.sendText(owner, "Тихие часы: "+quietLabel(q)+".", backKeyboard())
}
