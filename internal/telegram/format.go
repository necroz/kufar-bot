package telegram

import (
	"fmt"
	"html"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

var (
	minskOnce sync.Once
	minskLoc  *time.Location
)

// minskLocation возвращает часовой пояс Europe/Minsk, а при отсутствии
// tzdata в окружении — фиксированный UTC+3.
func minskLocation() *time.Location {
	minskOnce.Do(func() {
		loc, err := time.LoadLocation("Europe/Minsk")
		if err != nil || loc == nil {
			loc = time.FixedZone("UTC+3", 3*60*60)
		}
		minskLoc = loc
	})
	return minskLoc
}

// formatTime переводит время в пояс Минска для сообщений Telegram.
func formatTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.In(minskLocation()).Format("02.01.2006 15:04")
}

// formatPrice форматирует цену из копеек в BYN: 25000 -> "250 BYN".
func formatPrice(kopecks int64) string {
	if kopecks < 0 {
		kopecks = -kopecks
	}
	byn := kopecks / 100
	rest := kopecks % 100
	if rest == 0 {
		return fmt.Sprintf("%d BYN", byn)
	}
	return fmt.Sprintf("%d.%02d BYN", byn, rest)
}

// formatIntervalDuration показывает интервал проверки в понятных единицах.
func formatIntervalDuration(seconds int) string {
	if seconds <= 0 {
		return "—"
	}
	if seconds%3600 == 0 {
		return fmt.Sprintf("%d ч", seconds/3600)
	}
	if seconds%60 == 0 {
		return fmt.Sprintf("%d мин", seconds/60)
	}
	return fmt.Sprintf("%d сек", seconds)
}

// ruleDisplayName возвращает неэкранированное отображаемое имя правила.
func ruleDisplayName(r model.Rule) string {
	name := strings.TrimSpace(r.Name)
	if name != "" {
		return name
	}
	if len(r.Queries) > 0 {
		if q := strings.TrimSpace(r.Queries[0]); q != "" {
			return q
		}
	}
	return fmt.Sprintf("Правило #%d", r.ID)
}

// formatRuleCard собирает HTML-карточку правила для /list и ответов на кнопки.
func formatRuleCard(r model.Rule) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "<b>%s</b> (#%d)\n", html.EscapeString(ruleDisplayName(r)), r.ID)
	sb.WriteString("Статус: ")
	if r.Enabled {
		sb.WriteString("активно")
	} else {
		sb.WriteString("на паузе")
	}

	if queries := trimmedList(r.Queries); len(queries) > 0 {
		sb.WriteString("\nЗапрос: ")
		sb.WriteString(html.EscapeString(strings.Join(queries, ", ")))
	}
	if values := trimmedList(r.IncludeAny); len(values) > 0 {
		sb.WriteString("\nЛюбое из: ")
		sb.WriteString(html.EscapeString(strings.Join(values, ", ")))
	}
	if values := trimmedList(r.ExcludeAny); len(values) > 0 {
		sb.WriteString("\nИсключить: ")
		sb.WriteString(html.EscapeString(strings.Join(values, ", ")))
	}
	if r.PriceMinKopecks != nil || r.PriceMaxKopecks != nil {
		sb.WriteString("\nЦена: ")
		switch {
		case r.PriceMinKopecks != nil && r.PriceMaxKopecks != nil:
			fmt.Fprintf(&sb, "от %s до %s", formatPrice(*r.PriceMinKopecks), formatPrice(*r.PriceMaxKopecks))
		case r.PriceMinKopecks != nil:
			fmt.Fprintf(&sb, "от %s", formatPrice(*r.PriceMinKopecks))
		default:
			fmt.Fprintf(&sb, "до %s", formatPrice(*r.PriceMaxKopecks))
		}
	}
	fmt.Fprintf(&sb, "\nСнижение цены: %s", dropLabel(r.PriceDrop))
	sb.WriteString("\nГеография: ")
	sb.WriteString(html.EscapeString(formatRuleGeography(r)))
	fmt.Fprintf(&sb, "\nИнтервал: %s", formatIntervalDuration(r.IntervalSeconds))
	if r.LastPollAt != nil {
		sb.WriteString("\nПоследняя проверка: ")
		sb.WriteString(formatTime(*r.LastPollAt))
	}
	if msg := strings.TrimSpace(r.LastError); msg != "" {
		sb.WriteString("\nОшибка: ")
		sb.WriteString(html.EscapeString(msg))
	}
	return sb.String()
}

// formatRuleGeography показывает выбранные регион и города/районы.
func formatRuleGeography(r model.Rule) string {
	if r.Region == nil {
		return "Беларусь"
	}
	region, ok := kufar.RegionByID(*r.Region)
	if !ok {
		return fmt.Sprintf("регион %d", *r.Region)
	}
	if len(r.Areas) == 0 {
		return region.Name + " (вся область)"
	}
	areas := make([]string, 0, len(r.Areas))
	for _, id := range r.Areas {
		if area, ok := kufar.AreaByID(*r.Region, id); ok {
			areas = append(areas, area.Name)
		} else {
			areas = append(areas, fmt.Sprintf("#%d", id))
		}
	}
	return fmt.Sprintf("%s: %s", region.Name, strings.Join(areas, ", "))
}

// trimmedList убирает пустые элементы и пробелы по краям.
func trimmedList(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// ruleKeyboard строит inline-кнопки карточки правила.
func ruleKeyboard(r model.Rule) *tgbotapi.InlineKeyboardMarkup {
	id := fmt.Sprintf("%d", r.ID)
	pauseOrResume := tgbotapi.NewInlineKeyboardButtonData("Пауза", cbRulePause+id)
	if !r.Enabled {
		pauseOrResume = tgbotapi.NewInlineKeyboardButtonData("Запустить", cbRuleResume+id)
	}
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("Показать сейчас", cbRuleShow+id),
			pauseOrResume,
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("Изменить", cbRuleEdit+id),
			tgbotapi.NewInlineKeyboardButtonData("Удалить", cbRuleDelete+id),
		),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("📉 Снижение цены", cbPriceDrop+id), tgbotapi.NewInlineKeyboardButtonData("🔥 Выгодные", "deals:"+id)),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("История уведомлений", cbRuleHistory+id)),
	)
	markup.InlineKeyboard = append(markup.InlineKeyboard, homeRow())
	return &markup
}

// formatAdsList оформляет результат разового поиска Show.
func formatAdsList(r model.Rule, ads []kufar.Ad) string {
	if len(ads) == 0 {
		return "Сейчас подходящих лотов нет."
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "<b>%s</b>: найдено %d\n", html.EscapeString(ruleDisplayName(r)), len(ads))
	for i, ad := range ads {
		if i > 0 {
			sb.WriteString("\n\n")
		}
		title := strings.TrimSpace(ad.Subject)
		if title == "" {
			title = "Без названия"
		}
		escapedTitle := html.EscapeString(title)
		fmt.Fprintf(&sb, "%d. ", i+1)
		if ad.URL != "" {
			fmt.Fprintf(&sb, `<a href="%s">%s</a>`, html.EscapeString(ad.URL), escapedTitle)
		} else {
			sb.WriteString(escapedTitle)
		}
		fmt.Fprintf(&sb, " — %s%s", formatPrice(ad.PriceKopecks), dealLabel(ad))
		location := strings.TrimSpace(ad.City)
		if location == "" {
			location = strings.TrimSpace(ad.Region)
		}
		if location != "" {
			sb.WriteString(" — ")
			sb.WriteString(html.EscapeString(location))
		}
	}
	return sb.String()
}
