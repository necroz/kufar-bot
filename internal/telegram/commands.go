package telegram

import (
	"context"
	"errors"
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
	return b.sendText(m.Chat.ID, "Здравствуйте! Я помогу следить за объявлениями Kufar. Используйте /help, чтобы увидеть команды.", nil)
}

// handleListCommand показывает только правила вызывающего пользователя.
func (b *Bot) handleListCommand(ctx context.Context, m *tgbotapi.Message) error {
	if b == nil || m == nil || m.From == nil || m.Chat == nil {
		return nil
	}
	if b.svc == nil {
		return errors.New("telegram: сервис правил не настроен")
	}
	rulesList, err := b.svc.ListRules(ctx, m.From.ID)
	if err != nil {
		return err
	}
	if len(rulesList) == 0 {
		return b.sendText(m.Chat.ID, "У вас пока нет правил. Создайте первое командой /add.", nil)
	}
	for _, rule := range rulesList {
		if err := b.sendText(m.Chat.ID, formatRuleCard(rule), ruleKeyboard(rule)); err != nil {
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
	return b.sendText(m.Chat.ID, formatAdsList(rule, ads), nil)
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
	if b.svc == nil {
		return errors.New("telegram: сервис правил не настроен")
	}
	rulesList, err := b.svc.ListRules(ctx, m.From.ID)
	if err != nil {
		return err
	}
	var sb strings.Builder
	sb.WriteString("<b>Состояние бота</b>")
	// Статус MQTT/планировщика видит только владелец инстанса.
	if b.canSeeStatus(m.From.ID) {
		if status := strings.TrimSpace(b.statusSource()); status != "" {
			sb.WriteString("\n")
			sb.WriteString(html.EscapeString(status))
		}
	}
	if len(rulesList) == 0 {
		sb.WriteString("\n\nПравил пока нет.")
		return b.sendText(m.Chat.ID, sb.String(), nil)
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
		if rule.LastSuccessAt != nil {
			sb.WriteString("\nПоследний успех: ")
			sb.WriteString(formatTime(*rule.LastSuccessAt))
		}
		if msg := strings.TrimSpace(rule.LastError); msg != "" {
			sb.WriteString("\nОшибка: ")
			sb.WriteString(html.EscapeString(msg))
		}
	}
	return b.sendText(m.Chat.ID, sb.String(), nil)
}
