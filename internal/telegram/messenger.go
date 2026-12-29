package telegram

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const (
	pollErrorRetryDelay = 3 * time.Second
	pollUpdatesBuffer   = 100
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

	mu      sync.Mutex
	stopCh  chan struct{}
	stopped bool
}

// telegramHTTPClient даёт long polling запас сверх серверных 30 секунд.
type telegramHTTPClient struct {
	poll, send http.Client
}

func (c *telegramHTTPClient) Do(req *http.Request) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, "/getUpdates") {
		return c.poll.Do(req)
	}
	return c.send.Do(req)
}

// NewTelegramClient создаёт Telegram-клиент по токену бота.
func NewTelegramClient(token string) (TelegramClient, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("telegram: пустой токен бота")
	}
	api, err := tgbotapi.NewBotAPIWithClient(token, tgbotapi.APIEndpoint, &telegramHTTPClient{poll: http.Client{Timeout: 45 * time.Second}, send: http.Client{Timeout: 15 * time.Second}})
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

// GetUpdatesChan запускает собственный long polling, чтобы ошибки сети с
// токеном в URL не попадали в лог через внутренний логгер tgbotapi.
func (c *apiClient) GetUpdatesChan(config tgbotapi.UpdateConfig) tgbotapi.UpdatesChannel {
	ch := make(chan tgbotapi.Update, pollUpdatesBuffer)
	if c == nil || c.api == nil {
		close(ch)
		return ch
	}

	c.mu.Lock()
	if c.stopCh == nil {
		c.stopCh = make(chan struct{})
	}
	stopCh := c.stopCh
	stopped := c.stopped
	c.mu.Unlock()
	if stopped {
		close(ch)
		return ch
	}

	api := c.api
	go func() {
		defer close(ch)
		for {
			select {
			case <-stopCh:
				return
			default:
			}

			updates, err := api.GetUpdates(config)
			if err != nil {
				safeErr := c.sanitizePollError(err)
				delay := pollRetryDelay(safeErr)
				select {
				case <-stopCh:
					return
				default:
				}
				slog.Error("ошибка получения обновлений Telegram", "error", safeErr, "retry_in", delay)
				if !waitPollDelay(delay, stopCh) {
					return
				}
				continue
			}
			for _, update := range updates {
				if update.UpdateID < config.Offset {
					continue
				}
				config.Offset = update.UpdateID + 1
				select {
				case ch <- update:
				case <-stopCh:
					return
				}
			}
		}
	}()
	return ch
}

// StopReceivingUpdates останавливает цикл long polling и закрывает канал.
func (c *apiClient) StopReceivingUpdates() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return
	}
	c.stopped = true
	if c.stopCh == nil {
		c.stopCh = make(chan struct{})
	}
	close(c.stopCh)
}

// sanitizePollError маппит и очищает ошибку опроса от токена бота.
func (c *apiClient) sanitizePollError(err error) error {
	token := ""
	if c != nil && c.api != nil {
		token = c.api.Token
	}
	return sanitizeError(err, token)
}

// pollRetryDelay выбирает паузу перед повтором опроса, учитывая Retry-After.
func pollRetryDelay(err error) time.Duration {
	var rateErr *RateLimitError
	if errors.As(err, &rateErr) && rateErr != nil && rateErr.RetryAfter > 0 {
		return rateErr.RetryAfter
	}
	return pollErrorRetryDelay
}

// waitPollDelay ждёт паузу или сигнал остановки; false — пора завершаться.
func waitPollDelay(delay time.Duration, stopCh <-chan struct{}) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-stopCh:
		return false
	case <-timer.C:
		return true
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
