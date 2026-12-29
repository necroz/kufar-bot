package telegram

import (
	"context"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/model"
)

const (
	cbMenuAdd    = "menu:add"
	cbMenuList   = "menu:list"
	cbMenuHelp   = "menu:help"
	cbMenuStatus = "menu:status"
)

// menuKeyboard — inline-меню главных действий бота.
func menuKeyboard() *tgbotapi.InlineKeyboardMarkup {
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("⭐ Избранное", "menu:favorites")),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("➕ Добавить поиск", cbMenuAdd),
			tgbotapi.NewInlineKeyboardButtonData("📋 Мои поиски", cbMenuList),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📖 Как пользоваться", cbMenuHelp),
			tgbotapi.NewInlineKeyboardButtonData("📊 Статус", cbMenuStatus),
		),
	)
	return &markup
}

const menuText = "Главное меню Kufar-бота.\n\n" +
	"• <b>Добавить поиск</b> — создать новое правило\n" +
	"• <b>Мои поиски</b> — список ваших правил и управление\n" +
	"• <b>Как пользоваться</b> — все команды и пример заполнения\n" +
	"• <b>Статус</b> — последние проверки и ошибки\n\n" +
	"Можно вводить команды вручную, например /add или /help."

const helpText = `<b>Kufar-бот — помощь</b>

<b>Команды</b>
/add — создать правило
/add &lt;ссылка Kufar&gt; — импортировать готовую ссылку поиска
/list — мои правила
/favorites — избранное
/quiet 23:00 08:00 — тихие часы по Минску, /quiet off — отключить
/blocked — скрытые продавцы и отмена блокировки
/drop &lt;id&gt; — уведомления о снижении цены. Примеры: /drop 7 5%, /drop 7 10 BYN, /drop 7 off
/history &lt;id&gt; — история уведомлений за 90 дней
/deals &lt;id&gt; — лоты минимум на 20% дешевле медианы у 5 и более других продавцов
/show &lt;id&gt; — показать подходящие лоты прямо сейчас
/edit &lt;id&gt; — изменить правило
/status — состояние и ошибки
/cat &lt;текст&gt; — найти ID категории Kufar
/menu — открыть меню кнопками
/help — эта справка
/cancel — отменить заполнение
/delete_me — удалить мои данные
/admin — статистика для администраторов

<b>Как заполнять /add</b>
1. <b>Что искать на Kufar.</b> Базовая фраза для поиска: Kufar ищет по названию и описанию. Например: <code>Keenetic</code>. Несколько фраз — через <code>;</code>.
2. <b>Модели или слова (любое из).</b> Уточнение к шагу 1: через запятую перечислите слова/модели, хотя бы одно из которых должно встретиться в объявлении. Например: <code>1010, 1011, 1012, 1810</code>. Бот возьмёт выдачу по фразе из шага 1 и оставит только объявления с одним из слов шага 2. Если уточнение не нужно — нажмите «Пропустить».
3. <b>Исключить слова.</b> Например: <code>коробка, запчасти, не работает</code>. Можно пропустить.
4. <b>Цена в BYN.</b> Например: <code>до 300</code>, <code>от 100 до 300</code> или <code>100-300</code>. Можно пропустить.
5. <b>География.</b> Кнопками: вся Беларусь → область → вся область или город/район.
6. <b>Интервал фоновой проверки.</b> Минимум 30 минут, по умолчанию 2 часа; варианты: 30 минут, 1 час, 2 часа, 6 часов. Можно ввести свой, например <code>30м</code> или <code>6ч</code>.

После сохранения бот запомнит текущие объявления и будет присылать только новые.`

// sendHelp отправляет справку с кнопками меню.
func (b *Bot) sendHelp(chatID int64) error {
	return b.sendText(chatID, helpText, menuKeyboard())
}

// sendMenu отправляет главное меню.
func (b *Bot) sendMenu(chatID int64) error {
	return b.sendText(chatID, menuText, menuKeyboard())
}

// handleMenuCallback обрабатывает кнопки главного меню.
func (b *Bot) handleMenuCallback(ctx context.Context, q *tgbotapi.CallbackQuery, user model.User) (bool, error) {
	if q == nil || q.From == nil || !strings.HasPrefix(q.Data, "menu:") {
		return false, nil
	}
	ownerID := callbackOwnerID(q, user)
	chatID := callbackChatID(q, ownerID)
	switch q.Data {
	case "menu:favorites":
		if err := b.tg.AnswerCallback(q.ID, ""); err != nil {
			return true, err
		}
		return true, b.sendFavorites(ownerID, 0)
	case cbMenuAdd:
		if err := b.tg.AnswerCallback(q.ID, "Создаём правило"); err != nil {
			return true, err
		}
		return true, b.startAddDialog(chatID, ownerID)
	case cbMenuList:
		if err := b.tg.AnswerCallback(q.ID, "Мои поиски"); err != nil {
			return true, err
		}
		return true, b.sendRulesList(ctx, chatID, ownerID)
	case cbMenuHelp:
		if err := b.tg.AnswerCallback(q.ID, "Помощь"); err != nil {
			return true, err
		}
		return true, b.sendHelp(chatID)
	case cbMenuStatus:
		if err := b.tg.AnswerCallback(q.ID, "Статус"); err != nil {
			return true, err
		}
		return true, b.sendStatus(ctx, chatID, ownerID)
	default:
		return true, b.tg.AnswerCallback(q.ID, "Неизвестная кнопка")
	}
}
