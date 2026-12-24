package telegram

import (
	"context"
	"fmt"
	"html"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const adminUsersPageSize = 20

// handleAdminCommand обрабатывает /admin и подкоманды только для админов
// из cfg.AdminIDs; проверка роли повторяется здесь для защиты в глубину.
func (b *Bot) handleAdminCommand(ctx context.Context, m *tgbotapi.Message, args string) error {
	if b == nil || m == nil || m.From == nil || m.Chat == nil {
		return nil
	}
	if !b.isAdmin(m.From.ID) {
		return b.sendText(m.Chat.ID, "Недостаточно прав.", nil)
	}
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return b.handleAdminStats(m.Chat.ID, m.From.ID)
	}
	switch strings.ToLower(fields[0]) {
	case "users":
		return b.handleAdminUsers(m.Chat.ID, fields)
	case "block":
		return b.handleAdminSetBlocked(m.Chat.ID, fields, true)
	case "unblock":
		return b.handleAdminSetBlocked(m.Chat.ID, fields, false)
	default:
		return b.sendText(m.Chat.ID, "Неизвестная команда. Используйте /admin, /admin users [offset], /admin block &lt;id&gt;, /admin unblock &lt;id&gt;.", nil)
	}
}

func (b *Bot) handleAdminStats(chatID, fromID int64) error {
	total, blocked, err := b.store.CountUsers()
	if err != nil {
		return err
	}
	ruleCount, err := b.store.CountRules()
	if err != nil {
		return err
	}
	activeRules, err := b.store.ListActiveRules()
	if err != nil {
		return err
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Пользователей: %d\nАктивных: %d\nЗаблокированных: %d\nПравил: %d\nПравил в очереди: %d",
		total, total-blocked, blocked, ruleCount, len(activeRules))

	var errs []string
	seenErr := make(map[string]bool)
	for _, rule := range activeRules {
		msg := strings.TrimSpace(rule.LastError)
		if msg == "" || seenErr[msg] {
			continue
		}
		seenErr[msg] = true
		errs = append(errs, msg)
		if len(errs) >= 5 {
			break
		}
	}
	if len(errs) > 0 {
		sb.WriteString("\nПоследние ошибки:")
		for _, msg := range errs {
			sb.WriteString("\n- ")
			sb.WriteString(html.EscapeString(msg))
		}
	}
	if b.canSeeStatus(fromID) {
		if status := strings.TrimSpace(b.statusSource()); status != "" {
			sb.WriteString("\n")
			sb.WriteString(html.EscapeString(status))
		}
	}
	return b.sendText(chatID, sb.String(), nil)
}

func (b *Bot) handleAdminUsers(chatID int64, fields []string) error {
	if len(fields) > 2 {
		return b.sendText(chatID, "Использование: /admin users [offset]", nil)
	}
	offset := 0
	if len(fields) == 2 {
		value, err := strconv.Atoi(fields[1])
		if err != nil || value < 0 {
			return b.sendText(chatID, "Некорректное смещение.", nil)
		}
		offset = value
	}

	users, err := b.store.ListUsers(adminUsersPageSize, offset)
	if err != nil {
		return err
	}
	if len(users) == 0 {
		return b.sendText(chatID, "Пользователи не найдены.", nil)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Пользователи (смещение %d):", offset)
	for _, user := range users {
		userRules, err := b.store.ListRulesByOwner(user.TelegramID)
		if err != nil {
			return err
		}
		name := "—"
		if user.Username != "" {
			name = "@" + html.EscapeString(user.Username)
		}
		status := "активен"
		if user.BlockedAt != nil {
			status = "заблокирован"
		}
		fmt.Fprintf(&sb, "\n%d %s — правил: %d — %s", user.TelegramID, name, len(userRules), status)
	}
	return b.sendText(chatID, sb.String(), nil)
}

func (b *Bot) handleAdminSetBlocked(chatID int64, fields []string, blocked bool) error {
	if len(fields) != 2 {
		action := "block"
		if !blocked {
			action = "unblock"
		}
		return b.sendText(chatID, fmt.Sprintf("Использование: /admin %s &lt;telegram_id&gt;", action), nil)
	}
	targetID, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || targetID <= 0 {
		return b.sendText(chatID, "Некорректный Telegram ID.", nil)
	}
	if blocked && b.isAdmin(targetID) {
		return b.sendText(chatID, "Нельзя заблокировать администратора.", nil)
	}
	if _, ok, err := b.store.GetUser(targetID); err != nil {
		return err
	} else if !ok {
		return b.sendText(chatID, fmt.Sprintf("Пользователь %d не найден.", targetID), nil)
	}
	if err := b.store.BlockUser(targetID, blocked, b.now()); err != nil {
		return err
	}
	if blocked {
		return b.sendText(chatID, fmt.Sprintf("Пользователь %d заблокирован.", targetID), nil)
	}
	return b.sendText(chatID, fmt.Sprintf("Пользователь %d разблокирован.", targetID), nil)
}
