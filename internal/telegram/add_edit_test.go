package telegram

import (
	"context"
	"path/filepath"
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

// fakePublisher запоминает публикации discovery для проверки правки правил.
type fakePublisher struct {
	mu          sync.Mutex
	discoveries []model.Rule
}

func (p *fakePublisher) PublishDiscovery(r model.Rule) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.discoveries = append(p.discoveries, r)
}

func (p *fakePublisher) PublishRuleState(model.Rule, model.RuleState) {}
func (p *fakePublisher) PublishNewAd(model.Rule, kufar.Ad)            {}
func (p *fakePublisher) RemoveRule(model.Rule)                        {}

func (p *fakePublisher) discoveryCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.discoveries)
}

func (p *fakePublisher) lastDiscovery() (model.Rule, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.discoveries) == 0 {
		return model.Rule{}, false
	}
	return p.discoveries[len(p.discoveries)-1], true
}

type dialogTestEnv struct {
	bot      *Bot
	store    *store.Store
	svc      *rules.Service
	tg       *fakeTelegram
	clock    *time.Time
	searcher *fakeSearcher
	pub      *fakePublisher
}

func newDialogTestEnv(t *testing.T, searcher *fakeSearcher) *dialogTestEnv {
	t.Helper()
	if searcher == nil {
		searcher = &fakeSearcher{}
	}
	clock := time.Unix(1700000000, 0)
	pub := &fakePublisher{}
	cfg := config.Config{
		AdminIDs:   map[int64]bool{1: true},
		AccessMode: "open",
		Limits:     testLimits(),
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := rules.NewService(st, searcher, testLimits(), pub, rules.WithServiceClock(func() time.Time { return clock }))
	tg := &fakeTelegram{}
	bot := NewBot(cfg, st, svc, tg, WithBotClock(func() time.Time { return clock }))
	return &dialogTestEnv{
		bot:      bot,
		store:    st,
		svc:      svc,
		tg:       tg,
		clock:    &clock,
		searcher: searcher,
		pub:      pub,
	}
}

func (e *dialogTestEnv) advance() {
	*e.clock = e.clock.Add(2 * time.Second)
}

func (e *dialogTestEnv) handle(t *testing.T, u tgbotapi.Update) {
	t.Helper()
	if err := e.bot.HandleUpdate(context.Background(), u); err != nil {
		t.Fatalf("HandleUpdate: %v", err)
	}
}

func (e *dialogTestEnv) send(t *testing.T, userID int64, text string) {
	t.Helper()
	e.advance()
	e.handle(t, privateMessageUpdate(userID, "user", text))
}

func (e *dialogTestEnv) callback(t *testing.T, userID int64, data string, messageID int) {
	t.Helper()
	e.advance()
	e.handle(t, callbackUpdate(userID, data, messageID))
}

func (e *dialogTestEnv) allSentText() string {
	var sb strings.Builder
	for _, m := range e.tg.sentMessages() {
		sb.WriteString(m.text)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func (e *dialogTestEnv) rulesOf(t *testing.T, ownerID int64) []model.Rule {
	t.Helper()
	list, err := e.svc.ListRules(context.Background(), ownerID)
	if err != nil {
		t.Fatalf("ListRules(%d): %v", ownerID, err)
	}
	return list
}

func TestAddDialogCreatesKeeneticRule(t *testing.T) {
	env := newDialogTestEnv(t, nil)
	userID := int64(10)
	mustUser(t, env.store, userID, "alice", *env.clock)

	env.send(t, userID, "/add")
	env.send(t, userID, "Keenetic")
	env.send(t, userID, "1010, 1011, 1012, 1810")
	env.send(t, userID, "коробка")
	env.send(t, userID, "до 300")
	env.callback(t, userID, "dlg:geo:all", 200)
	env.callback(t, userID, "dlg:int:120", 201)
	if msg := env.tg.lastSent().text; !strings.Contains(msg, "Интервал") && !strings.Contains(strings.ToLower(msg), "120") {
		t.Fatalf("подтверждение не показывает интервал: %q", msg)
	}
	env.callback(t, userID, "dlg:confirm", 202)

	list := env.rulesOf(t, userID)
	if len(list) != 1 {
		t.Fatalf("создано правил %d, ожидалось 1", len(list))
	}
	rule := list[0]
	if rule.OwnerID != userID {
		t.Fatalf("OwnerID=%d, ожидалось %d", rule.OwnerID, userID)
	}
	if len(rule.Queries) != 1 || rule.Queries[0] != "Keenetic" {
		t.Fatalf("Queries=%v, ожидалось [Keenetic]", rule.Queries)
	}
	wantInclude := []string{"1010", "1011", "1012", "1810"}
	if len(rule.IncludeAny) != len(wantInclude) {
		t.Fatalf("IncludeAny=%v, ожидалось %v", rule.IncludeAny, wantInclude)
	}
	for i, want := range wantInclude {
		if rule.IncludeAny[i] != want {
			t.Fatalf("IncludeAny=%v, ожидалось %v", rule.IncludeAny, wantInclude)
		}
	}
	if len(rule.ExcludeAny) != 1 || rule.ExcludeAny[0] != "коробка" {
		t.Fatalf("ExcludeAny=%v, ожидалось [коробка]", rule.ExcludeAny)
	}
	if rule.PriceMaxKopecks == nil || *rule.PriceMaxKopecks != 30000 {
		t.Fatalf("PriceMaxKopecks=%v, ожидалось 30000", rule.PriceMaxKopecks)
	}
	if rule.PriceMinKopecks != nil {
		t.Fatalf("PriceMinKopecks=%v, ожидалось nil", *rule.PriceMinKopecks)
	}
	if rule.Region != nil || len(rule.Areas) != 0 {
		t.Fatalf("география Region=%v Areas=%v, ожидалась вся Беларусь", rule.Region, rule.Areas)
	}
	if rule.IntervalSeconds != 120 {
		t.Fatalf("IntervalSeconds=%d, ожидалось 120", rule.IntervalSeconds)
	}
	if !rule.Enabled {
		t.Fatal("созданное правило должно быть активно")
	}
	if !rule.BaselineAt.Equal(*env.clock) {
		t.Fatalf("BaselineAt=%v, ожидалось %v", rule.BaselineAt, *env.clock)
	}
	if name := strings.TrimSpace(rule.Name); name == "" || len([]rune(name)) > testLimits().MaxNameLength {
		t.Fatalf("некорректное имя правила %q", rule.Name)
	}
	if msg := env.tg.lastSent().text; !strings.Contains(msg, rule.Name) {
		t.Fatalf("после сохранения не показана карточка правила: %q", msg)
	}
}

func TestAddDialogEnforcesQuotaAndValidation(t *testing.T) {
	t.Run("quota", func(t *testing.T) {
		env := newDialogTestEnv(t, nil)
		userID := int64(10)
		mustUser(t, env.store, userID, "alice", *env.clock)
		for i := 0; i < 3; i++ {
			if _, err := env.svc.CreateRule(context.Background(), userID, model.Rule{
				Name:            "r",
				Queries:         []string{"q"},
				IntervalSeconds: 120,
				Enabled:         true,
			}); err != nil {
				t.Fatalf("CreateRule %d: %v", i, err)
			}
		}
		env.advance()
		env.send(t, userID, "/add")
		env.send(t, userID, "Keenetic")
		env.callback(t, userID, "dlg:skip", 300)
		env.callback(t, userID, "dlg:skip", 301)
		env.callback(t, userID, "dlg:skip", 302)
		env.callback(t, userID, "dlg:geo:all", 303)
		env.callback(t, userID, "dlg:int:120", 304)
		env.callback(t, userID, "dlg:confirm", 305)
		if msg := strings.ToLower(env.tg.lastSent().text); !strings.Contains(msg, "лимит") {
			t.Fatalf("4-е правило: ответ %q, ожидалось сообщение о лимите", msg)
		}
		if got := len(env.rulesOf(t, userID)); got != 3 {
			t.Fatalf("после превышения квоты правил %d, ожидалось 3", got)
		}
	})

	t.Run("validation", func(t *testing.T) {
		env := newDialogTestEnv(t, nil)
		userID := int64(20)
		mustUser(t, env.store, userID, "bob", *env.clock)

		env.send(t, userID, "/add")
		env.send(t, userID, "   ")
		if msg := strings.ToLower(env.tg.lastSent().text); !strings.Contains(msg, "фраз") {
			t.Fatalf("пустой запрос: ответ %q", msg)
		}
		env.send(t, userID, "Keenetic")
		env.callback(t, userID, "dlg:skip", 310)
		env.callback(t, userID, "dlg:skip", 311)
		env.send(t, userID, "abc")
		if msg := strings.ToLower(env.tg.lastSent().text); !strings.Contains(msg, "цен") {
			t.Fatalf("цена abc: ответ %q", msg)
		}
		env.send(t, userID, "до 300")
		env.callback(t, userID, "dlg:geo:all", 312)
		env.send(t, userID, "10")
		if msg := strings.ToLower(env.tg.lastSent().text); !strings.Contains(msg, "интервал") {
			t.Fatalf("интервал 10: ответ %q", msg)
		}
		if got := len(env.rulesOf(t, userID)); got != 0 {
			t.Fatalf("при ошибках валидации создано правил %d, ожидалось 0", got)
		}
		// Диалог остаётся на шаге интервала: корректное значение доводит правило до подтверждения.
		env.callback(t, userID, "dlg:int:120", 313)
		env.callback(t, userID, "dlg:confirm", 314)
		if got := len(env.rulesOf(t, userID)); got != 1 {
			t.Fatalf("после исправления интервала создано правил %d, ожидалось 1", got)
		}
	})
}

func TestAddURLImportAndRejection(t *testing.T) {
	env := newDialogTestEnv(t, nil)
	userID := int64(30)
	mustUser(t, env.store, userID, "carol", *env.clock)

	env.send(t, userID, "/add https://www.kufar.by/l?query=Keenetic&prc=r:0,30000")
	list := env.rulesOf(t, userID)
	if len(list) != 1 {
		t.Fatalf("после импорта ссылки правил %d, ожидалось 1", len(list))
	}
	rule := list[0]
	if rule.OwnerID != userID || len(rule.Queries) != 1 || rule.Queries[0] != "Keenetic" {
		t.Fatalf("импортированное правило: %+v", rule)
	}
	if rule.PriceMaxKopecks == nil || *rule.PriceMaxKopecks != 30000 {
		t.Fatalf("PriceMaxKopecks=%v, ожидалось 30000", rule.PriceMaxKopecks)
	}
	if rule.IntervalSeconds != testLimits().DefaultIntervalSeconds {
		t.Fatalf("IntervalSeconds=%d, ожидалось %d", rule.IntervalSeconds, testLimits().DefaultIntervalSeconds)
	}
	if env.searcher.callCount() != 0 {
		t.Fatalf("импорт ссылки сделал %d сетевых запросов поиска", env.searcher.callCount())
	}

	env.send(t, userID, "/add https://evil.example/l?query=x")
	if msg := strings.ToLower(env.tg.lastSent().text); !strings.Contains(msg, "не удалось") && !strings.Contains(msg, "kufar") && !strings.Contains(msg, "ссылк") {
		t.Fatalf("злая ссылка: ответ %q", msg)
	}
	if got := len(env.rulesOf(t, userID)); got != 1 {
		t.Fatalf("злая ссылка создала правило: всего %d", got)
	}
	if env.searcher.callCount() != 0 {
		t.Fatalf("импорт злой ссылки сделал сетевой запрос")
	}

	env.send(t, userID, "/add https://www.kufar.by/l?query=x&unknown_filter=1")
	if msg := env.tg.lastSent().text; !strings.Contains(msg, "unknown_filter") {
		t.Fatalf("неподдерживаемый параметр не назван в ответе: %q", msg)
	}
	if got := len(env.rulesOf(t, userID)); got != 1 {
		t.Fatalf("ссылка с неподдерживаемым фильтром создала правило: всего %d", got)
	}

	env.send(t, userID, "/add http://www.kufar.by/l?query=x")
	if got := len(env.rulesOf(t, userID)); got != 1 {
		t.Fatalf("http-ссылка создала правило: всего %d", got)
	}
}

func TestEditForeignRuleDeniedAndCriteriaReset(t *testing.T) {
	env := newDialogTestEnv(t, nil)
	ownerA := int64(10)
	ownerB := int64(20)
	mustUser(t, env.store, ownerA, "alice", *env.clock)
	mustUser(t, env.store, ownerB, "bob", *env.clock)

	created, err := env.svc.CreateRule(context.Background(), ownerA, model.Rule{
		Name:            "A-rule",
		Queries:         []string{"Keenetic"},
		PriceMaxKopecks: intPtr(30000),
		IntervalSeconds: 120,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateRule A: %v", err)
	}
	ruleB, err := env.svc.CreateRule(context.Background(), ownerB, model.Rule{
		Name:            "B-secret-rule",
		Queries:         []string{"Xiaomi"},
		IntervalSeconds: 120,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateRule B: %v", err)
	}
	if err := env.store.MarkSeen(created.ID, []model.SeenAd{{AdID: 555, ListedAt: *env.clock}}, *env.clock); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}
	oldBaseline := created.BaselineAt
	beforeDiscoveries := env.pub.discoveryCount()

	// B не может редактировать чужое правило ни командой, ни callback.
	env.send(t, ownerB, "/edit "+int64Text(created.ID))
	env.callback(t, ownerB, cbRuleEdit+int64Text(created.ID), 400)
	env.callback(t, ownerB, "edit:price:"+int64Text(created.ID), 401)
	if msg := strings.ToLower(env.tg.lastSent().text); strings.Contains(msg, "A-rule") || strings.Contains(msg, "B-secret-rule") {
		t.Fatalf("B получил данные правила: %q", msg)
	}
	answers := env.tg.answered()
	if len(answers) == 0 || !strings.Contains(strings.ToLower(answers[len(answers)-1].text), "не найдено") {
		t.Fatalf("B edit: ответы %+v, ожидалось «не найдено»", answers)
	}
	// B не открыл диалог: его текст не меняет правило A.
	env.send(t, ownerB, "до 100")
	afterB, ok, err := env.store.GetRule(created.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule A после попыток B: ok=%v err=%v", ok, err)
	}
	if afterB.PriceMaxKopecks == nil || *afterB.PriceMaxKopecks != 30000 {
		t.Fatalf("B изменил цену A: %v", afterB.PriceMaxKopecks)
	}
	if !afterB.BaselineAt.Equal(oldBaseline) {
		t.Fatalf("B изменил baseline A: %v != %v", afterB.BaselineAt, oldBaseline)
	}
	if env.pub.discoveryCount() != beforeDiscoveries {
		t.Fatal("B вызвал публикацию discovery для чужого правила")
	}
	seen, err := env.store.SeenIDs(created.ID)
	if err != nil || !seen[555] {
		t.Fatalf("B затронул seen A: %v err=%v", seen, err)
	}

	// A меняет цену через редактирование: baseline сброшен, seen очищен, discovery опубликован.
	env.callback(t, ownerA, "edit:price:"+int64Text(created.ID), 410)
	env.send(t, ownerA, "до 200")
	updated, ok, err := env.store.GetRule(created.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule A после правки: ok=%v err=%v", ok, err)
	}
	if updated.PriceMaxKopecks == nil || *updated.PriceMaxKopecks != 20000 {
		t.Fatalf("PriceMaxKopecks после правки=%v, ожидалось 20000", updated.PriceMaxKopecks)
	}
	if updated.BaselineAt.Equal(oldBaseline) || !updated.BaselineAt.Equal(*env.clock) {
		t.Fatalf("BaselineAt после правки=%v, ожидалось %v (старый %v)", updated.BaselineAt, *env.clock, oldBaseline)
	}
	seen, err = env.store.SeenIDs(created.ID)
	if err != nil {
		t.Fatalf("SeenIDs: %v", err)
	}
	if len(seen) != 0 {
		t.Fatalf("seen после правки не очищен: %v", seen)
	}
	if env.pub.discoveryCount() <= beforeDiscoveries {
		t.Fatal("правка правила не вызвала PublishDiscovery")
	}
	last, ok := env.pub.lastDiscovery()
	if !ok || last.ID != created.ID || last.OwnerID != ownerA {
		t.Fatalf("последняя discovery-публикация=%+v ok=%v", last, ok)
	}
	if updated.Name != "A-rule" || !updated.Enabled {
		t.Fatalf("правка задела имя/статус: %+v", updated)
	}
	if ruleBAfter, ok, err := env.store.GetRule(ruleB.ID); err != nil || !ok || ruleBAfter.Name != "B-secret-rule" {
		t.Fatalf("правило B затронуто правкой A: %+v ok=%v err=%v", ruleBAfter, ok, err)
	}
}

func TestEditAdvancedFieldsAndMenu(t *testing.T) {
	env := newDialogTestEnv(t, &fakeSearcher{categories: []kufar.Category{
		{ID: "16070", Name: "Ноутбуки", ParentName: "Электроника"},
	}})
	owner := int64(10)
	mustUser(t, env.store, owner, "alice", *env.clock)
	rule, err := env.svc.CreateRule(context.Background(), owner, model.Rule{
		Name:            "A-rule",
		Queries:         []string{"Keenetic"},
		IntervalSeconds: 120,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	env.send(t, owner, "/edit "+int64Text(rule.ID))
	if menu := env.tg.lastSent().text; !strings.Contains(menu, "A-rule") || !strings.Contains(menu, "изменить") {
		t.Fatalf("меню редактирования: %q", menu)
	}

	// Категория через /cat и последующий ввод ID.
	env.callback(t, owner, "edit:cat:"+int64Text(rule.ID), 500)
	env.send(t, owner, "/cat ноут")
	if msg := env.tg.lastSent().text; !strings.Contains(msg, "16070") {
		t.Fatalf("/cat в диалоге не показал ID: %q", msg)
	}
	env.send(t, owner, "16070")

	env.callback(t, owner, "edit:cond:"+int64Text(rule.ID)+":used", 501)
	env.callback(t, owner, "edit:seller:"+int64Text(rule.ID)+":private", 502)
	env.callback(t, owner, "edit:photo:"+int64Text(rule.ID), 503)
	env.callback(t, owner, "edit:delivery:"+int64Text(rule.ID), 504)
	env.callback(t, owner, "edit:exchange:"+int64Text(rule.ID), 505)

	updated, ok, err := env.store.GetRule(rule.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	if updated.Category != "16070" || updated.Condition != "used" || updated.Seller != "private" ||
		!updated.PhotoOnly || !updated.KufarDelivery || !updated.Exchange {
		t.Fatalf("дополнительные поля не сохранены: %+v", updated)
	}

	// Некорректные значения не ослабляют валидацию.
	env.callback(t, owner, "edit:cond:"+int64Text(rule.ID)+":broken", 506)
	env.callback(t, owner, "edit:seller:"+int64Text(rule.ID), 507)
	env.send(t, owner, "неизвестный продавец")
	afterInvalid, _, err := env.store.GetRule(rule.ID)
	if err != nil {
		t.Fatalf("GetRule после invalid: %v", err)
	}
	if afterInvalid.Condition != "used" || afterInvalid.Seller != "private" {
		t.Fatalf("некорректная правка изменила правило: %+v", afterInvalid)
	}
}

func TestCatAndHelpCancel(t *testing.T) {
	env := newDialogTestEnv(t, &fakeSearcher{categories: []kufar.Category{
		{ID: "16070", Name: "Ноутбуки", ParentName: "Электроника"},
		{ID: "2000", Name: "Телефоны", ParentName: "Электроника"},
	}})
	ownerA := int64(10)
	ownerB := int64(20)
	mustUser(t, env.store, ownerA, "alice", *env.clock)
	mustUser(t, env.store, ownerB, "bob", *env.clock)

	env.send(t, ownerA, "/cat")
	if msg := env.tg.lastSent().text; !strings.Contains(msg, "16070") || !strings.Contains(msg, "Ноутбуки") {
		t.Fatalf("/cat без запроса не показал категории: %q", msg)
	}
	env.send(t, ownerA, "/cat ноут")
	msg := env.tg.lastSent().text
	if !strings.Contains(msg, "16070") || strings.Contains(msg, "2000") {
		t.Fatalf("/cat ноут: %q", msg)
	}
	env.send(t, ownerA, "/help")
	help := env.tg.lastSent().text
	for _, want := range []string{"/add", "/cat", "/cancel", "/help", "&lt;id&gt;", "&lt;текст&gt;", "&lt;ссылка Kufar&gt;"} {
		if !strings.Contains(help, want) {
			t.Fatalf("/help не содержит %q: %q", want, help)
		}
	}
	for _, raw := range []string{"<id>", "<текст>", "<ссылка Kufar>"} {
		if strings.Contains(help, raw) {
			t.Fatalf("/help содержит неэкранированный HTML %q: %q", raw, help)
		}
	}

	// /cancel B не сбрасывает диалог A.
	env.send(t, ownerA, "/add")
	env.send(t, ownerB, "/cancel")
	before := len(env.tg.sentMessages())
	env.send(t, ownerA, "Keenetic")
	if len(env.tg.sentMessages()) <= before {
		t.Fatal("диалог A перестал работать после /cancel пользователя B")
	}
	if got := env.tg.lastSent().text; !strings.Contains(strings.ToLower(got), "любое") && !strings.Contains(strings.ToLower(got), "модел") {
		t.Fatalf("A не перешёл к шагу «любое из»: %q", got)
	}
	// /cancel A сбрасывает только его диалог, последующий текст не продолжает сценарий.
	env.send(t, ownerA, "/cancel")
	if msg := strings.ToLower(env.tg.lastSent().text); !strings.Contains(msg, "отмен") {
		t.Fatalf("/cancel A: %q", msg)
	}
	before = len(env.tg.sentMessages())
	env.send(t, ownerA, "1010")
	if len(env.tg.sentMessages()) != before {
		t.Fatalf("после /cancel текст продолжил диалог: %q", env.tg.lastSent().text)
	}
	if got := len(env.rulesOf(t, ownerA)); got != 0 {
		t.Fatalf("после отмены создано правил %d", got)
	}
}

func intPtr(v int64) *int64 {
	return &v
}

func (p *fakePublisher) PublishEnabled(rule model.Rule) {}
