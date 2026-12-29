package telegram

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/rules"
)

// errRuleSearchFailed скрывает подробности ошибки поиска, чтобы текст
// пользовательского правила не попал в ответ или лог.
var errRuleSearchFailed = errors.New("telegram: не удалось выполнить поиск по правилу")

// handleStartCommand снимает паузу уведомлений у вызывающего пользователя:
// после 403 пауза действует до нового /start, который возобновляет опрос правил.
func (b *Bot) handleStartCommand(m *tgbotapi.Message) error {
	if b == nil || m == nil || m.From == nil || m.Chat == nil {
		return nil
	}
	if b.store != nil {
		now := time.Now()
		if b.now != nil {
			now = b.now()
		}
		if err := b.store.SetNotificationsPaused(m.From.ID, false, now); err != nil {
			return err
		}
	}
	return b.sendText(m.Chat.ID,
		"Здравствуйте! Я помогу следить за объявлениями Kufar.\n\n"+
			"• /add — создать правило поиска\n"+
			"• /list — мои правила\n"+
			"• /history &lt;id&gt; — история уведомлений\n"+
			"• /show &lt;id&gt; — показать подходящие лоты сейчас\n"+
			"• /help — пошаговая инструкция и все команды\n\n"+
			"Выберите действие кнопками ниже или откройте /help.",
		menuKeyboard())
}

// handleListCommand показывает только правила вызывающего пользователя.
func (b *Bot) handleListCommand(ctx context.Context, m *tgbotapi.Message) error {
	if b == nil || m == nil || m.From == nil || m.Chat == nil {
		return nil
	}
	return b.sendRulesList(ctx, m.Chat.ID, m.From.ID)
}

func (b *Bot) sendRulesList(ctx context.Context, chatID, ownerID int64) error {
	if b == nil || b.svc == nil {
		return errors.New("telegram: сервис правил не настроен")
	}
	rulesList, err := b.svc.ListRules(ctx, ownerID)
	if err != nil {
		return err
	}
	if len(rulesList) == 0 {
		return b.sendText(chatID, "У вас пока нет правил. Создайте первое кнопкой «Добавить поиск» или командой /add.", menuKeyboard())
	}
	for _, rule := range rulesList {
		if err := b.sendText(chatID, formatRuleCard(rule), ruleKeyboard(rule)); err != nil {
			return err
		}
	}
	return nil
}

// handleShowCommand выполняет разовый поиск по собственному правилу.
func (b *Bot) handleShowCommand(ctx context.Context, m *tgbotapi.Message, args string) error {
	if b == nil || m == nil || m.From == nil || m.Chat == nil {
		return nil
	}
	fields := strings.Fields(args)
	if len(fields) != 1 {
		return b.sendText(m.Chat.ID, "Использование: /show &lt;id правила&gt;.", nil)
	}
	ruleID, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || ruleID <= 0 {
		return b.sendText(m.Chat.ID, "Некорректный ID правила.", nil)
	}
	rule, ads, err := b.showRule(ctx, m.From.ID, ruleID)
	if err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return b.sendText(m.Chat.ID, "Правило не найдено.", nil)
		}
		if errors.Is(err, errRuleSearchFailed) {
			return b.sendText(m.Chat.ID, "Не удалось выполнить поиск. Попробуйте позже.", nil)
		}
		return err
	}
	return b.sendSearchResults(m.From.ID, rule, ads)
}

// showRule сначала проверяет владение через GetRule и только затем вызывает
// Show, чтобы чужой ID не приводил к сетевым запросам.
func (b *Bot) showRule(ctx context.Context, ownerID, ruleID int64) (model.Rule, []kufar.Ad, error) {
	if b == nil || b.svc == nil {
		return model.Rule{}, nil, errors.New("telegram: сервис правил не настроен")
	}
	rule, err := b.svc.GetRule(ctx, ownerID, ruleID)
	if err != nil {
		return model.Rule{}, nil, err
	}
	ads, err := b.svc.Show(ctx, ownerID, ruleID)
	if err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return model.Rule{}, nil, rules.ErrNotFound
		}
		// Не логируем и не возвращаем исходную ошибку: она может содержать
		// текст поисковой фразы пользователя.
		slog.Warn("разовый поиск по правилу не выполнен", "rule_id", ruleID)
		return model.Rule{}, nil, errRuleSearchFailed
	}
	return rule, ads, nil
}

// canSeeStatus сообщает, можно ли показывать строку статуса MQTT/планировщика:
// только владельцу инстанса из MQTT_OWNER_TELEGRAM_ID, если он задан.
func (b *Bot) canSeeStatus(fromID int64) bool {
	return b != nil && b.statusSource != nil && b.cfg.MQTT.OwnerTelegramID != 0 && fromID == b.cfg.MQTT.OwnerTelegramID
}

// handleStatusCommand показывает состояние бота и ошибки только собственных
// правил вызывающего пользователя.
func (b *Bot) handleStatusCommand(ctx context.Context, m *tgbotapi.Message) error {
	if b == nil || m == nil || m.From == nil || m.Chat == nil {
		return nil
	}
	return b.sendStatus(ctx, m.Chat.ID, m.From.ID)
}

func (b *Bot) sendStatus(ctx context.Context, chatID, ownerID int64) error {
	if b == nil || b.svc == nil {
		return errors.New("telegram: сервис правил не настроен")
	}
	rulesList, err := b.svc.ListRules(ctx, ownerID)
	if err != nil {
		return err
	}
	var sb strings.Builder
	sb.WriteString("<b>Состояние бота</b>")
	quiet, err := b.store.Quiet(ownerID)
	if err != nil {
		return err
	}
	sb.WriteString("\nТихие часы: " + quietLabel(quiet))
	// Статус MQTT/планировщика видит только владелец инстанса.
	if b.canSeeStatus(ownerID) {
		if status := strings.TrimSpace(b.statusSource()); status != "" {
			sb.WriteString("\n")
			sb.WriteString(html.EscapeString(status))
		}
	}
	if len(rulesList) == 0 {
		sb.WriteString("\n\nПравил пока нет.")
		return b.sendText(chatID, sb.String(), nil)
	}
	sb.WriteString("\n\n<b>Ваши правила</b>")
	for _, rule := range rulesList {
		sb.WriteString("\n\n")
		sb.WriteString(html.EscapeString(ruleDisplayName(rule)))
		if rule.Enabled {
			sb.WriteString(" — активно")
		} else {
			sb.WriteString(" — на паузе")
		}
		if rule.LastPollAt != nil {
			sb.WriteString("\nПоследняя проверка: ")
			sb.WriteString(formatTime(*rule.LastPollAt))
		}
		if rule.Enabled {
			sb.WriteString("\nСледующая проверка по плану: ")
			if rule.LastPollAt == nil {
				sb.WriteString("в очереди")
			} else {
				next := rule.LastPollAt.Add(rules.NextPollDelay(rule, b.cfg.Limits))
				if next.After(b.now()) {
					sb.WriteString(formatTime(next))
				} else {
					sb.WriteString("в очереди")
				}
			}
		}
		if rule.ConsecutiveFailures > 0 {
			fmt.Fprintf(&sb, "\nНеудачных проверок подряд: %d", rule.ConsecutiveFailures)
		}
		if rule.LastSuccessAt != nil {
			sb.WriteString("\nПоследний успех: ")
			sb.WriteString(formatTime(*rule.LastSuccessAt))
		}
		if msg := strings.TrimSpace(rule.LastError); msg != "" {
			sb.WriteString("\nОшибка: ")
			sb.WriteString(html.EscapeString(msg))
		}
	}
	return b.sendText(chatID, sb.String(), nil)
}

func (b *Bot) sendHistory(ctx context.Context, ownerID, ruleID, before int64) error {
	r, items, next, err := b.svc.History(ctx, ownerID, ruleID, before)
	if errors.Is(err, rules.ErrNotFound) {
		return b.sendText(ownerID, "Правило не найдено.", nil)
	}
	if err != nil {
		return err
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "<b>История уведомлений · %s</b>", html.EscapeString(ruleDisplayName(r)))
	if len(items) == 0 {
		sb.WriteString("\nСохранённых уведомлений нет.")
	}
	for _, item := range items {
		title := truncateRunes(strings.TrimSpace(item.Title), 120)
		if title == "" {
			title = "Без названия"
		}
		title = html.EscapeString(title)
		if item.URL != "" {
			title = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(item.URL), title)
		}
		fmt.Fprintf(&sb, "\n\n%s · %s\n%s", formatTime(item.SentAt), priceSummary(item.PreviousPriceKopecks, item.PriceKopecks), title)
	}
	var markup *tgbotapi.InlineKeyboardMarkup
	if next > 0 {
		data := fmt.Sprintf("%s%d:before:%d", cbRuleHistory, ruleID, next)
		keyboard := tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("Показать более ранние", data)))
		markup = &keyboard
	}
	return b.sendText(ownerID, sb.String(), markup)
}
