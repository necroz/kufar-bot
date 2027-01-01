package telegram

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/rules"
)

// Callback-префиксы диалогов добавления и редактирования правил.
const (
	cbDlgGeo     = "dlg:geo:"
	cbDlgArea    = "dlg:area:"
	cbDlgInt     = "dlg:int:"
	cbDlgSkip    = "dlg:skip"
	cbDlgConfirm = "dlg:confirm"
	cbDlgCancel  = "dlg:cancel"
	cbEditPrefix = "edit:"
)

const maxRuleIntervalSeconds = 6 * 60 * 60

// dialogMode различает сценарий создания и сценарий правки правила.
type dialogMode int

const (
	dialogModeAdd dialogMode = iota
	dialogModeEdit
	dialogModeDrop
	dialogModeQuiet
)

// dialogStep — шаг диалога добавления правила.
type dialogStep int

const (
	stepQueries dialogStep = iota
	stepInclude
	stepExclude
	stepPrice
	stepGeo
	stepAreas
	stepInterval
	stepConfirm
)

// dialogState — состояние диалога одного пользователя.
type dialogState struct {
	mode      dialogMode
	step      dialogStep
	ruleID    int64
	editField string
	regionID  int
	draft     model.Rule
}

// dialogManager хранит состояния диалогов по Telegram ID под мьютексом.
type dialogManager struct {
	mu     sync.Mutex
	states map[int64]*dialogState
}

func newDialogManager() *dialogManager {
	return &dialogManager{states: make(map[int64]*dialogState)}
}

// limits подставляет значения лимитов по умолчанию, если конфигурация
// оставила поля нулевыми (например, в тестовых окружениях).
func (b *Bot) limits() config.Limits {
	var l config.Limits
	if b != nil {
		l = b.cfg.Limits
	}
	if l.MaxRulesPerUser <= 0 {
		l.MaxRulesPerUser = 3
	}
	if l.DefaultIntervalSeconds <= 0 {
		l.DefaultIntervalSeconds = 3600
	}
	if l.MinIntervalSeconds <= 0 {
		l.MinIntervalSeconds = 1800
	}
	if l.MaxQueriesPerRule <= 0 {
		l.MaxQueriesPerRule = 3
	}
	if l.MaxKeywordsPerList <= 0 {
		l.MaxKeywordsPerList = 20
	}
	if l.MaxKeywordLength <= 0 {
		l.MaxKeywordLength = 50
	}
	if l.MaxQueryLength <= 0 {
		l.MaxQueryLength = 100
	}
	if l.MaxNameLength <= 0 {
		l.MaxNameLength = 64
	}
	return l
}

// cloneRule делает копию правила, чтобы состояние диалога не делило
// изменяемые срезы и указатели с другими горутинами.
func cloneRule(r model.Rule) model.Rule {
	out := r
	out.Queries = append([]string(nil), r.Queries...)
	out.IncludeAny = append([]string(nil), r.IncludeAny...)
	out.ExcludeAny = append([]string(nil), r.ExcludeAny...)
	out.Areas = append([]int(nil), r.Areas...)
	if r.Region != nil {
		v := *r.Region
		out.Region = &v
	}
	if r.PriceMinKopecks != nil {
		v := *r.PriceMinKopecks
		out.PriceMinKopecks = &v
	}
	if r.PriceMaxKopecks != nil {
		v := *r.PriceMaxKopecks
		out.PriceMaxKopecks = &v
	}
	return out
}

func cloneDialogState(st *dialogState) dialogState {
	out := *st
	out.draft = cloneRule(st.draft)
	return out
}

func (b *Bot) setDialog(userID int64, st *dialogState) {
	if b == nil || b.dialogs == nil || st == nil {
		return
	}
	b.dialogs.mu.Lock()
	defer b.dialogs.mu.Unlock()
	if b.dialogs.states == nil {
		b.dialogs.states = make(map[int64]*dialogState)
	}
	b.dialogs.states[userID] = st
}

func (b *Bot) snapshotDialog(userID int64) (dialogState, bool) {
	if b == nil || b.dialogs == nil {
		return dialogState{}, false
	}
	b.dialogs.mu.Lock()
	defer b.dialogs.mu.Unlock()
	st, ok := b.dialogs.states[userID]
	if !ok || st == nil {
		return dialogState{}, false
	}
	return cloneDialogState(st), true
}

func (b *Bot) updateDialog(userID int64, fn func(*dialogState)) bool {
	if b == nil || b.dialogs == nil || fn == nil {
		return false
	}
	b.dialogs.mu.Lock()
	defer b.dialogs.mu.Unlock()
	st, ok := b.dialogs.states[userID]
	if !ok || st == nil {
		return false
	}
	fn(st)
	return true
}

func (b *Bot) clearDialog(userID int64) bool {
	if b == nil || b.dialogs == nil {
		return false
	}
	b.dialogs.mu.Lock()
	defer b.dialogs.mu.Unlock()
	if b.dialogs.states == nil {
		return false
	}
	if _, ok := b.dialogs.states[userID]; !ok {
		return false
	}
	delete(b.dialogs.states, userID)
	return true
}

// takeDialog атомарно извлекает и удаляет состояние, если оно подходит под
// проверку. Это защищает подтверждение от повторного срабатывания.
func (b *Bot) takeDialog(userID int64, okFn func(*dialogState) bool) (dialogState, bool) {
	if b == nil || b.dialogs == nil {
		return dialogState{}, false
	}
	b.dialogs.mu.Lock()
	defer b.dialogs.mu.Unlock()
	if b.dialogs.states == nil {
		return dialogState{}, false
	}
	st, ok := b.dialogs.states[userID]
	if !ok || st == nil {
		return dialogState{}, false
	}
	if okFn != nil && !okFn(st) {
		return dialogState{}, false
	}
	out := cloneDialogState(st)
	delete(b.dialogs.states, userID)
	return out, true
}

func callbackOwnerID(q *tgbotapi.CallbackQuery, user model.User) int64 {
	if user.TelegramID != 0 {
		return user.TelegramID
	}
	if q != nil && q.From != nil {
		return q.From.ID
	}
	return 0
}

func callbackChatID(q *tgbotapi.CallbackQuery, fallback int64) int64 {
	if q != nil && q.Message != nil && q.Message.Chat != nil {
		return q.Message.Chat.ID
	}
	return fallback
}

// handleAddCommand запускает диалог /add или импортирует ссылку Kufar.
func (b *Bot) handleAddCommand(ctx context.Context, m *tgbotapi.Message, args string) error {
	if b == nil || m == nil || m.From == nil || m.Chat == nil {
		return nil
	}
	if b.svc == nil {
		return errors.New("telegram: сервис правил не настроен")
	}
	ownerID := m.From.ID
	b.clearDialog(ownerID)

	trimmed := strings.TrimSpace(args)
	if trimmed != "" {
		return b.importSearchURL(ctx, m.Chat.ID, ownerID, trimmed)
	}
	return b.startAddDialog(m.Chat.ID, ownerID)
}

// startAddDialog начинает диалог добавления правила и отправляет шаг 1.
func (b *Bot) startAddDialog(chatID, ownerID int64) error {
	if b == nil || b.svc == nil {
		return errors.New("telegram: сервис правил не настроен")
	}
	b.clearDialog(ownerID)
	b.setDialog(ownerID, &dialogState{
		mode:  dialogModeAdd,
		step:  stepQueries,
		draft: model.Rule{OwnerID: ownerID},
	})
	return b.sendText(chatID,
		"<b>Шаг 1/6 — Что искать на Kufar?</b>\n\n"+
			"Введите базовую поисковую фразу (или несколько через «;»). Kufar ищет по названию и описанию.\n"+
			"Пример: <code>Keenetic</code>\n\n"+
			"На следующем шаге можно уточнить модели/слова, которые должны встретиться в объявлении.",
		nil)
}

// importSearchURL разбирает ссылку поиска Kufar без сетевых запросов и
// создаёт правило с интервалом по умолчанию.
func (b *Bot) importSearchURL(ctx context.Context, chatID, ownerID int64, rawURL string) error {
	filters, err := kufar.ParseSearchURL(rawURL)
	if err != nil {
		return b.sendText(chatID, "Не удалось импортировать ссылку: "+html.EscapeString(err.Error()), nil)
	}
	lim := b.limits()
	rule := model.Rule{
		Name:            generateRuleName(filters.Queries, nil, lim.MaxNameLength),
		Queries:         filters.Queries,
		Category:        filters.Category,
		Condition:       filters.Condition,
		Seller:          filters.Seller,
		Region:          filters.Region,
		Areas:           filters.Areas,
		PriceMinKopecks: filters.PriceMinKopecks,
		PriceMaxKopecks: filters.PriceMaxKopecks,
		PhotoOnly:       filters.PhotoOnly,
		KufarDelivery:   filters.KufarDelivery,
		Exchange:        filters.Exchange,
		IntervalSeconds: lim.DefaultIntervalSeconds,
		Enabled:         true,
		OwnerID:         ownerID,
	}
	created, err := b.svc.CreateRule(ctx, ownerID, rule)
	if err != nil {
		_, msg := b.createRuleErrorMessage(err)
		return b.sendText(chatID, msg, nil)
	}
	return b.sendText(chatID, formatRuleCard(created), ruleKeyboard(created))
}

// generateRuleName строит имя правила из фраз и моделей, обрезая его до
// допустимой длины в символах.
func generateRuleName(queries, includeAny []string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = 64
	}
	base := strings.Join(trimmedList(queries), ", ")
	if inc := trimmedList(includeAny); len(inc) > 0 {
		if base != "" {
			base += " (" + strings.Join(inc, ", ") + ")"
		} else {
			base = strings.Join(inc, ", ")
		}
	}
	base = strings.TrimSpace(base)
	if base == "" {
		base = "Правило Kufar"
	}
	runes := []rune(base)
	if len(runes) > maxLen {
		base = string(runes[:maxLen])
	}
	return base
}

// handleEditCommand открывает меню редактирования собственного правила.
func (b *Bot) handleEditCommand(ctx context.Context, m *tgbotapi.Message, args string) error {
	if b == nil || m == nil || m.From == nil || m.Chat == nil {
		return nil
	}
	if b.svc == nil {
		return errors.New("telegram: сервис правил не настроен")
	}
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return b.sendText(m.Chat.ID, "Использование: /edit &lt;id правила&gt;.", nil)
	}
	ruleID, ok := parseStrictPositiveInt(fields[0])
	if !ok {
		return b.sendText(m.Chat.ID, "Некорректный ID правила.", nil)
	}
	rule, err := b.svc.GetRule(ctx, m.From.ID, int64(ruleID))
	if err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return b.sendText(m.Chat.ID, "Правило не найдено.", nil)
		}
		slog.Warn("не удалось загрузить правило для редактирования", "rule_id", ruleID)
		return b.sendText(m.Chat.ID, "Не удалось открыть правило. Попробуйте позже.", nil)
	}
	if len(fields) >= 2 {
		b.clearDialog(m.From.ID)
		return b.startEditField(ctx, nil, m.Chat.ID, m.From.ID, rule.ID, strings.ToLower(fields[1]), "")
	}
	b.clearDialog(m.From.ID)
	return b.sendEditMenu(m.Chat.ID, rule)
}

// sendEditMenu отправляет карточку правила и inline-меню доступных полей.
func (b *Bot) sendEditMenu(chatID int64, rule model.Rule) error {
	text := formatRuleCard(rule) + "\n\nЧто изменить?"
	markup := editMenuKeyboard(rule.ID)
	return b.sendText(chatID, text, &markup)
}

func editMenuKeyboard(ruleID int64) tgbotapi.InlineKeyboardMarkup {
	id := strconv.FormatInt(ruleID, 10)
	btn := func(text, field string) tgbotapi.InlineKeyboardButton {
		return tgbotapi.NewInlineKeyboardButtonData(text, cbEditPrefix+field+":"+id)
	}
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(btn("Фразы", "queries"), btn("Любое из", "include")),
		tgbotapi.NewInlineKeyboardRow(btn("Исключить", "exclude"), btn("Цена", "price")),
		tgbotapi.NewInlineKeyboardRow(btn("География", "geo"), btn("Интервал", "int")),
		tgbotapi.NewInlineKeyboardRow(btn("Категория", "cat"), btn("Состояние", "cond")),
		tgbotapi.NewInlineKeyboardRow(btn("Продавец", "seller"), btn("Только с фото", "photo")),
		tgbotapi.NewInlineKeyboardRow(btn("Доставка", "delivery"), btn("Обмен", "exchange")),
	)
}

// handleCatCommand показывает подходящие категории Kufar с их ID.
func (b *Bot) handleCatCommand(ctx context.Context, m *tgbotapi.Message, args string) error {
	if b == nil || m == nil || m.Chat == nil {
		return nil
	}
	if b.svc == nil {
		return errors.New("telegram: сервис правил не настроен")
	}
	categories, err := b.svc.Categories(ctx)
	if err != nil {
		slog.Warn("не удалось получить категории Kufar")
		return b.sendText(m.Chat.ID, "Не удалось получить категории Kufar. Попробуйте позже.", nil)
	}
	query := strings.ToLower(strings.TrimSpace(args))
	matched := make([]kufar.Category, 0, len(categories))
	for _, cat := range categories {
		if query == "" ||
			strings.Contains(strings.ToLower(cat.ID), query) ||
			strings.Contains(strings.ToLower(cat.Name), query) ||
			strings.Contains(strings.ToLower(cat.ParentName), query) {
			matched = append(matched, cat)
		}
	}
	if len(matched) == 0 {
		return b.sendText(m.Chat.ID, "Категории не найдены. Попробуйте другой запрос.", nil)
	}
	const maxShown = 30
	show := matched
	truncated := false
	if len(show) > maxShown {
		show = show[:maxShown]
		truncated = true
	}
	var sb strings.Builder
	if query == "" {
		sb.WriteString("<b>Категории Kufar</b>")
	} else {
		fmt.Fprintf(&sb, "<b>Категории по запросу «%s»</b>", html.EscapeString(strings.TrimSpace(args)))
	}
	for _, cat := range show {
		label := strings.TrimSpace(cat.Name)
		if parent := strings.TrimSpace(cat.ParentName); parent != "" {
			label = parent + " / " + label
		}
		fmt.Fprintf(&sb, "\n%s — %s", html.EscapeString(strings.TrimSpace(cat.ID)), html.EscapeString(label))
	}
	if truncated {
		fmt.Fprintf(&sb, "\n… и ещё %d, уточните запрос.", len(matched)-maxShown)
	}
	return b.sendText(m.Chat.ID, sb.String(), nil)
}

// handleCancelCommand сбрасывает диалог только вызывающего пользователя.
func (b *Bot) handleCancelCommand(m *tgbotapi.Message) error {
	if b == nil || m == nil || m.From == nil || m.Chat == nil {
		return nil
	}
	if b.clearDialog(m.From.ID) {
		return b.sendText(m.Chat.ID, "Диалог отменён.", nil)
	}
	return b.sendText(m.Chat.ID, "Активного диалога нет.", nil)
}

// handleDialogText продолжает активный диалог пользователя. Возвращает false,
// если диалога нет и сообщение должно обработать другое расширение.
func (b *Bot) handleDialogText(ctx context.Context, m *tgbotapi.Message, user model.User) (bool, error) {
	if b == nil || m == nil || m.From == nil || m.Chat == nil {
		return false, nil
	}
	userID := m.From.ID
	st, ok := b.snapshotDialog(userID)
	if !ok {
		return false, nil
	}
	switch st.mode {
	case dialogModeQuiet:
		return true, b.quietCommand(userID, m.Text)
	case dialogModeDrop:
		return true, b.saveDrop(ctx, userID, st.ruleID, m.Text)
	case dialogModeAdd:
		return true, b.handleAddDialogText(ctx, m, userID, st)
	case dialogModeEdit:
		return true, b.handleEditDialogText(ctx, m, userID, st)
	default:
		b.clearDialog(userID)
		return false, nil
	}
}

func (b *Bot) handleAddDialogText(ctx context.Context, m *tgbotapi.Message, userID int64, st dialogState) error {
	chatID := m.Chat.ID
	lim := b.limits()
	text := strings.TrimSpace(m.Text)

	switch st.step {
	case stepQueries:
		queries, err := parseQueriesInput(text, lim)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		if !b.updateDialog(userID, func(s *dialogState) {
			if s.mode == dialogModeAdd && s.step == stepQueries {
				s.draft.Queries = queries
				s.step = stepInclude
			}
		}) {
			return nil
		}
		return b.sendIncludePrompt(chatID)

	case stepInclude:
		keywords, err := parseOptionalKeywords(text, lim)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		if !b.updateDialog(userID, func(s *dialogState) {
			if s.mode == dialogModeAdd && s.step == stepInclude {
				s.draft.IncludeAny = keywords
				s.step = stepExclude
			}
		}) {
			return nil
		}
		return b.sendExcludePrompt(chatID)

	case stepExclude:
		keywords, err := parseOptionalKeywords(text, lim)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		if !b.updateDialog(userID, func(s *dialogState) {
			if s.mode == dialogModeAdd && s.step == stepExclude {
				s.draft.ExcludeAny = keywords
				s.step = stepPrice
			}
		}) {
			return nil
		}
		return b.sendPricePrompt(chatID)

	case stepPrice:
		priceMin, priceMax, err := parsePriceInput(text)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		if !b.updateDialog(userID, func(s *dialogState) {
			if s.mode == dialogModeAdd && s.step == stepPrice {
				s.draft.PriceMinKopecks = priceMin
				s.draft.PriceMaxKopecks = priceMax
				s.step = stepGeo
			}
		}) {
			return nil
		}
		return b.sendGeoPrompt(chatID)

	case stepGeo:
		return b.sendText(chatID, "Выберите регион кнопками ниже.", nil)

	case stepAreas:
		return b.sendText(chatID, "Выберите город или район кнопками ниже.", nil)

	case stepInterval:
		seconds, err := parseIntervalInput(text, lim.MinIntervalSeconds)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		if !b.updateDialog(userID, func(s *dialogState) {
			if s.mode == dialogModeAdd && s.step == stepInterval {
				s.draft.IntervalSeconds = seconds
				s.step = stepConfirm
			}
		}) {
			return nil
		}
		updated, ok := b.snapshotDialog(userID)
		if !ok {
			return nil
		}
		return b.sendConfirmCard(chatID, updated.draft)

	case stepConfirm:
		if text == "" {
			return b.sendText(chatID, "Подтвердите сохранение кнопками ниже.", nil)
		}
		lower := strings.ToLower(text)
		if lower == "да" || lower == "сохранить" || lower == "подтвердить" {
			return b.confirmAddDialog(ctx, chatID, userID, nil, nil)
		}
		return b.sendText(chatID, "Подтвердите сохранение кнопкой «Сохранить» или отмените диалог.", nil)

	default:
		return b.sendText(chatID, "Диалог устарел. Начните заново командой /add.", nil)
	}
}

func (b *Bot) handleEditDialogText(ctx context.Context, m *tgbotapi.Message, userID int64, st dialogState) error {
	chatID := m.Chat.ID
	lim := b.limits()
	text := strings.TrimSpace(m.Text)
	ruleID := st.ruleID

	if st.editField == "" {
		switch st.step {
		case stepGeo:
			return b.sendText(chatID, "Выберите регион кнопками ниже.", nil)
		case stepAreas:
			return b.sendText(chatID, "Выберите город или район кнопками ниже.", nil)
		default:
			b.clearDialog(userID)
			return b.sendText(chatID, "Диалог устарел. Откройте /edit &lt;id&gt; заново.", nil)
		}
	}

	switch st.editField {
	case "queries", "query":
		queries, err := parseQueriesInput(text, lim)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		return b.runEditPrompt(ctx, chatID, userID, ruleID, func(r *model.Rule) error {
			r.Queries = queries
			return nil
		})
	case "include", "include_any":
		keywords, err := parseOptionalKeywords(text, lim)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		return b.runEditPrompt(ctx, chatID, userID, ruleID, func(r *model.Rule) error {
			r.IncludeAny = keywords
			return nil
		})
	case "exclude", "exclude_any":
		keywords, err := parseOptionalKeywords(text, lim)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		return b.runEditPrompt(ctx, chatID, userID, ruleID, func(r *model.Rule) error {
			r.ExcludeAny = keywords
			return nil
		})
	case "price":
		priceMin, priceMax, err := parsePriceInput(text)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		return b.runEditPrompt(ctx, chatID, userID, ruleID, func(r *model.Rule) error {
			r.PriceMinKopecks = priceMin
			r.PriceMaxKopecks = priceMax
			return nil
		})
	case "category", "cat":
		category, err := parseCategoryInput(text)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		return b.runEditPrompt(ctx, chatID, userID, ruleID, func(r *model.Rule) error {
			r.Category = category
			return nil
		})
	case "condition", "cond":
		condition, err := parseConditionInput(text)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		return b.runEditPrompt(ctx, chatID, userID, ruleID, func(r *model.Rule) error {
			r.Condition = condition
			return nil
		})
	case "seller":
		seller, err := parseSellerInput(text)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		return b.runEditPrompt(ctx, chatID, userID, ruleID, func(r *model.Rule) error {
			r.Seller = seller
			return nil
		})
	case "interval", "int":
		seconds, err := parseIntervalInput(text, lim.MinIntervalSeconds)
		if err != nil {
			return b.sendText(chatID, err.Error(), nil)
		}
		return b.runEditPrompt(ctx, chatID, userID, ruleID, func(r *model.Rule) error {
			r.IntervalSeconds = seconds
			return nil
		})
	case "geo":
		return b.sendText(chatID, "Выберите регион кнопками ниже.", nil)
	default:
		b.clearDialog(userID)
		return b.sendText(chatID, "Неизвестное поле редактирования. Откройте /edit &lt;id&gt; заново.", nil)
	}
}

// runEditPrompt применяет введённое значение через Service.UpdateRule и
// завершает диалог редактирования только при успехе.
func (b *Bot) runEditPrompt(ctx context.Context, chatID, userID, ruleID int64, mutate func(*model.Rule) error) error {
	updated, err := b.applyRuleEdit(ctx, userID, ruleID, mutate)
	if err != nil {
		return b.replyEditError(chatID, err)
	}
	b.clearDialog(userID)
	return b.sendRuleEditResult(ctx, chatID, userID, ruleID, updated)
}

// sendRuleEditResult отправляет карточку изменённого правила и сразу
// показывает текущие подходящие лоты (как «Показать сейчас»), не меняя seen
// и строгую отсечку уведомлений по baseline. Сбой разового поиска не отменяет
// уже сохранённую правку.
func (b *Bot) sendRuleEditResult(ctx context.Context, chatID, ownerID, ruleID int64, updated model.Rule) error {
	if err := b.sendText(chatID, formatRuleCard(updated), ruleKeyboard(updated)); err != nil {
		return err
	}
	rule, ads, err := b.showRule(ctx, ownerID, ruleID)
	if err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return nil
		}
		if errors.Is(err, errRuleSearchFailed) {
			return b.sendText(chatID, "Правило сохранено, но сейчас не удалось проверить подходящие лоты. Нажмите «Показать сейчас» позже.", nil)
		}
		return err
	}
	return b.sendSearchResults(ownerID, rule, ads)
}

func (b *Bot) applyRuleEdit(ctx context.Context, ownerID, ruleID int64, mutate func(*model.Rule) error) (model.Rule, error) {
	if b == nil || b.svc == nil {
		return model.Rule{}, errors.New("telegram: сервис правил не настроен")
	}
	rule, err := b.svc.GetRule(ctx, ownerID, ruleID)
	if err != nil {
		return model.Rule{}, err
	}
	if err := mutate(&rule); err != nil {
		return model.Rule{}, err
	}
	return b.svc.UpdateRule(ctx, ownerID, rule)
}

func editErrorMessage(err error) (answer, text string) {
	switch {
	case errors.Is(err, rules.ErrNotFound):
		return "Правило не найдено", "Правило не найдено."
	case errors.Is(err, rules.ErrValidation):
		return "Проверьте параметры", "Не удалось сохранить правило: " + err.Error()
	default:
		return "Ошибка сохранения", "Не удалось сохранить правило. Попробуйте позже."
	}
}

func (b *Bot) replyEditError(chatID int64, err error) error {
	if !errors.Is(err, rules.ErrNotFound) && !errors.Is(err, rules.ErrValidation) {
		slog.Warn("не удалось обновить правило")
	}
	_, msg := editErrorMessage(err)
	return b.sendText(chatID, msg, nil)
}

func (b *Bot) createRuleErrorMessage(err error) (answer, text string) {
	lim := b.limits()
	switch {
	case errors.Is(err, rules.ErrQuotaExceeded):
		return "Превышен лимит правил",
			fmt.Sprintf("Достигнут лимит правил: не больше %d на пользователя. Удалите старое правило и попробуйте снова.", lim.MaxRulesPerUser)
	case errors.Is(err, rules.ErrValidation):
		return "Проверьте параметры", "Не удалось сохранить правило: " + err.Error()
	default:
		slog.Warn("не удалось создать правило")
		return "Ошибка сохранения", "Не удалось сохранить правило. Попробуйте позже."
	}
}

// handleDialogCallback маршрутизирует callback-кнопки диалогов и меню правки.
func (b *Bot) handleDialogCallback(ctx context.Context, q *tgbotapi.CallbackQuery, user model.User) (bool, error) {
	if q == nil || q.From == nil {
		return false, nil
	}
	data := q.Data
	if strings.HasPrefix(data, "dlg:") {
		return true, b.handleDlgCallback(ctx, q, user)
	}
	if strings.HasPrefix(data, cbEditPrefix) {
		return true, b.handleEditCallback(ctx, q, user)
	}
	return false, nil
}

func (b *Bot) answerMalformedDialog(q *tgbotapi.CallbackQuery) error {
	return b.tg.AnswerCallback(q.ID, "Некорректные данные кнопки")
}

func (b *Bot) handleDlgCallback(ctx context.Context, q *tgbotapi.CallbackQuery, user model.User) error {
	data := q.Data
	ownerID := callbackOwnerID(q, user)

	switch {
	case data == cbDlgSkip:
		return b.handleDlgSkip(ctx, q, ownerID)
	case data == cbDlgConfirm:
		return b.handleDlgConfirm(ctx, q, ownerID)
	case data == cbDlgCancel:
		return b.handleDlgCancel(q, ownerID)
	case strings.HasPrefix(data, cbDlgGeo):
		return b.handleDlgGeo(ctx, q, ownerID, data[len(cbDlgGeo):])
	case strings.HasPrefix(data, cbDlgArea):
		return b.handleDlgArea(ctx, q, ownerID, data[len(cbDlgArea):])
	case strings.HasPrefix(data, cbDlgInt):
		return b.handleDlgInt(ctx, q, ownerID, data[len(cbDlgInt):])
	default:
		return b.answerMalformedDialog(q)
	}
}

func (b *Bot) handleDlgCancel(q *tgbotapi.CallbackQuery, ownerID int64) error {
	if !b.clearDialog(ownerID) {
		return b.tg.AnswerCallback(q.ID, "Диалог не найден")
	}
	if err := b.tg.AnswerCallback(q.ID, "Отменено"); err != nil {
		return err
	}
	chatID := callbackChatID(q, ownerID)
	return b.sendText(chatID, "Диалог отменён.", nil)
}

func (b *Bot) handleDlgSkip(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID int64) error {
	st, ok := b.snapshotDialog(ownerID)
	if !ok {
		return b.tg.AnswerCallback(q.ID, "Диалог не найден")
	}
	chatID := callbackChatID(q, ownerID)

	if st.mode == dialogModeEdit {
		switch st.editField {
		case "include", "include_any":
			return b.applyEditCallback(ctx, q, ownerID, chatID, st.ruleID, func(r *model.Rule) error {
				r.IncludeAny = nil
				return nil
			})
		case "exclude", "exclude_any":
			return b.applyEditCallback(ctx, q, ownerID, chatID, st.ruleID, func(r *model.Rule) error {
				r.ExcludeAny = nil
				return nil
			})
		case "price":
			return b.applyEditCallback(ctx, q, ownerID, chatID, st.ruleID, func(r *model.Rule) error {
				r.PriceMinKopecks = nil
				r.PriceMaxKopecks = nil
				return nil
			})
		case "category", "cat":
			return b.applyEditCallback(ctx, q, ownerID, chatID, st.ruleID, func(r *model.Rule) error {
				r.Category = ""
				return nil
			})
		case "":
			if st.step == stepAreas && st.regionID > 0 {
				regionID := st.regionID
				return b.applyEditCallback(ctx, q, ownerID, chatID, st.ruleID, func(r *model.Rule) error {
					r.Region = &regionID
					r.Areas = nil
					return nil
				})
			}
		}
		return b.tg.AnswerCallback(q.ID, "Пропуск здесь недоступен")
	}

	switch st.step {
	case stepInclude:
		if !b.updateDialog(ownerID, func(s *dialogState) {
			if s.mode == dialogModeAdd && s.step == stepInclude {
				s.draft.IncludeAny = nil
				s.step = stepExclude
			}
		}) {
			return b.tg.AnswerCallback(q.ID, "Диалог не найден")
		}
		if err := b.tg.AnswerCallback(q.ID, "Пропущено"); err != nil {
			return err
		}
		return b.sendExcludePrompt(chatID)
	case stepExclude:
		if !b.updateDialog(ownerID, func(s *dialogState) {
			if s.mode == dialogModeAdd && s.step == stepExclude {
				s.draft.ExcludeAny = nil
				s.step = stepPrice
			}
		}) {
			return b.tg.AnswerCallback(q.ID, "Диалог не найден")
		}
		if err := b.tg.AnswerCallback(q.ID, "Пропущено"); err != nil {
			return err
		}
		return b.sendPricePrompt(chatID)
	case stepPrice:
		if !b.updateDialog(ownerID, func(s *dialogState) {
			if s.mode == dialogModeAdd && s.step == stepPrice {
				s.draft.PriceMinKopecks = nil
				s.draft.PriceMaxKopecks = nil
				s.step = stepGeo
			}
		}) {
			return b.tg.AnswerCallback(q.ID, "Диалог не найден")
		}
		if err := b.tg.AnswerCallback(q.ID, "Пропущено"); err != nil {
			return err
		}
		return b.sendGeoPrompt(chatID)
	case stepAreas:
		if st.regionID <= 0 {
			return b.tg.AnswerCallback(q.ID, "Сначала выберите регион")
		}
		if !b.updateDialog(ownerID, func(s *dialogState) {
			if s.mode == dialogModeAdd && s.step == stepAreas {
				s.draft.Areas = nil
				s.step = stepInterval
			}
		}) {
			return b.tg.AnswerCallback(q.ID, "Диалог не найден")
		}
		if err := b.tg.AnswerCallback(q.ID, "Область выбрана"); err != nil {
			return err
		}
		return b.sendIntervalPrompt(chatID)
	case stepQueries:
		if err := b.tg.AnswerCallback(q.ID, "Введите поисковые фразы"); err != nil {
			return err
		}
		return b.sendText(chatID, "Введите хотя бы одну поисковую фразу.", nil)
	default:
		return b.tg.AnswerCallback(q.ID, "Пропуск здесь недоступен")
	}
}

func (b *Bot) handleDlgGeo(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID int64, param string) error {
	st, ok := b.snapshotDialog(ownerID)
	if !ok {
		return b.tg.AnswerCallback(q.ID, "Диалог не найден")
	}
	chatID := callbackChatID(q, ownerID)

	if param == "all" {
		if st.mode == dialogModeAdd {
			if st.step != stepGeo {
				return b.tg.AnswerCallback(q.ID, "Сейчас выбор региона недоступен")
			}
			if !b.updateDialog(ownerID, func(s *dialogState) {
				if s.mode == dialogModeAdd && s.step == stepGeo {
					s.draft.Region = nil
					s.draft.Areas = nil
					s.regionID = 0
					s.step = stepInterval
				}
			}) {
				return b.tg.AnswerCallback(q.ID, "Диалог не найден")
			}
			if err := b.tg.AnswerCallback(q.ID, "Беларусь"); err != nil {
				return err
			}
			return b.sendIntervalPrompt(chatID)
		}
		if st.mode == dialogModeEdit && st.step == stepGeo {
			return b.applyEditCallback(ctx, q, ownerID, chatID, st.ruleID, func(r *model.Rule) error {
				r.Region = nil
				r.Areas = nil
				return nil
			})
		}
		return b.tg.AnswerCallback(q.ID, "Сейчас выбор региона недоступен")
	}

	regionID, ok := parseStrictPositiveInt(param)
	if !ok {
		return b.answerMalformedDialog(q)
	}
	if _, exists := kufar.RegionByID(regionID); !exists {
		return b.tg.AnswerCallback(q.ID, "Неизвестный регион")
	}
	if st.mode == dialogModeAdd {
		if st.step != stepGeo {
			return b.tg.AnswerCallback(q.ID, "Сейчас выбор региона недоступен")
		}
		if !b.updateDialog(ownerID, func(s *dialogState) {
			if s.mode == dialogModeAdd && s.step == stepGeo {
				region := regionID
				s.draft.Region = &region
				s.draft.Areas = nil
				s.regionID = regionID
				s.step = stepAreas
			}
		}) {
			return b.tg.AnswerCallback(q.ID, "Диалог не найден")
		}
		if err := b.tg.AnswerCallback(q.ID, "Регион выбран"); err != nil {
			return err
		}
		return b.sendAreaPrompt(chatID, regionID)
	}
	if st.mode == dialogModeEdit && st.step == stepGeo {
		if !b.updateDialog(ownerID, func(s *dialogState) {
			if s.mode == dialogModeEdit && s.step == stepGeo {
				s.regionID = regionID
				s.step = stepAreas
			}
		}) {
			return b.tg.AnswerCallback(q.ID, "Диалог не найден")
		}
		if err := b.tg.AnswerCallback(q.ID, "Регион выбран"); err != nil {
			return err
		}
		return b.sendAreaPrompt(chatID, regionID)
	}
	return b.tg.AnswerCallback(q.ID, "Сейчас выбор региона недоступен")
}

func (b *Bot) handleDlgArea(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID int64, param string) error {
	st, ok := b.snapshotDialog(ownerID)
	if !ok {
		return b.tg.AnswerCallback(q.ID, "Диалог не найден")
	}
	if st.step != stepAreas || st.regionID <= 0 {
		return b.tg.AnswerCallback(q.ID, "Сначала выберите регион")
	}
	regionID := st.regionID
	if _, exists := kufar.RegionByID(regionID); !exists {
		return b.tg.AnswerCallback(q.ID, "Неизвестный регион")
	}
	chatID := callbackChatID(q, ownerID)

	wholeRegion := param == "all" || param == "0"
	var areaID int
	if !wholeRegion {
		parsed, ok := parseStrictPositiveInt(param)
		if !ok {
			return b.answerMalformedDialog(q)
		}
		if _, exists := kufar.AreaByID(regionID, parsed); !exists {
			return b.tg.AnswerCallback(q.ID, "Неизвестный район")
		}
		areaID = parsed
	}

	if st.mode == dialogModeEdit {
		return b.applyEditCallback(ctx, q, ownerID, chatID, st.ruleID, func(r *model.Rule) error {
			region := regionID
			r.Region = &region
			if wholeRegion {
				r.Areas = nil
			} else {
				r.Areas = []int{areaID}
			}
			return nil
		})
	}
	if st.mode != dialogModeAdd {
		return b.answerMalformedDialog(q)
	}
	if !b.updateDialog(ownerID, func(s *dialogState) {
		if s.mode == dialogModeAdd && s.step == stepAreas && s.regionID == regionID {
			if wholeRegion {
				s.draft.Areas = nil
			} else {
				s.draft.Areas = []int{areaID}
			}
			s.step = stepInterval
		}
	}) {
		return b.tg.AnswerCallback(q.ID, "Диалог не найден")
	}
	if err := b.tg.AnswerCallback(q.ID, "География выбрана"); err != nil {
		return err
	}
	return b.sendIntervalPrompt(chatID)
}

func (b *Bot) handleDlgInt(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID int64, param string) error {
	seconds, ok := parseStrictPositiveInt(param)
	if !ok {
		return b.answerMalformedDialog(q)
	}
	st, ok := b.snapshotDialog(ownerID)
	if !ok {
		return b.tg.AnswerCallback(q.ID, "Диалог не найден")
	}
	lim := b.limits()
	if seconds < lim.MinIntervalSeconds || seconds > maxRuleIntervalSeconds {
		msg := fmt.Sprintf("Интервал должен быть от %s до %s.", formatIntervalDuration(lim.MinIntervalSeconds), formatIntervalDuration(maxRuleIntervalSeconds))
		if err := b.tg.AnswerCallback(q.ID, msg); err != nil {
			return err
		}
		return b.sendText(callbackChatID(q, ownerID), msg, nil)
	}
	chatID := callbackChatID(q, ownerID)

	if st.mode == dialogModeEdit {
		if st.step != stepInterval {
			return b.tg.AnswerCallback(q.ID, "Сейчас выбор интервала недоступен")
		}
		return b.applyEditCallback(ctx, q, ownerID, chatID, st.ruleID, func(r *model.Rule) error {
			r.IntervalSeconds = seconds
			return nil
		})
	}
	if st.mode != dialogModeAdd || st.step != stepInterval {
		return b.tg.AnswerCallback(q.ID, "Сейчас выбор интервала недоступен")
	}
	if !b.updateDialog(ownerID, func(s *dialogState) {
		if s.mode == dialogModeAdd && s.step == stepInterval {
			s.draft.IntervalSeconds = seconds
			s.step = stepConfirm
		}
	}) {
		return b.tg.AnswerCallback(q.ID, "Диалог не найден")
	}
	updated, ok := b.snapshotDialog(ownerID)
	if !ok {
		return b.tg.AnswerCallback(q.ID, "Диалог не найден")
	}
	if err := b.tg.AnswerCallback(q.ID, "Интервал выбран"); err != nil {
		return err
	}
	return b.sendConfirmCard(chatID, updated.draft)
}

func (b *Bot) handleDlgConfirm(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID int64) error {
	chatID := callbackChatID(q, ownerID)
	st, ok := b.takeDialog(ownerID, func(s *dialogState) bool {
		return s.mode == dialogModeAdd && s.step == stepConfirm
	})
	if !ok {
		return b.tg.AnswerCallback(q.ID, "Диалог не найден")
	}
	return b.confirmAddDialog(ctx, chatID, ownerID, q, &st)
}

func (b *Bot) confirmAddDialog(ctx context.Context, chatID, ownerID int64, q *tgbotapi.CallbackQuery, st *dialogState) error {
	if st == nil {
		taken, ok := b.takeDialog(ownerID, func(s *dialogState) bool {
			return s.mode == dialogModeAdd && s.step == stepConfirm
		})
		if !ok {
			if q != nil {
				return b.tg.AnswerCallback(q.ID, "Диалог не найден")
			}
			return b.sendText(chatID, "Диалог не найден.", nil)
		}
		st = &taken
	}
	if b.svc == nil {
		return errors.New("telegram: сервис правил не настроен")
	}
	lim := b.limits()
	rule := cloneRule(st.draft)
	rule.OwnerID = ownerID
	rule.Enabled = true
	if len(rule.Queries) == 0 {
		// На всякий случай не отправляем заведомо невалидное правило в сервис.
		_, msg := b.createRuleErrorMessage(fmt.Errorf("%w: нужна хотя бы одна поисковая фраза", rules.ErrValidation))
		if q != nil {
			if err := b.tg.AnswerCallback(q.ID, "Проверьте параметры"); err != nil {
				return err
			}
		}
		return b.sendText(chatID, msg, nil)
	}
	if rule.IntervalSeconds == 0 {
		rule.IntervalSeconds = lim.DefaultIntervalSeconds
	}
	if strings.TrimSpace(rule.Name) == "" {
		rule.Name = generateRuleName(rule.Queries, rule.IncludeAny, lim.MaxNameLength)
	}
	created, err := b.svc.CreateRule(ctx, ownerID, rule)
	if err != nil {
		answer, msg := b.createRuleErrorMessage(err)
		if q != nil {
			if aerr := b.tg.AnswerCallback(q.ID, answer); aerr != nil {
				return aerr
			}
		}
		return b.sendText(chatID, msg, nil)
	}
	if q != nil {
		if err := b.tg.AnswerCallback(q.ID, "Правило создано"); err != nil {
			return err
		}
	}
	return b.sendText(chatID, formatRuleCard(created), ruleKeyboard(created))
}

// handleEditCallback обрабатывает callback-кнопки меню редактирования.
func (b *Bot) handleEditCallback(ctx context.Context, q *tgbotapi.CallbackQuery, user model.User) error {
	field, ruleID, value, ok := parseEditCallbackData(q.Data)
	if !ok {
		return b.answerMalformedDialog(q)
	}
	ownerID := callbackOwnerID(q, user)
	if b.svc == nil {
		return errors.New("telegram: сервис правил не настроен")
	}
	// Проверяем владение до любых изменений состояния диалога.
	if _, err := b.svc.GetRule(ctx, ownerID, ruleID); err != nil {
		if errors.Is(err, rules.ErrNotFound) {
			return b.answerRuleNotFound(q)
		}
		slog.Warn("не удалось проверить владение правилом", "rule_id", ruleID)
		return b.tg.AnswerCallback(q.ID, "Ошибка")
	}
	chatID := callbackChatID(q, ownerID)
	return b.startEditField(ctx, q, chatID, ownerID, ruleID, field, value)
}

func (b *Bot) answerCallbackIf(q *tgbotapi.CallbackQuery, text string) error {
	if q == nil {
		return nil
	}
	return b.tg.AnswerCallback(q.ID, text)
}

func (b *Bot) invalidEditValue(q *tgbotapi.CallbackQuery, chatID int64, err error) error {
	if aerr := b.answerCallbackIf(q, "Некорректное значение"); aerr != nil {
		return aerr
	}
	return b.sendText(chatID, err.Error(), nil)
}

// startEditField запускает правку одного поля для уже проверенного владельцем
// правила. Поля с выбором из значений применяются сразу, текстовые — ждут ввод.
func (b *Bot) startEditField(ctx context.Context, q *tgbotapi.CallbackQuery, chatID, ownerID, ruleID int64, field, value string) error {
	field = strings.ToLower(strings.TrimSpace(field))
	lim := b.limits()

	switch field {
	case "queries", "query":
		return b.startEditPrompt(q, chatID, ownerID, ruleID, "queries", "Введите новые поисковые фразы через «;».",
			"Введите значение", nil)
	case "include", "include_any":
		markup := skipKeyboard()
		return b.startEditPrompt(q, chatID, ownerID, ruleID, "include",
			"Введите слова «любое из» через запятую или пропустите, чтобы очистить.",
			"Введите значение", &markup)
	case "exclude", "exclude_any":
		markup := skipKeyboard()
		return b.startEditPrompt(q, chatID, ownerID, ruleID, "exclude",
			"Введите слова для исключения через запятую или пропустите, чтобы очистить.",
			"Введите значение", &markup)
	case "price":
		markup := skipKeyboard()
		return b.startEditPrompt(q, chatID, ownerID, ruleID, "price",
			"Введите цену: «до 300», «от 100 до 300», «100-300» или пропустите, чтобы убрать ограничение.",
			"Введите значение", &markup)
	case "cat", "category":
		return b.startEditPrompt(q, chatID, ownerID, ruleID, "category",
			"Введите ID категории (например, 16070). Список категорий: /cat &lt;текст&gt;.",
			"Введите значение", nil)
	case "geo":
		b.setDialog(ownerID, &dialogState{mode: dialogModeEdit, step: stepGeo, ruleID: ruleID, editField: "geo"})
		if err := b.answerCallbackIf(q, "Выберите регион"); err != nil {
			return err
		}
		return b.sendText(chatID, "Выберите географию правила:", geoKeyboard())
	case "int", "interval":
		b.setDialog(ownerID, &dialogState{mode: dialogModeEdit, step: stepInterval, ruleID: ruleID, editField: "interval"})
		if err := b.answerCallbackIf(q, "Выберите интервал"); err != nil {
			return err
		}
		return b.sendText(chatID,
			fmt.Sprintf("<b>Интервал фоновой проверки</b>\n\nМинимум %s, максимум %s. Выберите кнопкой или введите свой: <code>30м</code>, <code>1ч</code>, <code>6ч</code>.",
				formatIntervalDuration(lim.MinIntervalSeconds), formatIntervalDuration(maxRuleIntervalSeconds)),
			intervalKeyboard(lim))
	case "cond", "condition":
		if value != "" {
			condition, err := parseConditionInput(value)
			if err != nil {
				return b.invalidEditValue(q, chatID, err)
			}
			return b.applyEditField(ctx, q, chatID, ownerID, ruleID, "Состояние сохранено", func(r *model.Rule) error {
				r.Condition = condition
				return nil
			})
		}
		b.setDialog(ownerID, &dialogState{mode: dialogModeEdit, ruleID: ruleID, editField: "condition"})
		if err := b.answerCallbackIf(q, "Выберите состояние"); err != nil {
			return err
		}
		kb := conditionKeyboard(ruleID)
		return b.sendText(chatID, "Выберите состояние или напишите: любое, б/у, новое.", &kb)
	case "seller":
		if value != "" {
			seller, err := parseSellerInput(value)
			if err != nil {
				return b.invalidEditValue(q, chatID, err)
			}
			return b.applyEditField(ctx, q, chatID, ownerID, ruleID, "Продавец сохранён", func(r *model.Rule) error {
				r.Seller = seller
				return nil
			})
		}
		b.setDialog(ownerID, &dialogState{mode: dialogModeEdit, ruleID: ruleID, editField: "seller"})
		if err := b.answerCallbackIf(q, "Выберите продавца"); err != nil {
			return err
		}
		kb := sellerKeyboard(ruleID)
		return b.sendText(chatID, "Выберите продавца или напишите: любой, частный, компания.", &kb)
	case "photo", "photo_only":
		if value != "" {
			v, err := parseBoolValue(value)
			if err != nil {
				return b.invalidEditValue(q, chatID, err)
			}
			return b.applyEditField(ctx, q, chatID, ownerID, ruleID, "Сохранено", func(r *model.Rule) error {
				r.PhotoOnly = v
				return nil
			})
		}
		return b.applyEditField(ctx, q, chatID, ownerID, ruleID, "Сохранено", func(r *model.Rule) error {
			r.PhotoOnly = !r.PhotoOnly
			return nil
		})
	case "delivery", "dle", "kufar_delivery":
		if value != "" {
			v, err := parseBoolValue(value)
			if err != nil {
				return b.invalidEditValue(q, chatID, err)
			}
			return b.applyEditField(ctx, q, chatID, ownerID, ruleID, "Сохранено", func(r *model.Rule) error {
				r.KufarDelivery = v
				return nil
			})
		}
		return b.applyEditField(ctx, q, chatID, ownerID, ruleID, "Сохранено", func(r *model.Rule) error {
			r.KufarDelivery = !r.KufarDelivery
			return nil
		})
	case "exchange", "pse":
		if value != "" {
			v, err := parseBoolValue(value)
			if err != nil {
				return b.invalidEditValue(q, chatID, err)
			}
			return b.applyEditField(ctx, q, chatID, ownerID, ruleID, "Сохранено", func(r *model.Rule) error {
				r.Exchange = v
				return nil
			})
		}
		return b.applyEditField(ctx, q, chatID, ownerID, ruleID, "Сохранено", func(r *model.Rule) error {
			r.Exchange = !r.Exchange
			return nil
		})
	default:
		if err := b.answerCallbackIf(q, "Неизвестное поле"); err != nil {
			return err
		}
		return b.sendText(chatID, "Неизвестное поле редактирования.", nil)
	}
}

func (b *Bot) startEditPrompt(q *tgbotapi.CallbackQuery, chatID, ownerID, ruleID int64, field, prompt, answer string, markup *tgbotapi.InlineKeyboardMarkup) error {
	b.setDialog(ownerID, &dialogState{mode: dialogModeEdit, ruleID: ruleID, editField: field})
	if err := b.answerCallbackIf(q, answer); err != nil {
		return err
	}
	return b.sendText(chatID, prompt, markup)
}

func (b *Bot) applyEditField(ctx context.Context, q *tgbotapi.CallbackQuery, chatID, ownerID, ruleID int64, answer string, mutate func(*model.Rule) error) error {
	updated, err := b.applyRuleEdit(ctx, ownerID, ruleID, mutate)
	if err != nil {
		ans, msg := editErrorMessage(err)
		if aerr := b.answerCallbackIf(q, ans); aerr != nil {
			return aerr
		}
		return b.sendText(chatID, msg, nil)
	}
	b.clearDialog(ownerID)
	if err := b.answerCallbackIf(q, answer); err != nil {
		return err
	}
	return b.sendRuleEditResult(ctx, chatID, ownerID, ruleID, updated)
}

func (b *Bot) applyEditCallback(ctx context.Context, q *tgbotapi.CallbackQuery, ownerID, chatID, ruleID int64, mutate func(*model.Rule) error) error {
	updated, err := b.applyRuleEdit(ctx, ownerID, ruleID, mutate)
	if err != nil {
		answer, msg := editErrorMessage(err)
		if aerr := b.answerCallbackIf(q, answer); aerr != nil {
			return aerr
		}
		return b.sendText(chatID, msg, nil)
	}
	b.clearDialog(ownerID)
	if err := b.answerCallbackIf(q, "Сохранено"); err != nil {
		return err
	}
	return b.sendRuleEditResult(ctx, chatID, ownerID, ruleID, updated)
}

// parseEditCallbackData разбирает "edit:<field>:<ruleID>[:<value>]".
func parseEditCallbackData(data string) (field string, ruleID int64, value string, ok bool) {
	if !strings.HasPrefix(data, cbEditPrefix) {
		return "", 0, "", false
	}
	rest := data[len(cbEditPrefix):]
	parts := strings.Split(rest, ":")
	if len(parts) < 2 {
		return "", 0, "", false
	}
	field = strings.ToLower(strings.TrimSpace(parts[0]))
	if field == "" {
		return "", 0, "", false
	}
	id, okID := parseStrictPositiveInt(parts[1])
	if !okID {
		return "", 0, "", false
	}
	if len(parts) > 2 {
		value = strings.Join(parts[2:], ":")
	}
	return field, int64(id), value, true
}

// parseStrictPositiveInt разбирает положительное целое без знака и
// ведущих нулей, чтобы поддельные callback-данные отклонялись.
func parseStrictPositiveInt(raw string) (int, bool) {
	if raw == "" || raw[0] == '0' || raw[0] == '+' || raw[0] == '-' {
		return 0, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 || int64(int(value)) != value {
		return 0, false
	}
	return int(value), true
}

func parseQueriesInput(text string, lim config.Limits) ([]string, error) {
	rawParts := strings.FieldsFunc(text, func(r rune) bool {
		return r == ';' || r == '\n' || r == '\r'
	})
	queries := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		if q := strings.TrimSpace(part); q != "" {
			queries = append(queries, q)
		}
	}
	if len(queries) == 0 {
		return nil, errors.New("Введите хотя бы одну поисковую фразу.")
	}
	if len(queries) > lim.MaxQueriesPerRule {
		return nil, fmt.Errorf("Слишком много поисковых фраз: максимум %d.", lim.MaxQueriesPerRule)
	}
	for _, q := range queries {
		if utf8.RuneCountInString(q) > lim.MaxQueryLength {
			return nil, fmt.Errorf("Поисковая фраза слишком длинная: максимум %d символов.", lim.MaxQueryLength)
		}
	}
	return queries, nil
}

func isSkipText(text string) bool {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "-", "—", "–", "нет", "пропустить", "пропуск", "skip", "без ограничений":
		return true
	}
	return false
}

func parseOptionalKeywords(text string, lim config.Limits) ([]string, error) {
	if isSkipText(text) {
		return nil, nil
	}
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("Введите слова через запятую или нажмите «Пропустить».")
	}
	rawParts := strings.FieldsFunc(text, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	})
	keywords := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		if word := strings.TrimSpace(part); word != "" {
			keywords = append(keywords, word)
		}
	}
	if len(keywords) == 0 {
		return nil, errors.New("Введите слова через запятую или нажмите «Пропустить».")
	}
	if len(keywords) > lim.MaxKeywordsPerList {
		return nil, fmt.Errorf("Слишком много слов: максимум %d.", lim.MaxKeywordsPerList)
	}
	for _, word := range keywords {
		if utf8.RuneCountInString(word) > lim.MaxKeywordLength {
			return nil, fmt.Errorf("Слово слишком длинное: максимум %d символов.", lim.MaxKeywordLength)
		}
	}
	return keywords, nil
}

// parsePriceInput разбирает "до 300", "от 100 до 300", "100-300" и
// возвращает границы в копейках. Пустая цена задаётся пропуском.
func parsePriceInput(text string) (*int64, *int64, error) {
	normalized := strings.ToLower(strings.TrimSpace(text))
	normalized = strings.ReplaceAll(normalized, "—", "-")
	normalized = strings.ReplaceAll(normalized, "–", "-")
	normalized = strings.Join(strings.Fields(normalized), " ")

	if isSkipText(normalized) {
		return nil, nil, nil
	}
	if normalized == "" {
		return nil, nil, errors.New("Введите цену: «до 300», «от 100 до 300», «100-300» или нажмите «Пропустить».")
	}

	const badPrice = "Некорректная цена. Введите «до 300», «от 100 до 300» или «100-300»."
	var minPtr, maxPtr *int64

	switch {
	case strings.HasPrefix(normalized, "до "):
		value, err := parseBynToKopecks(strings.TrimSpace(strings.TrimPrefix(normalized, "до ")))
		if err != nil {
			return nil, nil, errors.New(badPrice)
		}
		maxPtr = &value
	case strings.HasPrefix(normalized, "от "):
		rest := strings.TrimSpace(strings.TrimPrefix(normalized, "от "))
		if idx := strings.Index(rest, " до "); idx >= 0 {
			minValue, err := parseBynToKopecks(strings.TrimSpace(rest[:idx]))
			if err != nil {
				return nil, nil, errors.New(badPrice)
			}
			maxValue, err := parseBynToKopecks(strings.TrimSpace(rest[idx+len(" до "):]))
			if err != nil {
				return nil, nil, errors.New(badPrice)
			}
			minPtr, maxPtr = &minValue, &maxValue
		} else {
			minValue, err := parseBynToKopecks(rest)
			if err != nil {
				return nil, nil, errors.New(badPrice)
			}
			minPtr = &minValue
		}
	case strings.Contains(normalized, " до "):
		idx := strings.Index(normalized, " до ")
		minValue, err := parseBynToKopecks(strings.TrimSpace(normalized[:idx]))
		if err != nil {
			return nil, nil, errors.New(badPrice)
		}
		maxValue, err := parseBynToKopecks(strings.TrimSpace(normalized[idx+len(" до "):]))
		if err != nil {
			return nil, nil, errors.New(badPrice)
		}
		minPtr, maxPtr = &minValue, &maxValue
	case strings.Count(normalized, "-") == 1:
		parts := strings.SplitN(normalized, "-", 2)
		minValue, err := parseBynToKopecks(strings.TrimSpace(parts[0]))
		if err != nil {
			return nil, nil, errors.New(badPrice)
		}
		maxValue, err := parseBynToKopecks(strings.TrimSpace(parts[1]))
		if err != nil {
			return nil, nil, errors.New(badPrice)
		}
		minPtr, maxPtr = &minValue, &maxValue
	default:
		value, err := parseBynToKopecks(normalized)
		if err != nil {
			return nil, nil, errors.New(badPrice)
		}
		maxPtr = &value
	}
	if minPtr != nil && maxPtr != nil && *minPtr > *maxPtr {
		return nil, nil, errors.New("Минимальная цена больше максимальной.")
	}
	return minPtr, maxPtr, nil
}

func parseBynToKopecks(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	s = strings.ReplaceAll(s, ",", ".")
	if s == "" {
		return 0, errors.New("пустая цена")
	}
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, errors.New("некорректная цена")
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0, errors.New("некорректная цена")
	}
	wholeStr := parts[0]
	fracStr := ""
	if len(parts) == 2 {
		fracStr = parts[1]
		if len(fracStr) == 0 || len(fracStr) > 2 {
			return 0, errors.New("некорректная цена")
		}
	}
	if wholeStr == "" || !allDigits(wholeStr) {
		return 0, errors.New("некорректная цена")
	}
	if fracStr != "" && !allDigits(fracStr) {
		return 0, errors.New("некорректная цена")
	}
	whole, err := strconv.ParseInt(wholeStr, 10, 64)
	if err != nil || whole < 0 || whole > 1_000_000_000 {
		return 0, errors.New("некорректная цена")
	}
	var frac int64
	if fracStr != "" {
		value, err := strconv.ParseInt(fracStr, 10, 64)
		if err != nil {
			return 0, errors.New("некорректная цена")
		}
		if len(fracStr) == 1 {
			value *= 10
		}
		frac = value
	}
	return whole*100 + frac, nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseIntervalInput принимает интервал с единицей: 30м, 1ч, 6ч, 1800с
// (число без единицы трактуется как минуты).
func parseIntervalInput(text string, minSeconds int) (int, error) {
	compact := strings.ToLower(strings.TrimSpace(text))
	compact = strings.NewReplacer(" ", "", "\t", "", "\n", "", "\r", "").Replace(compact)
	rangeErr := fmt.Errorf("Интервал должен быть от %s до %s (например: 30м, 1ч, 6ч).",
		formatIntervalDuration(minSeconds), formatIntervalDuration(maxRuleIntervalSeconds))
	if compact == "" {
		return 0, rangeErr
	}
	i := 0
	for i < len(compact) && compact[i] >= '0' && compact[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, rangeErr
	}
	value, err := strconv.Atoi(compact[:i])
	if err != nil || value <= 0 {
		return 0, rangeErr
	}
	unit := compact[i:]
	switch unit {
	case "", "м", "мин", "минуты", "минута", "минут", "m":
		if value > maxRuleIntervalSeconds/60 {
			return 0, rangeErr
		}
		value *= 60
	case "с", "сек", "секунд", "секунды", "s":
		// Уже в секундах.
	case "ч", "час", "часа", "часов", "h":
		if value > maxRuleIntervalSeconds/3600 {
			return 0, rangeErr
		}
		value *= 3600
	default:
		return 0, rangeErr
	}
	if value < minSeconds || value > maxRuleIntervalSeconds {
		return 0, rangeErr
	}
	return value, nil
}

func parseCategoryInput(text string) (string, error) {
	s := strings.TrimSpace(text)
	if isSkipText(s) || strings.EqualFold(s, "убрать") || strings.EqualFold(s, "очистить") {
		return "", nil
	}
	if !allDigits(s) || s[0] == '0' {
		return "", errors.New("Некорректный ID категории. Введите числовой ID или /cat &lt;текст&gt;.")
	}
	if len(s) > 32 {
		return "", errors.New("Некорректный ID категории: слишком длинный.")
	}
	return s, nil
}

func parseConditionInput(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "любое", "any", "все", "всё":
		return "", nil
	case "б/у", "бу", "used", "подержанное", "подержанный":
		return "used", nil
	case "новое", "новый", "new":
		return "new", nil
	default:
		return "", errors.New("Некорректное состояние. Напишите: любое, б/у или новое.")
	}
}

func parseSellerInput(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "любой", "любое", "any":
		return "", nil
	case "частный", "частное", "private":
		return "private", nil
	case "компания", "компании", "company":
		return "company", nil
	default:
		return "", errors.New("Некорректный продавец. Напишите: любой, частный или компания.")
	}
}

func parseBoolValue(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on", "yes", "да", "вкл", "включить":
		return true, nil
	case "0", "false", "off", "no", "нет", "выкл", "выключить":
		return false, nil
	default:
		return false, errors.New("Некорректное значение переключателя.")
	}
}

func skipKeyboard() tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("Пропустить", cbDlgSkip),
		tgbotapi.NewInlineKeyboardButtonData("Отмена", cbDlgCancel),
	))
}

func geoKeyboard() *tgbotapi.InlineKeyboardMarkup {
	rows := make([][]tgbotapi.InlineKeyboardButton, 0, len(kufar.Regions)+2)
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("Беларусь (вся страна)", cbDlgGeo+"all"),
	))
	for _, region := range kufar.Regions {
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(region.Name, cbDlgGeo+strconv.Itoa(region.ID)),
		))
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("Отмена", cbDlgCancel),
	))
	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	return &markup
}

func areaKeyboard(regionID int) *tgbotapi.InlineKeyboardMarkup {
	rows := make([][]tgbotapi.InlineKeyboardButton, 0, len(kufar.AreasByRegion[regionID])+2)
	regionName := ""
	if region, ok := kufar.RegionByID(regionID); ok {
		regionName = region.Name
	}
	wholeLabel := "Вся область"
	if regionName != "" {
		wholeLabel = "Вся область: " + regionName
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData(wholeLabel, cbDlgArea+"all"),
	))
	for _, area := range kufar.AreasByRegion[regionID] {
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(area.Name, cbDlgArea+strconv.Itoa(area.ID)),
		))
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("Отмена", cbDlgCancel),
	))
	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	return &markup
}

func intervalKeyboard(lim config.Limits) *tgbotapi.InlineKeyboardMarkup {
	presets := []int{1800, 3600, 7200, 21600}
	rows := make([][]tgbotapi.InlineKeyboardButton, 0, len(presets)+1)
	var current []tgbotapi.InlineKeyboardButton
	for _, sec := range presets {
		if sec < lim.MinIntervalSeconds || sec > maxRuleIntervalSeconds {
			continue
		}
		label := formatIntervalDuration(sec)
		btn := tgbotapi.NewInlineKeyboardButtonData(label, cbDlgInt+strconv.Itoa(sec))
		current = append(current, btn)
		if len(current) == 2 {
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(current...))
			current = nil
		}
	}
	if len(current) > 0 {
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(current...))
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("Отмена", cbDlgCancel),
	))
	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	return &markup
}

func conditionKeyboard(ruleID int64) tgbotapi.InlineKeyboardMarkup {
	id := strconv.FormatInt(ruleID, 10)
	return tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("Любое", cbEditPrefix+"cond:"+id+":any"),
		tgbotapi.NewInlineKeyboardButtonData("Б/у", cbEditPrefix+"cond:"+id+":used"),
		tgbotapi.NewInlineKeyboardButtonData("Новое", cbEditPrefix+"cond:"+id+":new"),
	))
}

func sellerKeyboard(ruleID int64) tgbotapi.InlineKeyboardMarkup {
	id := strconv.FormatInt(ruleID, 10)
	return tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("Любой", cbEditPrefix+"seller:"+id+":any"),
		tgbotapi.NewInlineKeyboardButtonData("Частный", cbEditPrefix+"seller:"+id+":private"),
		tgbotapi.NewInlineKeyboardButtonData("Компания", cbEditPrefix+"seller:"+id+":company"),
	))
}

func (b *Bot) sendIncludePrompt(chatID int64) error {
	markup := skipKeyboard()
	return b.sendText(chatID,
		"<b>Шаг 2/6 — Модели или слова (любое из).</b>\n\n"+
			"Уточнение к шагу 1: через запятую перечислите слова/модели, хотя бы одно из которых должно встретиться в объявлении.\n"+
			"Пример: <code>1010, 1011, 1012, 1810</code>\n\n"+
			"Бот возьмёт объявления по фразе из шага 1 и оставит только те, где есть одно из этих слов. Если уточнение не нужно — «Пропустить».",
		&markup)
}

func (b *Bot) sendExcludePrompt(chatID int64) error {
	markup := skipKeyboard()
	return b.sendText(chatID,
		"<b>Шаг 3/6 — Что исключить?</b>\n\n"+
			"Через запятую перечислите слова, при встрече с которыми объявление не подходит.\n"+
			"Пример: <code>коробка, запчасти, не работает</code>\n\n"+
			"Если исключать нечего — нажмите «Пропустить».",
		&markup)
}

func (b *Bot) sendPricePrompt(chatID int64) error {
	markup := skipKeyboard()
	return b.sendText(chatID,
		"<b>Шаг 4/6 — Цена в BYN.</b>\n\n"+
			"Введите цену: <code>до 300</code>, <code>от 100 до 300</code> или <code>100-300</code>.\n"+
			"Если цена не важна — нажмите «Пропустить».",
		&markup)
}

func (b *Bot) sendGeoPrompt(chatID int64) error {
	return b.sendText(chatID,
		"<b>Шаг 5/6 — География.</b>\n\n"+
			"Выберите кнопкой: вся Беларусь, область, а затем вся область или конкретный город/район.",
		geoKeyboard())
}

func (b *Bot) sendAreaPrompt(chatID int64, regionID int) error {
	regionName := "область"
	if region, ok := kufar.RegionByID(regionID); ok {
		regionName = region.Name
	}
	return b.sendText(chatID,
		fmt.Sprintf("Выберите город или район («Вся область» — весь регион %s):", regionName),
		areaKeyboard(regionID))
}

func (b *Bot) sendIntervalPrompt(chatID int64) error {
	lim := b.limits()
	minLabel := formatIntervalDuration(lim.MinIntervalSeconds)
	maxLabel := formatIntervalDuration(maxRuleIntervalSeconds)
	return b.sendText(chatID,
		fmt.Sprintf("<b>Шаг 6/6 — Интервал фоновой проверки.</b>\n\n"+
			"Минимум %s, максимум %s; по умолчанию %s. Выберите кнопкой или введите свой: <code>30м</code>, <code>1ч</code>, <code>2ч</code>, <code>6ч</code>.\n"+
			"Чем реже проверка, тем меньше нагрузки на Kufar; для отслеживания новых объявлений обычно достаточно 1–6 часов.",
			minLabel, maxLabel, formatIntervalDuration(lim.DefaultIntervalSeconds)),
		intervalKeyboard(lim))
}

func (b *Bot) sendConfirmCard(chatID int64, draft model.Rule) error {
	text := formatAddConfirmation(draft)
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("Сохранить", cbDlgConfirm),
			tgbotapi.NewInlineKeyboardButtonData("Отмена", cbDlgCancel),
		),
	)
	return b.sendText(chatID, text, &markup)
}

func formatAddConfirmation(r model.Rule) string {
	var sb strings.Builder
	sb.WriteString("<b>Проверьте новое правило</b>")
	if queries := trimmedList(r.Queries); len(queries) > 0 {
		sb.WriteString("\nЗапрос: ")
		sb.WriteString(html.EscapeString(strings.Join(queries, ", ")))
	}
	if values := trimmedList(r.IncludeAny); len(values) > 0 {
		sb.WriteString("\nЛюбое из: ")
		sb.WriteString(html.EscapeString(strings.Join(values, ", ")))
	}
	if values := trimmedList(r.ExcludeAny); len(values) > 0 {
		sb.WriteString("\nИсключить: ")
		sb.WriteString(html.EscapeString(strings.Join(values, ", ")))
	}
	if r.PriceMinKopecks != nil || r.PriceMaxKopecks != nil {
		sb.WriteString("\nЦена: ")
		switch {
		case r.PriceMinKopecks != nil && r.PriceMaxKopecks != nil:
			fmt.Fprintf(&sb, "от %s до %s", formatPrice(*r.PriceMinKopecks), formatPrice(*r.PriceMaxKopecks))
		case r.PriceMinKopecks != nil:
			fmt.Fprintf(&sb, "от %s", formatPrice(*r.PriceMinKopecks))
		default:
			fmt.Fprintf(&sb, "до %s", formatPrice(*r.PriceMaxKopecks))
		}
	}
	sb.WriteString("\nГеография: ")
	sb.WriteString(html.EscapeString(formatRuleGeography(r)))
	fmt.Fprintf(&sb, "\nИнтервал: %s", formatIntervalDuration(r.IntervalSeconds))
	sb.WriteString("\n\nСохранить правило?")
	return sb.String()
}
