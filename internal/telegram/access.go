package telegram

import (
	"log/slog"

	"kufar-bot/internal/model"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type accessResult int

const (
	accessAllowed accessResult = iota
	accessIgnored
	accessBlocked
)

// isAdmin проверяет админство только по списку из конфигурации (env).
func (b *Bot) isAdmin(id int64) bool {
	if b == nil || b.cfg.AdminIDs == nil {
		return false
	}
	return b.cfg.AdminIDs[id]
}

// authorize проверяет доступ пользователя и при необходимости создаёт/обновляет
// его запись (username и last_seen_at). Возвращает решение о доступе.
func (b *Bot) authorize(from *tgbotapi.User) (model.User, accessResult, error) {
	if from == nil {
		return model.User{}, accessIgnored, nil
	}

	isAdmin := b.isAdmin(from.ID)
	if !isAdmin {
		switch b.cfg.AccessMode {
		case "open":
			// В открытом режиме запись создаётся при первом действии.
		case "closed":
			if b.cfg.AllowedIDs == nil || !b.cfg.AllowedIDs[from.ID] {
				slog.Info("Telegram: доступ отклонён в закрытом режиме", "user_id", from.ID)
				return model.User{}, accessIgnored, nil
			}
		default:
			// Неизвестный режим трактуем закрыто, чтобы не открыть доступ случайно.
			slog.Warn("Telegram: неизвестный режим доступа, доступ отклонён", "user_id", from.ID, "access_mode", b.cfg.AccessMode)
			return model.User{}, accessIgnored, nil
		}
	}

	user, err := b.store.EnsureUser(from.ID, from.UserName, b.now())
	if err != nil {
		return model.User{}, accessIgnored, err
	}
	// Администратор из ADMIN_TELEGRAM_IDS разрешён всегда.
	if !isAdmin && user.BlockedAt != nil {
		return user, accessBlocked, nil
	}
	return user, accessAllowed, nil
}
