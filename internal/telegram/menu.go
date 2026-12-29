package telegram

import (
	"context"
	"strconv"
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

const cbHome = "menu:home"

func action(label, data string) tgbotapi.InlineKeyboardButton {
	return tgbotapi.NewInlineKeyboardButtonData(label, data)
}
func homeRow() []tgbotapi.InlineKeyboardButton {
	return []tgbotapi.InlineKeyboardButton{action("‹ Главное меню", cbHome)}
}

func menuKeyboard() *tgbotapi.InlineKeyboardMarkup {
	k := tgbotapi.NewInlineKeyboardMarkup(
		[]tgbotapi.InlineKeyboardButton{action("📋 Мои поиски", cbMenuList), action("➕ Добавить поиск", cbMenuAdd)},
		[]tgbotapi.InlineKeyboardButton{action("🔎 Показать лоты", "menu:show"), action("🔥 Выгодные", "menu:deals")},
		[]tgbotapi.InlineKeyboardButton{action("📉 Снижение цены", "menu:drop"), action("🕘 История", "menu:history")},
		[]tgbotapi.InlineKeyboardButton{action("⭐ Избранное", "menu:favorites"), action("🚫 Скрытые продавцы", "menu:blocked")},
		[]tgbotapi.InlineKeyboardButton{action("🌙 Тихие часы", "menu:quiet"), action("📊 Статус", cbMenuStatus)},
		[]tgbotapi.InlineKeyboardButton{action("📖 Как пользоваться", cbMenuHelp)},
	)
	return &k
}

const menuText = `<b>Что хотите сделать?</b>

🔎 <b>Показать лоты</b> — проверить поиск прямо сейчас.
🔥 <b>Выгодные</b> — найти цены минимум на 20% ниже медианы.
📉 <b>Снижение цены</b> — выбрать, когда сообщать о скидке.

Впервые здесь? Нажмите <b>Добавить поиск</b>. Изменить или приостановить поиск можно в разделе <b>Мои поиски</b>.`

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
	b.takeDialog(chatID, func(st *dialogState) bool { return st.mode == dialogModeDrop || st.mode == dialogModeQuiet })
	return b.sendText(chatID, menuText, menuKeyboard())
}

// handleMenuCallback обрабатывает кнопки главного меню.
func (b *Bot) handleMenuCallback(ctx context.Context, q *tgbotapi.CallbackQuery, user model.User) (bool, error) {
	if q == nil || q.From == nil || !strings.HasPrefix(q.Data, "menu:") {
		return false, nil
	}
	ownerID := callbackOwnerID(q, user)
	chatID := callbackChatID(q, ownerID)
	if err := b.tg.AnswerCallback(q.ID, ""); err != nil {
		return true, err
	}
	switch q.Data {
	case cbHome:
		return true, b.sendMenu(chatID)
	case "menu:favorites":
		return true, b.sendFavorites(ownerID, 0)
	case "menu:blocked":
		return true, b.sendSellers(ownerID, 0)
	case "menu:quiet":
		return true, b.quietCommand(ownerID, "")
	case cbMenuAdd:
		return true, b.startAddDialog(chatID, ownerID)
	case cbMenuList:
		return true, b.sendRulesList(ctx, chatID, ownerID)
	case cbMenuHelp:
		return true, b.sendHelp(chatID)
	case cbMenuStatus:
		return true, b.sendStatus(ctx, chatID, ownerID)
	}
	if raw, ok := strings.CutPrefix(q.Data, "menu:quiet:"); ok {
		if raw == "custom" {
			b.setDialog(ownerID, &dialogState{mode: dialogModeQuiet})
			return true, b.sendText(ownerID, "Введите начало и конец паузы по Минску через пробел. Например, <code>23:30 07:15</code>. Для отмены — /cancel.", backKeyboard())
		}
		return true, b.quietCommand(ownerID, raw)
	}
	if raw, ok := strings.CutPrefix(q.Data, "menu:drop:"); ok {
		idText, value, _ := strings.Cut(raw, ":")
		id, valid := ParseCallbackRuleID("id:"+idText, "id:")
		st, active := b.snapshotDialog(ownerID)
		if !valid || !active || st.mode != dialogModeDrop || st.ruleID != id {
			return true, b.sendText(ownerID, "Откройте настройку цены заново.", menuKeyboard())
		}
		return true, b.saveDrop(ctx, ownerID, id, value)
	}
	return true, b.chooseSearch(ctx, ownerID, strings.TrimPrefix(q.Data, "menu:"))
}

func backKeyboard() *tgbotapi.InlineKeyboardMarkup {
	k := tgbotapi.NewInlineKeyboardMarkup(homeRow())
	return &k
}

func (b *Bot) chooseSearch(ctx context.Context, owner int64, kind string) error {
	var hint, prefix string
	switch kind {
	case "show":
		prefix = cbRuleShow
		hint = "Покажу до 10 самых дешёвых лотов. Под каждым списком есть кнопки для избранного и скрытия продавца."
	case "deals":
		prefix = "deals:"
		hint = "Сравню похожие объявления минимум пяти других продавцов. Покажу лоты дешевле медианы на 20% и больше."
	case "drop":
		prefix = cbPriceDrop
		hint = "Для каждого поиска можно выбрать свой порог снижения цены в рублях или процентах."
	case "history":
		prefix = cbRuleHistory
		hint = "Покажу отправленные уведомления за последние 90 дней, начиная с самых свежих."
	case "edit":
		prefix = cbRuleEdit
		hint = "Открою настройки выбранного поиска."
	default:
		return b.sendMenu(owner)
	}
	list, err := b.svc.ListRules(ctx, owner)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return b.sendText(owner, "Сначала добавьте поиск. Я помогу выбрать запрос, цену и регион.", menuKeyboard())
	}
	var k tgbotapi.InlineKeyboardMarkup
	for _, r := range list {
		label := truncateRunes(ruleDisplayName(r), 40)
		if !r.Enabled {
			label = "⏸ " + label
		}
		k.InlineKeyboard = append(k.InlineKeyboard, []tgbotapi.InlineKeyboardButton{action(label+" · №"+strconv.FormatInt(r.ID, 10), prefix+strconv.FormatInt(r.ID, 10))})
	}
	k.InlineKeyboard = append(k.InlineKeyboard, homeRow())
	return b.sendText(owner, "<b>Выберите поиск</b>\n\n"+hint+"\n\nБыстрая команда: <code>/"+kind+" &lt;id&gt;</code>", &k)
}
