package telegram

import (
	"context"
	"errors"
	"fmt"
	"html"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/rules"
)

const (
	maxNewAdCards         = 5
	maxAdDescriptionRunes = 300
	maxAdCaptionRunes     = 1024
	maxDigestRunes        = 4096
	outboundMessageDelay  = time.Second
	maxRateLimitAttempts  = 3
	adCardTitleLimitRunes = 200
	adCardPlaceLimitRunes = 120
	digestRuleNameRunes   = 100
	digestAdTitleRunes    = 120
)

// sleepWithContext ждёт указанную длительность или отмену контекста.
func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// sendLimiter ограничивает исходящие сообщения одним в секунду на чат.
type sendLimiter struct {
	mu          sync.Mutex
	last        map[int64]time.Time
	interval    time.Duration
	now         func() time.Time
	sleep       func(context.Context, time.Duration) error
	lastCleanup time.Time
}

func newSendLimiter(now func() time.Time, sleep func(context.Context, time.Duration) error) *sendLimiter {
	if now == nil {
		now = time.Now
	}
	if sleep == nil {
		sleep = sleepWithContext
	}
	return &sendLimiter{
		last:     make(map[int64]time.Time),
		interval: outboundMessageDelay,
		now:      now,
		sleep:    sleep,
	}
}

// wait резервирует слот отправки для чата и при необходимости спит.
func (l *sendLimiter) wait(ctx context.Context, chatID int64) error {
	if l == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	now := l.now()
	if l.lastCleanup.IsZero() {
		l.lastCleanup = now
	} else if now.After(l.lastCleanup) && now.Sub(l.lastCleanup) >= rateCleanupPeriod {
		for id, last := range l.last {
			if now.Sub(last) > rateBucketIdleTTL {
				delete(l.last, id)
			}
		}
		l.lastCleanup = now
	}
	var wait time.Duration
	if last, ok := l.last[chatID]; ok {
		if elapsed := now.Sub(last); elapsed < l.interval {
			wait = l.interval - elapsed
		}
	}
	if wait < 0 {
		wait = 0
	}
	l.last[chatID] = now.Add(wait)
	sleep := l.sleep
	l.mu.Unlock()
	if wait <= 0 {
		return ctx.Err()
	}
	return sleep(ctx, wait)
}

// NotifyNewAds отправляет до 5 карточек новых лотов, а остальные —
// дайджестами со ссылкой /show <id>. При 403 ставит паузу уведомлений владельцу
// и прекращает дальнейшую отправку в этом цикле. Если часть лотов уже
// доставлена, возвращает *rules.PartialNotifyError со списком доставленных ID,
// чтобы монитор не слал их повторно при следующем цикле.
func (b *Bot) NotifyNewAds(ctx context.Context, ownerID int64, rule model.Rule, ads []kufar.Ad) error {
	if b == nil || b.tg == nil {
		return errors.New("telegram: клиент не настроен")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if rule.OwnerID != ownerID {
		return nil
	}
	if len(ads) == 0 {
		return nil
	}

	if b.store != nil {
		if err := b.store.RememberAds(ownerID, ads, b.now()); err != nil {
			return err
		}
	}
	maxCards := maxNewAdCards
	if b.cfg.Limits.MaxNewNotificationsPerRuleCycle > 0 {
		maxCards = b.cfg.Limits.MaxNewNotificationsPerRuleCycle
	}

	cards := ads
	var digestAds []kufar.Ad
	if len(cards) > maxCards {
		digestAds = ads[maxCards:]
		cards = ads[:maxCards]
	}

	delivered := make([]int64, 0, len(ads))
	partial := func(deliveredIDs []int64, err error) error {
		return &rules.PartialNotifyError{
			Delivered: append([]int64(nil), deliveredIDs...),
			Err:       err,
		}
	}
	for _, ad := range cards {
		if err := b.notifyAdCard(ctx, ownerID, ad); err != nil {
			if errors.Is(err, ErrBotBlocked) {
				return partial(delivered, b.pauseBlockedError(ownerID))
			}
			return partial(delivered, err)
		}
		delivered = append(delivered, ad.ID)
	}
	for len(digestAds) > 0 {
		offset := len(ads) - maxCards - len(digestAds)
		text, n := formatAdsDigest(rule, digestAds, offset)
		if n == 0 {
			return partial(delivered, errors.New("telegram: ссылка не помещается в дайджест"))
		}
		err := b.sendWithRetry(ctx, ownerID, func() error {
			_, sendErr := b.tg.SendMessage(ownerID, text, listActions(digestAds[:n], offset))
			return sendErr
		})
		if err != nil {
			if errors.Is(err, ErrBotBlocked) {
				return partial(delivered, b.pauseBlockedError(ownerID))
			}
			return partial(delivered, err)
		}
		for _, ad := range digestAds[:n] {
			delivered = append(delivered, ad.ID)
		}
		digestAds = digestAds[n:]
	}
	return nil
}

func (b *Bot) pauseBlockedError(ownerID int64) error {
	if err := b.pauseNotificationsOnBlocked(ownerID); err != nil {
		return fmt.Errorf("%w: %v", ErrBotBlocked, err)
	}
	return ErrBotBlocked
}

// NotifyOwnerProblem отправляет предупреждение владельцу правила.
func (b *Bot) NotifyOwnerProblem(ctx context.Context, ownerID int64, text string) error {
	if b == nil || b.tg == nil {
		return errors.New("telegram: клиент не настроен")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	err := b.sendWithRetry(ctx, ownerID, func() error {
		_, sendErr := b.tg.SendMessage(ownerID, text, nil)
		return sendErr
	})
	if errors.Is(err, ErrBotBlocked) {
		return b.pauseNotificationsOnBlocked(ownerID)
	}
	return err
}

// NotifyAdmins отправляет уведомление всем администраторам из cfg.AdminIDs.
func (b *Bot) NotifyAdmins(ctx context.Context, text string) error {
	if b == nil || b.tg == nil {
		return errors.New("telegram: клиент не настроен")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ids := make([]int64, 0, len(b.cfg.AdminIDs))
	for id, ok := range b.cfg.AdminIDs {
		if ok {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	var firstErr error
	for _, id := range ids {
		if ctx.Err() != nil {
			if firstErr == nil {
				firstErr = ctx.Err()
			}
			break
		}
		err := b.sendWithRetry(ctx, id, func() error {
			_, sendErr := b.tg.SendMessage(id, text, nil)
			return sendErr
		})
		if err == nil {
			continue
		}
		if errors.Is(err, ErrBotBlocked) {
			if pauseErr := b.pauseNotificationsOnBlocked(id); pauseErr != nil && firstErr == nil {
				firstErr = pauseErr
			}
			continue
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (b *Bot) notifyAdCard(ctx context.Context, ownerID int64, ad kufar.Ad) error {
	caption := formatAdCard(ad)
	markup := adCardMarkup(ad.URL)
	if ad.ID > 0 && markup != nil {
		markup.InlineKeyboard = append(markup.InlineKeyboard, adActions(ad, "В избранное"))
	}
	photoURL := firstAdImage(ad.Images)

	if photoURL != "" {
		err := b.sendWithRetry(ctx, ownerID, func() error {
			return b.tg.SendPhoto(ownerID, photoURL, caption, markup)
		})
		if err == nil {
			return nil
		}
		if errors.Is(err, ErrBotBlocked) {
			return err
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		var rateErr *RateLimitError
		if errors.As(err, &rateErr) {
			return err
		}
		// Ошибка отправки фото (например, недоступный URL) — fallback текстом.
	}
	return b.sendWithRetry(ctx, ownerID, func() error {
		_, sendErr := b.tg.SendMessage(ownerID, caption, markup)
		return sendErr
	})
}

// sendWithRetry ждёт слот per-chat лимитера, отправляет сообщение и повторяет
// попытку после 429 с паузой RetryAfter.
func (b *Bot) sendWithRetry(ctx context.Context, chatID int64, send func() error) error {
	var lastErr error
	for attempt := 0; attempt < maxRateLimitAttempts; attempt++ {
		if err := b.waitOutbound(ctx, chatID); err != nil {
			return err
		}
		err := send()
		if err == nil {
			return nil
		}
		var rateErr *RateLimitError
		if !errors.As(err, &rateErr) {
			return err
		}
		lastErr = err
		delay := rateErr.RetryAfter
		if delay <= 0 {
			delay = outboundMessageDelay
		}
		if sleepErr := b.sleepWait(ctx, delay); sleepErr != nil {
			return sleepErr
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("telegram: исчерпаны попытки отправки")
}

func (b *Bot) waitOutbound(ctx context.Context, chatID int64) error {
	if b == nil || b.sender == nil {
		return nil
	}
	return b.sender.wait(ctx, chatID)
}

func (b *Bot) sleepWait(ctx context.Context, d time.Duration) error {
	sleep := sleepWithContext
	if b != nil && b.sleep != nil {
		sleep = b.sleep
	}
	return sleep(ctx, d)
}

// pauseNotificationsOnBlocked выключает уведомления владельцу до нового /start.
func (b *Bot) pauseNotificationsOnBlocked(ownerID int64) error {
	if b == nil || b.store == nil {
		return nil
	}
	now := time.Now()
	if b.now != nil {
		now = b.now()
	}
	return b.store.SetNotificationsPaused(ownerID, true, now)
}

// formatAdCard собирает HTML-подпись карточки нового лота.
func formatAdCard(ad kufar.Ad) string {
	title := strings.TrimSpace(ad.Subject)
	if title == "" {
		title = "Без названия"
	}
	title = truncateRunes(title, adCardTitleLimitRunes)
	location := truncateRunes(formatAdLocation(ad), adCardPlaceLimitRunes)
	description := shortAdDescription(ad.Body)

	build := func(currentTitle, currentDescription string) string {
		var sb strings.Builder
		fmt.Fprintf(&sb, "<b>%s</b>\n", html.EscapeString(currentTitle))
		if ad.PreviousPriceKopecks > 0 {
			fmt.Fprintf(&sb, "📉 <b>Цена снизилась</b>\n%s → %s (−%s)\n", formatPrice(ad.PreviousPriceKopecks), formatPrice(ad.PriceKopecks), formatPrice(ad.PreviousPriceKopecks-ad.PriceKopecks))
		} else {
			fmt.Fprintf(&sb, "Цена: %s\n", formatPrice(ad.PriceKopecks))
		}
		if ad.DealMedian > 0 {
			sb.WriteString(strings.TrimSpace(dealLabel(ad)) + "\n")
		}
		if location != "" {
			fmt.Fprintf(&sb, "Где: %s\n", html.EscapeString(location))
		}
		fmt.Fprintf(&sb, "Время: %s", formatTime(ad.ListTime))
		if currentDescription != "" {
			sb.WriteString("\n\n")
			sb.WriteString(html.EscapeString(currentDescription))
		}
		return sb.String()
	}

	caption := build(title, description)
	for utf8.RuneCountInString(caption) > maxAdCaptionRunes && description != "" {
		excess := utf8.RuneCountInString(caption) - maxAdCaptionRunes
		newLen := utf8.RuneCountInString(description) - excess - 1
		if newLen < 0 {
			newLen = 0
		}
		description = truncateRunes(description, newLen)
		caption = build(title, description)
	}
	for utf8.RuneCountInString(caption) > maxAdCaptionRunes && title != "" {
		excess := utf8.RuneCountInString(caption) - maxAdCaptionRunes
		newLen := utf8.RuneCountInString(title) - excess - 1
		if newLen < 0 {
			newLen = 0
		}
		title = truncateRunes(title, newLen)
		caption = build(title, description)
	}
	if n := utf8.RuneCountInString(caption); n > maxAdCaptionRunes {
		caption = string([]rune(caption)[:maxAdCaptionRunes])
	}
	return caption
}

// formatAdsDigest возвращает сообщение и число целиком вошедших лотов.
func formatAdsDigest(rule model.Rule, ads []kufar.Ad, offset int) (string, int) {
	name := truncateRunes(ruleDisplayName(rule), digestRuleNameRunes)
	header := fmt.Sprintf("Ещё %d по правилу «%s» — /show %d",
		len(ads), html.EscapeString(name), rule.ID)
	if offset > 0 {
		header = fmt.Sprintf("Продолжение списка «%s» — /show %d", html.EscapeString(name), rule.ID)
	}
	var sb strings.Builder
	sb.WriteString(header)
	used := utf8.RuneCountInString(header)
	count := 0
	// Не более десяти строк кнопок в одном сообщении.
	for i, ad := range ads[:min(10, len(ads))] {
		title := strings.TrimSpace(ad.Subject)
		if title == "" {
			title = "Без названия"
		}
		title = truncateRunes(title, digestAdTitleRunes)
		escapedTitle := html.EscapeString(title)
		var item string
		if ad.URL != "" {
			item = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(ad.URL), escapedTitle)
		} else {
			item = escapedTitle
		}
		line := fmt.Sprintf("\n%d. %s — %s", offset+i+1, item, priceSummary(ad.PreviousPriceKopecks, ad.PriceKopecks)) + dealLabel(ad)
		lineLen := utf8.RuneCountInString(line)
		if used+lineLen > maxDigestRunes {
			break
		}
		sb.WriteString(line)
		used += lineLen
		count++
	}
	return sb.String(), count
}

func formatAdLocation(ad kufar.Ad) string {
	city := strings.TrimSpace(ad.City)
	region := strings.TrimSpace(ad.Region)
	switch {
	case city != "" && region != "" && city != region:
		return city + ", " + region
	case city != "":
		return city
	default:
		return region
	}
}

func shortAdDescription(body string) string {
	text := strings.Join(strings.Fields(body), " ")
	if text == "" {
		return ""
	}
	return truncateRunes(text, maxAdDescriptionRunes)
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	return string(runes[:max-1]) + "…"
}

func firstAdImage(images []string) string {
	for _, image := range images {
		if trimmed := strings.TrimSpace(image); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func adCardMarkup(adURL string) *tgbotapi.InlineKeyboardMarkup {
	url := strings.TrimSpace(adURL)
	if url == "" {
		return nil
	}
	markup := tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonURL("Открыть на Kufar", url),
	))
	return &markup
}
