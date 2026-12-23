package telegram

import (
	"errors"
	"fmt"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// Messenger — минимальный интерфейс отправки сообщений в Telegram.
type Messenger interface {
	SendMessage(chatID int64, text string, markup *tgbotapi.InlineKeyboardMarkup) (int, error)
	EditMessage(chatID int64, messageID int, text string, markup *tgbotapi.InlineKeyboardMarkup) error
	SendPhoto(chatID int64, photoURL, caption string, markup *tgbotapi.InlineKeyboardMarkup) error
	AnswerCallback(callbackID, text string) error
}

// TelegramClient — клиент Telegram для long polling и отправки сообщений.
type TelegramClient interface {
	Messenger
	GetUpdatesChan(config tgbotapi.UpdateConfig) tgbotapi.UpdatesChannel
	StopReceivingUpdates()
}

// ErrBotBlocked возвращается, когда пользователь заблокировал бота.
var ErrBotBlocked = errors.New("bot blocked by user")

// RateLimitError описывает ответ Telegram 429 с задержкой повтора.
type RateLimitError struct {
	RetryAfter time.Duration
}

// Error возвращает безопасное описание превышения лимита Telegram.
func (e *RateLimitError) Error() string {
	if e == nil {
		return "telegram rate limit"
	}
	return fmt.Sprintf("telegram rate limit: retry after %s", e.RetryAfter)
}

// apiClient — обёртка над tgbotapi.BotAPI с преобразованием ошибок Telegram.
type apiClient struct {
	api *tgbotapi.BotAPI
}

// NewTelegramClient создаёт Telegram-клиент по токену бота.
func NewTelegramClient(token string) (TelegramClient, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("telegram: пустой токен бота")
	}
	api, err := tgbotapi.NewBotAPI(token)
	if err != nil {
		return nil, sanitizeError(err, token)
	}
	return &apiClient{api: api}, nil
}

// SendMessage отправляет HTML-сообщение с необязательной inline-клавиатурой.
func (c *apiClient) SendMessage(chatID int64, text string, markup *tgbotapi.InlineKeyboardMarkup) (int, error) {
	if c == nil || c.api == nil {
		return 0, errors.New("telegram: клиент не настроен")
	}
	cfg := tgbotapi.NewMessage(chatID, text)
	cfg.ParseMode = tgbotapi.ModeHTML
	if markup != nil {
		cfg.ReplyMarkup = markup
	}
	msg, err := c.api.Send(cfg)
	if err != nil {
		return 0, c.mapError(err)
	}
	return msg.MessageID, nil
}

// EditMessage редактирует текст сообщения и его inline-клавиатуру.
func (c *apiClient) EditMessage(chatID int64, messageID int, text string, markup *tgbotapi.InlineKeyboardMarkup) error {
	if c == nil || c.api == nil {
		return errors.New("telegram: клиент не настроен")
	}
	cfg := tgbotapi.NewEditMessageText(chatID, messageID, text)
	cfg.ParseMode = tgbotapi.ModeHTML
	cfg.ReplyMarkup = markup
	_, err := c.api.Request(cfg)
	return c.mapError(err)
}

// SendPhoto отправляет фото по URL с HTML-подписью.
func (c *apiClient) SendPhoto(chatID int64, photoURL, caption string, markup *tgbotapi.InlineKeyboardMarkup) error {
	if c == nil || c.api == nil {
		return errors.New("telegram: клиент не настроен")
	}
	cfg := tgbotapi.NewPhoto(chatID, tgbotapi.FileURL(photoURL))
	cfg.Caption = caption
	cfg.ParseMode = tgbotapi.ModeHTML
	if markup != nil {
		cfg.ReplyMarkup = markup
	}
	_, err := c.api.Request(cfg)
	return c.mapError(err)
}

// AnswerCallback отвечает на callback-запрос Telegram.
func (c *apiClient) AnswerCallback(callbackID, text string) error {
	if c == nil || c.api == nil {
		return errors.New("telegram: клиент не настроен")
	}
	_, err := c.api.Request(tgbotapi.NewCallback(callbackID, text))
	return c.mapError(err)
}

// GetUpdatesChan запускает получение обновлений через long polling.
func (c *apiClient) GetUpdatesChan(config tgbotapi.UpdateConfig) tgbotapi.UpdatesChannel {
	if c == nil || c.api == nil {
		ch := make(chan tgbotapi.Update)
		close(ch)
		return ch
	}
	return c.api.GetUpdatesChan(config)
}

// StopReceivingUpdates останавливает получение обновлений.
func (c *apiClient) StopReceivingUpdates() {
	if c != nil && c.api != nil {
		c.api.StopReceivingUpdates()
	}
}

func (c *apiClient) mapError(err error) error {
	if err == nil {
		return nil
	}
	mapped := mapTelegramError(err)
	if mapped == nil || mapped == ErrBotBlocked {
		return mapped
	}
	var rateErr *RateLimitError
	if errors.As(mapped, &rateErr) {
		return mapped
	}
	token := ""
	if c != nil && c.api != nil {
		token = c.api.Token
	}
	return sanitizeError(mapped, token)
}

// mapTelegramError переводит ошибки Telegram API в доменные ошибки.
func mapTelegramError(err error) error {
	if err == nil {
		return nil
	}
	var ptr *tgbotapi.Error
	if errors.As(err, &ptr) && ptr != nil {
		return mapTelegramErrorCode(ptr.Code, ptr.ResponseParameters.RetryAfter, err)
	}
	var val tgbotapi.Error
	if errors.As(err, &val) {
		return mapTelegramErrorCode(val.Code, val.ResponseParameters.RetryAfter, err)
	}
	return err
}

func mapTelegramErrorCode(code, retryAfter int, original error) error {
	switch code {
	case 403:
		return ErrBotBlocked
	case 429:
		if retryAfter < 0 {
			retryAfter = 0
		}
		return &RateLimitError{RetryAfter: time.Duration(retryAfter) * time.Second}
	default:
		return original
	}
}

// sanitizeError не даёт токену бота попасть в текст ошибки или лог.
func sanitizeError(err error, token string) error {
	if err == nil {
		return nil
	}
	if mapped := mapTelegramError(err); mapped != ErrBotBlocked {
		var rateErr *RateLimitError
		if !errors.As(mapped, &rateErr) && mapped != nil {
			err = mapped
		} else {
			return mapped
		}
	} else {
		return ErrBotBlocked
	}
	if token != "" && strings.Contains(err.Error(), token) {
		return errors.New(redactToken(err.Error(), token))
	}
	return err
}

// redactToken заменяет токен на маркер, чтобы секрет не попал в вывод.
func redactToken(text, token string) string {
	if token == "" || text == "" {
		return text
	}
	return strings.ReplaceAll(text, token, "[скрыто]")
}
