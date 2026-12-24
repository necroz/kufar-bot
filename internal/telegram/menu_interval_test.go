package telegram

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"kufar-bot/internal/config"
)

func productionTestLimits() config.Limits {
	return config.Limits{
		MaxRulesPerUser:                 3,
		DefaultIntervalSeconds:          3600,
		MinIntervalSeconds:              1800,
		MaxQueriesPerRule:               3,
		MaxKeywordsPerList:              20,
		MaxKeywordLength:                50,
		MaxQueryLength:                  100,
		MaxNameLength:                   64,
		MaxPagesPerQuery:                2,
		MaxNewNotificationsPerRuleCycle: 5,
		KufarMinRequestInterval:         400 * time.Millisecond,
	}
}

func TestStartMenuAndHelpExplainCriteria(t *testing.T) {
	now := time.Unix(1700000000, 0)
	clock := func() time.Time { return now }
	next := func() { now = now.Add(time.Second) }
	cfg := config.Config{AdminIDs: map[int64]bool{1: true}, AccessMode: "open", Limits: productionTestLimits()}
	env := newTestEnv(t, cfg, WithBotClock(clock))

	next()
	env.handle(t, privateMessageUpdate(10, "alice", "/start"))
	start := env.tg.lastSent()
	if !strings.Contains(start.text, "Здравствуйте") || !strings.Contains(start.text, "/help") {
		t.Fatalf("/start текст: %q", start.text)
	}
	if start.markup == nil {
		t.Fatal("/start должен показывать меню")
	}
	var labels []string
	for _, row := range start.markup.InlineKeyboard {
		for _, btn := range row {
			data := ""
			if btn.CallbackData != nil {
				data = *btn.CallbackData
			}
			labels = append(labels, btn.Text+"="+data)
		}
	}
	joined := strings.Join(labels, "|")
	for _, want := range []string{"Добавить поиск", "Мои поиски", "Как пользоваться", "Статус", cbMenuAdd, cbMenuHelp} {
		if !strings.Contains(joined, want) {
			t.Fatalf("в меню нет %q: %s", want, joined)
		}
	}

	next()
	env.handle(t, privateMessageUpdate(10, "alice", "/help"))
	help := env.tg.lastSent()
	if help.markup == nil {
		t.Fatal("/help должен показывать меню")
	}
	for _, want := range []string{
		"/add", "/menu", "&lt;id&gt;", "&lt;текст&gt;", "&lt;ссылка Kufar&gt;",
		"Что искать на Kufar", "Модели или слова", "Уточнение к шагу 1",
		"30 минут", "1 час", "2 часа", "6 часов", "1010, 1011, 1012, 1810",
	} {
		if !strings.Contains(help.text, want) {
			t.Fatalf("/help не содержит %q: %q", want, help.text)
		}
	}
	for _, raw := range []string{"<id>", "<текст>", "<ссылка Kufar>"} {
		if strings.Contains(help.text, raw) {
			t.Fatalf("/help содержит сырой HTML %q", raw)
		}
	}

	// Кнопка «Как пользоваться» присылает ту же инструкцию.
	next()
	env.handle(t, callbackUpdate(10, cbMenuHelp, 201))
	answered := env.tg.answered()
	if len(answered) == 0 || answered[len(answered)-1].callbackID == "" {
		t.Fatal("callback справки не отвечен")
	}
	if got := env.tg.lastSent(); !strings.Contains(got.text, "Модели или слова") {
		t.Fatalf("кнопка справки прислала не справку: %q", got.text)
	}

	// Кнопка «Добавить поиск» запускает шаг 1, затем шаг 2 объясняет связь.
	next()
	env.handle(t, callbackUpdate(10, cbMenuAdd, 202))
	if got := env.tg.lastSent().text; !strings.Contains(got, "Шаг 1/6") || !strings.Contains(got, "Keenetic") {
		t.Fatalf("кнопка добавления не начала диалог: %q", got)
	}
	next()
	env.handle(t, privateMessageUpdate(10, "alice", "Keenetic"))
	if got := env.tg.lastSent().text; !strings.Contains(got, "Шаг 2/6") || !strings.Contains(got, "Уточнение к шагу 1") || !strings.Contains(got, "1010, 1011, 1012, 1810") {
		t.Fatalf("шаг 2 не объясняет связь с шагом 1: %q", got)
	}

	// Кнопки «Мои поиски» и «Статус» работают и не требуют ручного ввода команд.
	next()
	env.handle(t, callbackUpdate(10, cbMenuList, 203))
	if got := env.tg.lastSent().text; !strings.Contains(got, "нет правил") {
		t.Fatalf("кнопка списка: %q", got)
	}
	next()
	env.handle(t, callbackUpdate(10, cbMenuStatus, 204))
	if got := env.tg.lastSent().text; !strings.Contains(got, "Состояние бота") {
		t.Fatalf("кнопка статуса: %q", got)
	}
}

func TestIntervalDefaultsPresetsAndPrompt(t *testing.T) {
	kb := intervalKeyboard(config.Limits{MinIntervalSeconds: 1800})
	want := []struct {
		label string
		data  string
	}{
		{"30 мин", cbDlgInt + "1800"},
		{"1 ч", cbDlgInt + "3600"},
		{"2 ч", cbDlgInt + "7200"},
		{"6 ч", cbDlgInt + "21600"},
	}
	var got []string
	for _, row := range kb.InlineKeyboard {
		for _, btn := range row {
			data := ""
			if btn.CallbackData != nil {
				data = *btn.CallbackData
			}
			got = append(got, btn.Text+"="+data)
		}
	}
	for _, w := range want {
		if !strings.Contains(strings.Join(got, "|"), w.label+"="+w.data) {
			t.Fatalf("в клавиатуре интервала нет %q: %v", w.label, got)
		}
	}

	cases := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{"30м", 1800, false},
		{"30", 1800, false},
		{"1ч", 3600, false},
		{"1800с", 1800, false},
		{"6ч", 21600, false},
		{"29м", 0, true},
		{"7ч", 0, true},
		{"случайно", 0, true},
	}
	for _, tc := range cases {
		got, err := parseIntervalInput(tc.in, 1800)
		if (err != nil) != tc.wantErr || (!tc.wantErr && got != tc.want) {
			t.Fatalf("parseIntervalInput(%q) = %d, %v; ожидалось %d, err=%v", tc.in, got, err, tc.want, tc.wantErr)
		}
	}

	now := time.Unix(1700000000, 0)
	cfg := config.Config{AdminIDs: map[int64]bool{1: true}, AccessMode: "open", Limits: productionTestLimits()}
	env := newTestEnv(t, cfg, WithBotClock(func() time.Time { return now }))
	if _, err := env.store.EnsureUser(10, "alice", now); err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	env.handle(t, privateMessageUpdate(10, "alice", "/add"))
	env.handle(t, privateMessageUpdate(10, "alice", "Keenetic"))
	env.handle(t, privateMessageUpdate(10, "alice", "1010, 1810"))
	env.handle(t, privateMessageUpdate(10, "alice", "-"))
	env.handle(t, privateMessageUpdate(10, "alice", "до 300"))
	now = now.Add(time.Second)
	env.handle(t, callbackUpdate(10, cbDlgGeo+"all", 200))
	if got := env.tg.lastSent().text; !strings.Contains(got, "Шаг 6/6") || !strings.Contains(got, "Минимум 30 мин") || !strings.Contains(got, "максимум 6 ч") {
		t.Fatalf("подсказка интервала: %q", got)
	}

	// Слишком частый интервал из кнопки/ввода отклоняется.
	now = now.Add(time.Second)
	env.handle(t, callbackUpdate(10, cbDlgInt+"1799", 201))
	if got := env.tg.lastSent().text; !strings.Contains(got, "от 30 мин до 6 ч") {
		t.Fatalf("не показано ограничение минимума: %q", got)
	}
	now = now.Add(time.Second)
	env.handle(t, callbackUpdate(10, cbDlgInt+strconv.Itoa(1800), 202))
	if got := env.tg.lastSent().text; !strings.Contains(got, "Интервал: 30 мин") {
		t.Fatalf("подтверждение не показывает интервал 30 мин: %q", got)
	}
	now = now.Add(time.Second)
	env.handle(t, callbackUpdate(10, cbDlgConfirm, 203))
	list, err := env.svc.ListRules(context.Background(), 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListRules: %v len=%d", err, len(list))
	}
	if list[0].IntervalSeconds != 1800 {
		t.Fatalf("IntervalSeconds=%d, ожидалось 1800", list[0].IntervalSeconds)
	}
}
