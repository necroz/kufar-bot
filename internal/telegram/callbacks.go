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

const (
	cbRuleHistory   = "rule:history:"
	cbRuleShow      = "rule:show:"
	cbRulePause     = "rule:pause:"
	cbRuleResume    = "rule:resume:"
	cbRuleEdit      = "rule:edit:"
	cbRuleDelete    = "rule:delete:"
	cbRuleDeleteYes = "rule:delete:yes:"
	cbRuleDeleteNo  = "rule:delete:no:"
)

// ParseCallbackRuleID разбирает callback-данные вида "<prefix><id>" и
// возвращает положительный ID. Некорректные и переполненные значения
// отклоняются, чтобы не менять состояние по поддельным кнопкам.
func ParseCallbackRuleID(data, prefix string) (int64, bool) {
	if prefix == "" || data == "" || !strings.HasPrefix(data, prefix) {
		return 0, false
	}
	raw := data[len(prefix):]
	if raw == "" || raw[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// handleRuleCallback маршрутизирует callback-кнопки правил. Для любого
// действия правило сначала загружается через rules.Service с проверкой
// владельца по from.ID.
func (b *Bot) handleRuleCallback(ctx context.Context, q *tgbotapi.CallbackQuery, user model.User) (bool, error) {
	if q == nil || q.From == nil {
		return true, nil
	}
	data := q.Data
	ownerID := user.TelegramID
	if ownerID == 0 {
		ownerID = q.From.ID
	}

	route := func(prefix string) (int64, bool) {
		if !strings.HasPrefix(data, prefix) {
			return 0, false
		}
		id, ok := ParseCallbackRuleID(data, prefix)
		if !ok {
			return 0, true
		}
		return id, true
	}

	// yes/no проверяем раньше общего cbRuleDelete, т.к. их префикс длиннее.
	switch {
	case strings.HasPrefix(data, cbRuleDeleteYes):
		if id, handled := route(cbRuleDeleteYes); handled {
			if id == 0 {
				return true, b.answerMalformedRuleCallback(q)
			}
			return true, b.handleRuleDeleteConfirm(ctx, q, ownerID, id)
		}
	case strings.HasPrefix(data, cbRuleDeleteNo):
		if id, handled := route(cbRuleDeleteNo); handled {
			if id == 0 {
				return true, b.answerMalformedRuleCallback(q)
			}
			return true, b.handleRuleDeleteCancel(ctx, q, ownerID, id)
		}
	case strings.HasPrefix(data, "deals:"):
		if _, ok := ParseCallbackRuleID(data, "deals:"); !ok {
			return true, b.answerMalformedRuleCallback(q)
		}
		if err := b.tg.AnswerCallback(q.ID, ""); err != nil {
			return true, err
		}
		return true, b.handleDeals(ctx, ownerID, strings.TrimPrefix(data, "deals:"))
	case strings.HasPrefix(data, cbPriceDrop):
		id, ok := ParseCallbackRuleID(data, cbPriceDrop)
		if !ok {
			return true, b.answerMalformedRuleCallback(q)
		}
		if err := b.tg.AnswerCallback(q.ID, ""); err != nil {
			return true, err
		}
		return true, b.promptDrop(ctx, ownerID, id)
	case strings.HasPrefix(data, cbRuleHistory):
		raw, cur, more := strings.Cut(data, ":before:")
		id, ok := ParseCallbackRuleID(raw, cbRuleHistory)
		if !ok {
			return true, b.answerMalformedRuleCallback(q)
		}
		var before int64
		if more {
			before, ok = ParseCallbackRuleID("id:"+cur, "id:")
			if !ok {
				return true, b.answerMalformedRuleCallback(q)
			}
		}
		if err := b.tg.AnswerCallback(q.ID, ""); err != nil {
			return true, err
		}
		return true, b.sendHistory(ctx, ownerID, id, before)
	case strings.HasPrefix(data, cbRuleShow):
		if id, handled := route(cbRuleShow); handled {
			if id == 0 {
				return true, b.answerMalformedRuleCallback(q)
			}
			return true, b.handleRuleShowCallback(ctx, q, ownerID, id)
		}
	case strings.HasPrefix(data, cbRulePause):
		if id, handled := route(cbRulePause); handled {
			if id == 0 {
				return true, b.answerMalformedRuleCallback(q)
			}
			return true, b.handleRuleToggleCallback(ctx, q, ownerID, id, false)
		}
	case strings.HasPrefix(data, cbRuleResume):
		if id, handled := route(cbRuleResume); handled {
			if id == 0 {
				return true, b.answerMalformedRuleCallback(q)
			}
			return true, b.handleRuleToggleCallback(ctx, q, ownerID, id, true)
		}
	case strings.HasPrefix(data, cbRuleEdit):
		if id, handled := route(cbRuleEdit); handled {
			if id == 0 {
				return true, b.answerMalformedRuleCallback(q)
			}
			return true, b.handleRuleEditCallback(ctx, q, ownerID, id)
		}
	case strings.HasPrefix(data, cbRuleDelete):
		if id, handled := route(cbRuleDelete); handled {
			if id == 0 {
				return true, b.answerMalformedRuleCallback(q)
			}
			return true, b.handleRuleDeleteRequest(ctx, q, ownerID, id)
		}
	}
	return false, nil
}

func (b *Bot) answerMalformedRuleCallback(q *tgbotapi.CallbackQuery) error {
	return b.tg.AnswerCallback(q.ID, "Некорректные данные кнопки")
}

// ownedRule загружает правило через сервис с проверкой владельца.
func (b *Bot) ownedRule(ctx context.Context, ownerID, ruleID int64) (model.Rule, error) {
	if b == nil || b.svc == nil {
		return model.Rule{}, errors.New("telegram: сервис правил не настроен")
	}
	return b.svc.GetRule(ctx, ownerID, ruleID)
}

func (b *Bot) answerRuleNotFound(q *tgbotapi.CallbackQuery) error {
	return b.tg.AnswerCallback(q.ID, "Правило не найдено")
}

func (b *Bot) handleRuleShowCallback(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID, ruleID int64) error {
	rule, ads, err := b.showRule(ctx, ownerID, ruleID)
	if err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return b.answerRuleNotFound(q)
		}
		if errors.Is(err, errRuleSearchFailed) {
			return b.tg.AnswerCallback(q.ID, "Не удалось выполнить поиск")
		}
		return err
	}
	if err := b.tg.AnswerCallback(q.ID, "Готово"); err != nil {
		return err
	}
	return b.sendSearchResults(ownerID, rule, ads)
}

func (b *Bot) handleRuleToggleCallback(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID, ruleID int64, enabled bool) error {
	rule, err := b.ownedRule(ctx, ownerID, ruleID)
	if err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return b.answerRuleNotFound(q)
		}
		return err
	}
	if err := b.svc.SetEnabled(ctx, ownerID, ruleID, enabled); err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return b.answerRuleNotFound(q)
		}
		return err
	}
	answer := "Правило поставлено на паузу"
	if enabled {
		answer = "Правило запущено"
	}
	if err := b.tg.AnswerCallback(q.ID, answer); err != nil {
		return err
	}
	rule.Enabled = enabled
	b.editRuleMessage(q, formatRuleCard(rule), ruleKeyboard(rule))
	return nil
}

func (b *Bot) handleRuleEditCallback(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID, ruleID int64) error {
	rule, err := b.ownedRule(ctx, ownerID, ruleID)
	if err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return b.answerRuleNotFound(q)
		}
		return err
	}
	if err := b.tg.AnswerCallback(q.ID, "Редактирование"); err != nil {
		return err
	}
	chatID := ownerID
	if q.Message != nil && q.Message.Chat != nil {
		chatID = q.Message.Chat.ID
	}
	return b.sendEditMenu(chatID, rule)
}

func (b *Bot) handleRuleDeleteRequest(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID, ruleID int64) error {
	rule, err := b.ownedRule(ctx, ownerID, ruleID)
	if err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return b.answerRuleNotFound(q)
		}
		return err
	}
	idText := strconv.FormatInt(ruleID, 10)
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("Да, удалить", cbRuleDeleteYes+idText),
			tgbotapi.NewInlineKeyboardButtonData("Отмена", cbRuleDeleteNo+idText),
		),
	)
	text := fmt.Sprintf("Удалить правило «%s» (#%d)? Это действие необратимо.",
		html.EscapeString(ruleDisplayName(rule)), rule.ID)
	if err := b.tg.AnswerCallback(q.ID, "Подтвердите удаление"); err != nil {
		return err
	}
	chatID := ownerID
	if q.Message != nil && q.Message.Chat != nil {
		chatID = q.Message.Chat.ID
	}
	return b.sendText(chatID, text, &markup)
}

func (b *Bot) handleRuleDeleteConfirm(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID, ruleID int64) error {
	if _, err := b.ownedRule(ctx, ownerID, ruleID); err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return b.answerRuleNotFound(q)
		}
		return err
	}
	if err := b.svc.DeleteRule(ctx, ownerID, ruleID); err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return b.answerRuleNotFound(q)
		}
		return err
	}
	if err := b.tg.AnswerCallback(q.ID, "Правило удалено"); err != nil {
		return err
	}
	b.editRuleMessage(q, "Правило удалено.", nil)
	return nil
}

func (b *Bot) handleRuleDeleteCancel(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID, ruleID int64) error {
	if _, err := b.ownedRule(ctx, ownerID, ruleID); err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return b.answerRuleNotFound(q)
		}
		return err
	}
	if err := b.tg.AnswerCallback(q.ID, "Отменено"); err != nil {
		return err
	}
	b.editRuleMessage(q, "Удаление отменено.", nil)
	return nil
}

// editRuleMessage обновляет исходное сообщение с кнопкой; ошибка
// редактирования не должна ломать уже выполненное действие.
func (b *Bot) editRuleMessage(q *tgbotapi.CallbackQuery, text string, markup *tgbotapi.InlineKeyboardMarkup) {
	if q == nil || q.Message == nil || q.Message.Chat == nil {
		return
	}
	_ = b.tg.EditMessage(q.Message.Chat.ID, q.Message.MessageID, text, markup)
}
