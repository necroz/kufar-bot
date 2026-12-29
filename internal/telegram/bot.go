// Package telegram реализует Telegram-ядро kufar-bot: доступ, антиспам,
// админку, удаление данных и обработку обновлений.
package telegram

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/config"
	"kufar-bot/internal/model"
	"kufar-bot/internal/rules"
	"kufar-bot/internal/store"
)

const (
	cbDeleteMeYes = "deleteme:yes"
	cbDeleteMeNo  = "deleteme:no"
)

// CommandHandler — расширение маршрутизации команд (задачи 10/11).
type CommandHandler func(ctx context.Context, m *tgbotapi.Message, user model.User, cmd, args string) (bool, error)

// CallbackHandler — расширение маршрутизации callback-кнопок (задачи 10/11).
type CallbackHandler func(ctx context.Context, q *tgbotapi.CallbackQuery, user model.User, data string) (bool, error)

// TextHandler — расширение обработки не-командных сообщений (диалоги).
type TextHandler func(ctx context.Context, m *tgbotapi.Message, user model.User) error

// BotOption настраивает Bot при создании.
type BotOption func(*Bot)

// WithBotClock заменяет часы бота (для тестов).
func WithBotClock(now func() time.Time) BotOption {
	return func(b *Bot) {
		if now != nil {
			b.now = now
		}
	}
}

// WithBotSleep заменяет паузу бота (для детерминированных тестов лимитов).
func WithBotSleep(fn func(context.Context, time.Duration) error) BotOption {
	return func(b *Bot) {
		if fn != nil {
			b.sleep = fn
		}
	}
}

// WithStatusSource подключает строку состояния монитора/MQTT для /admin.
func WithStatusSource(fn func() string) BotOption {
	return func(b *Bot) {
		b.statusSource = fn
	}
}

// WithCommandHandler регистрирует обработчик дополнительных команд.
func WithCommandHandler(fn CommandHandler) BotOption {
	return func(b *Bot) {
		b.commandHandler = fn
	}
}

// WithCallbackHandler регистрирует обработчик дополнительных callback-кнопок.
func WithCallbackHandler(fn CallbackHandler) BotOption {
	return func(b *Bot) {
		b.callbackHandler = fn
	}
}

// WithTextHandler регистрирует обработчик текстовых сообщений (диалоги).
func WithTextHandler(fn TextHandler) BotOption {
	return func(b *Bot) {
		b.textHandler = fn
	}
}

// Bot — Telegram-бот с проверкой доступа, антиспамом и маршрутизацией.
type Bot struct {
	cfg             config.Config
	store           *store.Store
	svc             *rules.Service
	tg              TelegramClient
	now             func() time.Time
	statusSource    func() string
	limiter         *rateLimiter
	sender          *sendLimiter
	sleep           func(context.Context, time.Duration) error
	commandHandler  CommandHandler
	callbackHandler CallbackHandler
	textHandler     TextHandler
	dialogs         *dialogManager
}

// NewBot создаёт бота. Токен не сохраняется в полях и не попадает в логи;
// список администраторов берётся только из cfg.AdminIDs.
func NewBot(cfg config.Config, st *store.Store, svc *rules.Service, tg TelegramClient, opts ...BotOption) *Bot {
	// Бот не хранит токен Telegram и пароль MQTT: они ему не нужны после
	// создания клиентов, а лишнее хранение секретов повышает риск утечки.
	cfg.TelegramToken = ""
	cfg.MQTT.Username = ""
	cfg.MQTT.Password = ""
	b := &Bot{
		cfg:     cfg,
		store:   st,
		svc:     svc,
		tg:      tg,
		now:     time.Now,
		sleep:   sleepWithContext,
		dialogs: newDialogManager(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}
	if b.now == nil {
		b.now = time.Now
	}
	clock := b.now
	b.limiter = newRateLimiter(func() time.Time { return clock() })
	b.sender = newSendLimiter(func() time.Time { return clock() }, b.sleep)
	return b
}

const maxConcurrentUpdates = 8

// Run получает обновления через long polling до отмены ctx. Обновления разных
// пользователей обрабатываются параллельно (не более maxConcurrentUpdates), а
// обновления одного пользователя — строго последовательно.
func (b *Bot) Run(ctx context.Context) error {
	if b == nil || b.tg == nil {
		return errors.New("telegram: клиент не настроен")
	}
	updates := b.tg.GetUpdatesChan(tgbotapi.UpdateConfig{Timeout: 30, Offset: 0})
	defer b.tg.StopReceivingUpdates()

	// Распределяем до запуска обработчиков. У одного отправителя всегда
	// одна FIFO-очередь, а при перегрузке чтение обновлений приостанавливается.
	var queues [maxConcurrentUpdates]chan tgbotapi.Update
	var wg sync.WaitGroup
	for i := range queues {
		q := make(chan tgbotapi.Update, 16)
		queues[i] = q
		wg.Add(1)
		go func() {
			defer wg.Done()
			for u := range q {
				if ctx.Err() != nil {
					return
				}
				if err := b.HandleUpdate(ctx, u); err != nil && ctx.Err() == nil {
					slog.Error("ошибка обработки обновления Telegram", "update_id", u.UpdateID, "error", err)
				}
			}
		}()
	}
	defer func() {
		for _, q := range queues {
			close(q)
		}
		wg.Wait()
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case u, ok := <-updates:
			if !ok {
				return ctx.Err()
			}
			q := queues[uint64(updateUserID(u))%maxConcurrentUpdates]
			select {
			case q <- u:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

// updateUserID возвращает ID отправителя обновления для выбора очереди.
func updateUserID(u tgbotapi.Update) int64 {
	if u.Message != nil && u.Message.From != nil {
		return u.Message.From.ID
	}
	if u.CallbackQuery != nil && u.CallbackQuery.From != nil {
		return u.CallbackQuery.From.ID
	}
	return 0
}

// HandleUpdate обрабатывает только message и callback_query из личных чатов.
func (b *Bot) HandleUpdate(ctx context.Context, u tgbotapi.Update) error {
	if b == nil {
		return errors.New("telegram: бот не настроен")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if u.Message != nil {
		return b.handleMessage(ctx, u.Message)
	}
	if u.CallbackQuery != nil {
		return b.handleCallback(ctx, u.CallbackQuery)
	}
	return nil
}

func (b *Bot) handleMessage(ctx context.Context, m *tgbotapi.Message) error {
	if m == nil || m.From == nil || m.Chat == nil || !isPrivateChat(m.Chat) {
		return nil
	}
	if !b.limiter.Allow(m.From.ID) {
		return nil
	}
	user, access, err := b.authorize(m.From)
	if err != nil {
		return err
	}
	switch access {
	case accessIgnored:
		return nil
	case accessBlocked:
		return b.sendText(m.Chat.ID, "Доступ ограничен", nil)
	}
	return b.dispatchMessage(ctx, m, user)
}

func (b *Bot) handleCallback(ctx context.Context, q *tgbotapi.CallbackQuery) error {
	if q == nil || q.From == nil {
		return nil
	}
	if q.Message == nil || q.Message.Chat == nil || !isPrivateChat(q.Message.Chat) {
		return nil
	}
	if !b.limiter.Allow(q.From.ID) {
		return nil
	}
	user, access, err := b.authorize(q.From)
	if err != nil {
		return err
	}
	switch access {
	case accessIgnored:
		return nil
	case accessBlocked:
		return b.tg.AnswerCallback(q.ID, "Доступ ограничен")
	}
	return b.dispatchCallback(ctx, q, user)
}

func (b *Bot) dispatchMessage(ctx context.Context, m *tgbotapi.Message, user model.User) error {
	cmd, args, ok := parseCommand(m.Text)
	if !ok {
		if handled, err := b.handleDialogText(ctx, m, user); err != nil || handled {
			return err
		}
		if b.textHandler != nil {
			return b.textHandler(ctx, m, user)
		}
		return nil
	}
	if args == "" {
		switch cmd {
		case "show", "history", "drop", "deals", "edit":
			return b.chooseSearch(ctx, m.From.ID, cmd)
		}
	}
	switch cmd {
	case "start":
		return b.handleStartCommand(m)
	case "help":
		return b.sendHelp(m.Chat.ID)
	case "menu":
		return b.sendMenu(m.Chat.ID)
	case "list":
		return b.handleListCommand(ctx, m)
	case "deals":
		return b.handleDeals(ctx, m.From.ID, args)
	case "show":
		return b.handleShowCommand(ctx, m, args)
	case "drop":
		return b.handleDropCommand(ctx, m.From.ID, args)
	case "quiet":
		return b.quietCommand(m.From.ID, args)
	case "blocked":
		return b.sendSellers(m.From.ID, 0)
	case "favorites":
		return b.sendFavorites(m.From.ID, 0)
	case "history":
		id, ok := ParseCallbackRuleID("id:"+strings.TrimSpace(args), "id:")
		if !ok {
			return b.sendText(m.Chat.ID, "Использование: /history &lt;id правила&gt;.", nil)
		}
		return b.sendHistory(ctx, m.From.ID, id, 0)
	case "status":
		return b.handleStatusCommand(ctx, m)
	case "add":
		return b.handleAddCommand(ctx, m, args)
	case "edit":
		return b.handleEditCommand(ctx, m, args)
	case "cat":
		return b.handleCatCommand(ctx, m, args)
	case "cancel":
		return b.handleCancelCommand(m)
	case "delete_me":
		return b.handleDeleteMe(m)
	case "admin":
		return b.handleAdminCommand(ctx, m, args)
	}
	if b.commandHandler != nil {
		handled, err := b.commandHandler(ctx, m, user, cmd, args)
		if err != nil || handled {
			return err
		}
	}
	return nil
}

func (b *Bot) dispatchCallback(ctx context.Context, q *tgbotapi.CallbackQuery, user model.User) error {
	switch q.Data {
	case cbDeleteMeYes:
		return b.handleDeleteMeAnswer(ctx, q, true)
	case cbDeleteMeNo:
		return b.handleDeleteMeAnswer(ctx, q, false)
	}
	if handled, err := b.libraryCallback(q); handled || err != nil {
		return err
	}
	if handled, err := b.handleMenuCallback(ctx, q, user); err != nil || handled {
		return err
	}
	if handled, err := b.handleRuleCallback(ctx, q, user); err != nil || handled {
		return err
	}
	if handled, err := b.handleDialogCallback(ctx, q, user); err != nil || handled {
		return err
	}
	if b.callbackHandler != nil {
		handled, err := b.callbackHandler(ctx, q, user, q.Data)
		if err != nil || handled {
			return err
		}
	}
	// Отвечаем на неизвестный callback, чтобы у клиента не висела загрузка.
	return b.tg.AnswerCallback(q.ID, "")
}

func (b *Bot) handleDeleteMe(m *tgbotapi.Message) error {
	markup := tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("Да, удалить", cbDeleteMeYes),
		tgbotapi.NewInlineKeyboardButtonData("Отмена", cbDeleteMeNo),
	))
	return b.sendText(m.Chat.ID, "Удалить все ваши правила и данные? Это действие необратимо.", &markup)
}

func (b *Bot) handleDeleteMeAnswer(ctx context.Context, q *tgbotapi.CallbackQuery, confirmed bool) error {
	if !confirmed {
		if err := b.tg.AnswerCallback(q.ID, "Отменено"); err != nil {
			return err
		}
		if q.Message != nil && q.Message.Chat != nil {
			_ = b.tg.EditMessage(q.Message.Chat.ID, q.Message.MessageID, "Удаление отменено.", nil)
		}
		return nil
	}
	if b.svc == nil {
		return errors.New("telegram: сервис правил не настроен")
	}
	if err := b.svc.DeleteUser(ctx, q.From.ID); err != nil {
		return err
	}
	if err := b.tg.AnswerCallback(q.ID, "Данные удалены"); err != nil {
		return err
	}
	if q.Message != nil && q.Message.Chat != nil {
		_ = b.tg.EditMessage(q.Message.Chat.ID, q.Message.MessageID, "Ваши данные удалены.", nil)
	}
	return nil
}

// isPrivateChat отличает личный чат от групп/каналов. Пустой Type при
// положительном ID трактуем как личный (упрощённые тестовые обновления).
func isPrivateChat(chat *tgbotapi.Chat) bool {
	if chat == nil {
		return false
	}
	if chat.Type == "" {
		return chat.ID > 0
	}
	return chat.IsPrivate()
}

func (b *Bot) sendText(chatID int64, text string, markup *tgbotapi.InlineKeyboardMarkup) error {
	parts := splitHTMLMessage(text, telegramMaxMessageRunes)
	for i, part := range parts {
		var partMarkup *tgbotapi.InlineKeyboardMarkup
		if i == len(parts)-1 {
			partMarkup = markup
		}
		if _, err := b.tg.SendMessage(chatID, part, partMarkup); err != nil {
			return err
		}
	}
	return nil
}

// parseCommand разбирает текст команды без зависимости от entities Telegram:
// возвращает команду без слэша и @бота, а также аргументы строкой.
func parseCommand(text string) (cmd, args string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") || len(trimmed) < 2 {
		return "", "", false
	}
	rest := trimmed[1:]
	head := rest
	if idx := strings.IndexAny(rest, " \t\r\n"); idx >= 0 {
		head = rest[:idx]
		args = strings.TrimSpace(rest[idx+1:])
	}
	if at := strings.IndexByte(head, '@'); at >= 0 {
		head = head[:at]
	}
	if head == "" {
		return "", "", false
	}
	return strings.ToLower(head), args, true
}
