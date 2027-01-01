package telegram

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"kufar-bot/internal/rules"
	"kufar-bot/internal/store"
)

type fakeSearcher struct {
	mu         sync.Mutex
	calls      int
	ads        []kufar.Ad
	categories []kufar.Category
	err        error
}

func (f *fakeSearcher) Search(_ context.Context, _ kufar.SearchRequest) (kufar.SearchResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return kufar.SearchResponse{}, f.err
	}
	return kufar.SearchResponse{Ads: append([]kufar.Ad(nil), f.ads...)}, nil
}

func (f *fakeSearcher) Categories(_ context.Context) ([]kufar.Category, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]kufar.Category(nil), f.categories...), nil
}

func (f *fakeSearcher) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type ruleTestEnv struct {
	*testEnv
	clock    *time.Time
	searcher *fakeSearcher
}

func newRuleTestEnv(t *testing.T, searcher *fakeSearcher) *ruleTestEnv {
	t.Helper()
	if searcher == nil {
		searcher = &fakeSearcher{}
	}
	clock := time.Unix(1700000000, 0)
	cfg := config.Config{
		AdminIDs:   map[int64]bool{1: true},
		AccessMode: "open",
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := rules.NewService(st, searcher, testLimits(), nil)
	tg := &fakeTelegram{}
	bot := NewBot(cfg, st, svc, tg, WithBotClock(func() time.Time { return clock }))
	return &ruleTestEnv{
		testEnv:  &testEnv{bot: bot, store: st, svc: svc, tg: tg},
		clock:    &clock,
		searcher: searcher,
	}
}

func (e *ruleTestEnv) advance() {
	*e.clock = e.clock.Add(2 * time.Second)
}

func (e *ruleTestEnv) handle(t *testing.T, u tgbotapi.Update) {
	t.Helper()
	if err := e.bot.HandleUpdate(context.Background(), u); err != nil {
		t.Fatalf("HandleUpdate: %v", err)
	}
}

func (e *ruleTestEnv) send(t *testing.T, userID int64, username, text string) {
	t.Helper()
	e.advance()
	e.handle(t, privateMessageUpdate(userID, username, text))
}

func (e *ruleTestEnv) callback(t *testing.T, userID int64, data string, messageID int) {
	t.Helper()
	e.advance()
	e.handle(t, callbackUpdate(userID, data, messageID))
}

func (e *ruleTestEnv) allSentText() string {
	var sb strings.Builder
	for _, m := range e.tg.sentMessages() {
		sb.WriteString(m.text)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func mustCreateRule(t *testing.T, env *ruleTestEnv, ownerID int64, r model.Rule) model.Rule {
	t.Helper()
	if r.IntervalSeconds == 0 {
		r.IntervalSeconds = 120
	}
	created, err := env.svc.CreateRule(context.Background(), ownerID, r)
	if err != nil {
		t.Fatalf("CreateRule(%q): %v", r.Name, err)
	}
	return created
}

func TestListShowsOnlyOwnRules(t *testing.T) {
	env := newRuleTestEnv(t, nil)
	mustUser(t, env.store, 10, "alice", *env.clock)
	mustUser(t, env.store, 20, "bob", *env.clock)

	ruleA := mustCreateRule(t, env, 10, model.Rule{Name: "Правило Алисы", Queries: []string{"Keenetic"}, Enabled: true})
	ruleB := mustCreateRule(t, env, 20, model.Rule{Name: "Секрет Боба", Queries: []string{"Xiaomi"}, Enabled: true})

	env.send(t, 10, "alice", "/list")
	text := env.allSentText()
	if !strings.Contains(text, ruleA.Name) {
		t.Fatalf("/list A не содержит своё правило: %q", text)
	}
	if strings.Contains(text, ruleB.Name) {
		t.Fatalf("/list A раскрывает чужое правило: %q", text)
	}

	// На карточке есть inline-кнопки только для собственного правила.
	var callbacks []string
	for _, m := range env.tg.sentMessages() {
		if m.markup == nil {
			continue
		}
		for _, row := range m.markup.InlineKeyboard {
			for _, btn := range row {
				if btn.CallbackData != nil {
					callbacks = append(callbacks, *btn.CallbackData)
				}
			}
		}
	}
	joined := strings.Join(callbacks, ",")
	for _, want := range []string{
		cbRuleShow + "1",
		cbRulePause + "1",
		cbRuleEdit + "1",
		cbRuleDelete + "1",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("/list A: нет кнопки %q в %q", want, joined)
		}
	}
	if strings.Contains(joined, cbRuleShow+strconv.FormatInt(ruleB.ID, 10)) ||
		strings.Contains(joined, cbRulePause+strconv.FormatInt(ruleB.ID, 10)) {
		t.Fatalf("/list A: кнопки содержат чужой ID: %q", joined)
	}
}

func TestShowOwnAndForeignRule(t *testing.T) {
	searcher := &fakeSearcher{
		ads: []kufar.Ad{{
			ID:           101,
			Subject:      "Keenetic Giga 1010",
			PriceKopecks: 25000,
			URL:          "https://www.kufar.by/item/101",
			City:         "Гомель",
		}},
	}
	env := newRuleTestEnv(t, searcher)
	mustUser(t, env.store, 10, "alice", *env.clock)
	mustUser(t, env.store, 20, "bob", *env.clock)

	ruleA := mustCreateRule(t, env, 10, model.Rule{Name: "A", Queries: []string{"Keenetic"}, Enabled: true})
	ruleB := mustCreateRule(t, env, 20, model.Rule{Name: "B", Queries: []string{"Xiaomi"}, Enabled: true})

	env.send(t, 10, "alice", "/show 1")
	if got := searcher.callCount(); got != 1 {
		t.Fatalf("Show для своего правила вызвал поиск %d раз, ожидалось 1", got)
	}
	text := env.tg.lastSent().text
	if !strings.Contains(text, "Keenetic Giga 1010") || !strings.Contains(text, "250 BYN") {
		t.Fatalf("/show A не показал лот: %q", text)
	}

	// Своё правило с чужим ID: ответ «не найдено», Show не вызывается.
	before := searcher.callCount()
	env.send(t, 10, "alice", "/show "+int64Text(ruleB.ID))
	if msg := env.tg.lastSent().text; !strings.Contains(strings.ToLower(msg), "не найдено") {
		t.Fatalf("/show чужого ID: %q", msg)
	}
	if searcher.callCount() != before {
		t.Fatalf("Show вызван для чужого правила")
	}

	// Чужой пользователь не может посмотреть правило A.
	env.send(t, 20, "bob", "/show "+int64Text(ruleA.ID))
	if msg := env.tg.lastSent().text; !strings.Contains(strings.ToLower(msg), "не найдено") {
		t.Fatalf("B /show A: %q", msg)
	}
	if searcher.callCount() != before {
		t.Fatalf("Show вызван для чужого правила пользователем B")
	}

	// Некорректный ID не обращается к поиску.
	env.send(t, 10, "alice", "/show abc")
	if searcher.callCount() != before {
		t.Fatalf("Show вызван при некорректном ID")
	}
}

func TestCallbacksOwnershipAndDeleteConfirm(t *testing.T) {
	env := newRuleTestEnv(t, nil)
	mustUser(t, env.store, 10, "alice", *env.clock)
	mustUser(t, env.store, 20, "bob", *env.clock)

	ruleA := mustCreateRule(t, env, 10, model.Rule{Name: "A-rule", Queries: []string{"q-a"}, Enabled: true})
	ruleB := mustCreateRule(t, env, 20, model.Rule{Name: "B-rule", Queries: []string{"q-b"}, Enabled: true})

	ruleByID := func(id int64) (model.Rule, bool) {
		r, ok, err := env.store.GetRule(id)
		if err != nil {
			t.Fatalf("GetRule(%d): %v", id, err)
		}
		return r, ok
	}

	// B пытается менять/удалять чужое правило A.
	for _, data := range []string{
		cbRulePause + int64Text(ruleA.ID),
		cbRuleResume + int64Text(ruleA.ID),
		cbRuleDelete + int64Text(ruleA.ID),
		cbRuleDeleteYes + int64Text(ruleA.ID),
		cbRuleDeleteNo + int64Text(ruleA.ID),
	} {
		env.callback(t, 20, data, 100)
		answers := env.tg.answered()
		if len(answers) == 0 || !strings.Contains(strings.ToLower(answers[len(answers)-1].text), "не найдено") {
			t.Fatalf("B callback %q: ответ %+v, ожидалось «не найдено»", data, answers)
		}
		r, ok := ruleByID(ruleA.ID)
		if !ok || !r.Enabled {
			t.Fatalf("B callback %q изменил правило A: ok=%v rule=%+v", data, ok, r)
		}
	}
	if text := env.allSentText(); strings.Contains(text, ruleA.Name) {
		t.Fatalf("B увидел имя чужого правила: %q", text)
	}

	// A ставит своё правило на паузу и возвращает.
	env.callback(t, 10, cbRulePause+int64Text(ruleA.ID), 110)
	if r, ok := ruleByID(ruleA.ID); !ok || r.Enabled {
		t.Fatalf("A pause не выключил правило: ok=%v enabled=%v", ok, r.Enabled)
	}
	env.callback(t, 10, cbRuleResume+int64Text(ruleA.ID), 110)
	if r, ok := ruleByID(ruleA.ID); !ok || !r.Enabled {
		t.Fatalf("A resume не включил правило: ok=%v enabled=%v", ok, r.Enabled)
	}

	// A: delete -> подтверждение, правило пока на месте.
	env.callback(t, 10, cbRuleDelete+int64Text(ruleA.ID), 111)
	confirm := env.tg.lastSent()
	if !strings.Contains(confirm.text, ruleA.Name) || confirm.markup == nil {
		t.Fatalf("подтверждение удаления: text=%q markup=%v", confirm.text, confirm.markup)
	}
	confirmCallbacks := ""
	for _, row := range confirm.markup.InlineKeyboard {
		for _, btn := range row {
			if btn.CallbackData != nil {
				confirmCallbacks += *btn.CallbackData + ","
			}
		}
	}
	if !strings.Contains(confirmCallbacks, cbRuleDeleteYes+int64Text(ruleA.ID)) ||
		!strings.Contains(confirmCallbacks, cbRuleDeleteNo+int64Text(ruleA.ID)) {
		t.Fatalf("в подтверждении нет yes/no: %q", confirmCallbacks)
	}
	if _, ok := ruleByID(ruleA.ID); !ok {
		t.Fatal("правило A удалено до подтверждения")
	}

	// no не удаляет.
	env.callback(t, 10, cbRuleDeleteNo+int64Text(ruleA.ID), 111)
	if _, ok := ruleByID(ruleA.ID); !ok {
		t.Fatal("rule:delete:no удалил правило A")
	}

	// yes удаляет только A.
	env.callback(t, 10, cbRuleDeleteYes+int64Text(ruleA.ID), 111)
	if _, ok := ruleByID(ruleA.ID); ok {
		t.Fatal("rule:delete:yes не удалил правило A")
	}
	if r, ok := ruleByID(ruleB.ID); !ok || !r.Enabled {
		t.Fatalf("удаление A задело B: ok=%v rule=%+v", ok, r)
	}

	// Повторный yes безопасен.
	env.callback(t, 10, cbRuleDeleteYes+int64Text(ruleA.ID), 111)
	if _, ok := ruleByID(ruleB.ID); !ok {
		t.Fatal("повторный callback задел B")
	}
}

func TestMalformedRuleCallbackSafe(t *testing.T) {
	env := newRuleTestEnv(t, nil)
	mustUser(t, env.store, 10, "alice", *env.clock)
	ruleA := mustCreateRule(t, env, 10, model.Rule{Name: "A", Queries: []string{"q"}, Enabled: true})

	inputs := []string{
		cbRulePause + "-1",
		cbRulePause + "abc",
		cbRulePause + "999999999",
		cbRuleResume + "0",
		cbRuleShow + "-1",
		cbRuleEdit + "",
		cbRuleDelete + "-1",
		cbRuleDeleteYes + "abc",
		cbRuleDeleteNo + "-1",
		cbRulePause + "999999999999999999999999999999",
		cbRulePause + int64Text(ruleA.ID) + ":extra",
	}
	beforeAnswers := len(env.tg.answered())
	for i, data := range inputs {
		env.callback(t, 10, data, 300+i)
	}
	if got := len(env.tg.answered()) - beforeAnswers; got != len(inputs) {
		t.Fatalf("отвечено на %d некорректных callback, ожидалось %d", got, len(inputs))
	}
	r, ok, err := env.store.GetRule(ruleA.ID)
	if err != nil || !ok {
		t.Fatalf("правило A пропало: ok=%v err=%v", ok, err)
	}
	if !r.Enabled {
		t.Fatal("некорректный callback изменил enabled правила A")
	}

	// Проверка самого разбора callback-данных.
	if id, ok := ParseCallbackRuleID("rule:pause:42", "rule:pause:"); !ok || id != 42 {
		t.Fatalf("ParseCallbackRuleID(valid)=%d,%v", id, ok)
	}
	for _, data := range []string{
		"", "rule:pause:", "rule:pause:-1", "rule:pause:abc", "rule:pause:1:2",
		"rule:pause:999999999999999999999999999999", "xrule:pause:1", "rule:show:0",
	} {
		if _, ok := ParseCallbackRuleID(data, "rule:pause:"); ok {
			t.Fatalf("ParseCallbackRuleID(%q) не должен быть валиден", data)
		}
	}
}

func TestStatusShowsOnlyOwnErrors(t *testing.T) {
	env := newRuleTestEnv(t, nil)
	mustUser(t, env.store, 10, "alice", *env.clock)
	mustUser(t, env.store, 20, "bob", *env.clock)

	ruleA := mustCreateRule(t, env, 10, model.Rule{Name: "A-status", Queries: []string{"qa"}, Enabled: true})
	ruleB := mustCreateRule(t, env, 20, model.Rule{Name: "B-secret-status", Queries: []string{"qb"}, Enabled: true})

	if _, err := env.store.RecordPollFailure(ruleA.ID, *env.clock, "Ошибка A: таймаут"); err != nil {
		t.Fatalf("RecordPollFailure A: %v", err)
	}
	if _, err := env.store.RecordPollFailure(ruleB.ID, *env.clock, "СЕКРЕТ_B_ОШИБКА <script>"); err != nil {
		t.Fatalf("RecordPollFailure B: %v", err)
	}

	env.send(t, 10, "alice", "/status")
	text := env.allSentText()
	if !strings.Contains(text, "Ошибка A: таймаут") {
		t.Fatalf("/status A не показал свою ошибку: %q", text)
	}
	if strings.Contains(text, "СЕКРЕТ_B_ОШИБКА") || strings.Contains(text, ruleB.Name) {
		t.Fatalf("/status A раскрывает данные B: %q", text)
	}

	// Своя ошибка экранируется в HTML.
	env.send(t, 20, "bob", "/status")
	textB := env.allSentText()
	if !strings.Contains(textB, "&lt;script&gt;") || strings.Contains(textB, "<script>") {
		t.Fatalf("/status B не экранировал ошибку: %q", textB)
	}
}

func TestRuleFormattingEscapesHTML(t *testing.T) {
	env := newRuleTestEnv(t, nil)
	mustUser(t, env.store, 10, "alice", *env.clock)
	rule := mustCreateRule(t, env, 10, model.Rule{
		Name:    `<b>Имя & "кавычки"</b>`,
		Queries: []string{"<script>&"},
		Enabled: true,
	})

	env.send(t, 10, "alice", "/list")
	text := env.allSentText()
	if strings.Contains(text, "<b>Имя") || strings.Contains(text, "<script>&") {
		t.Fatalf("/list не экранировал текст правила: %q", text)
	}
	if !strings.Contains(text, "&lt;b&gt;Имя &amp;") {
		t.Fatalf("/list не содержит экранированное имя: %q", text)
	}

	env.callback(t, 10, cbRuleDelete+int64Text(rule.ID), 400)
	if confirm := env.tg.lastSent().text; strings.Contains(confirm, "<b>Имя") || !strings.Contains(confirm, "&lt;b&gt;Имя") {
		t.Fatalf("подтверждение удаления не экранирует имя: %q", confirm)
	}
}

func int64Text(v int64) string {
	return strconv.FormatInt(v, 10)
}
