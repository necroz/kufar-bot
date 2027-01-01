package telegram

import (
	"context"
	"errors"
	"strings"
	"testing"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

func TestEditIncludeShowsMatchingAdsImmediately(t *testing.T) {
	searcher := &fakeSearcher{ads: []kufar.Ad{
		{ID: 777, Subject: "Keenetic 3811", PriceKopecks: 29000, URL: "https://www.kufar.by/item/777"},
		{ID: 778, Subject: "Keenetic 1010", PriceKopecks: 15000, URL: "https://www.kufar.by/item/778"},
	}}
	env := newDialogTestEnv(t, searcher)
	owner := int64(10)
	mustUser(t, env.store, owner, "alice", *env.clock)
	rule, err := env.svc.CreateRule(context.Background(), owner, model.Rule{
		Name:            "Keenetic",
		Queries:         []string{"Keenetic"},
		IncludeAny:      []string{"1010"},
		PriceMaxKopecks: intPtr(30000),
		IntervalSeconds: 120,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	env.callback(t, owner, "edit:include:"+int64Text(rule.ID), 500)
	env.send(t, owner, "3811")

	if got := searcher.callCount(); got != 1 {
		t.Fatalf("после правки разовый поиск вызван %d раз, ожидалось 1", got)
	}
	updated, ok, err := env.store.GetRule(rule.ID)
	if err != nil || !ok {
		t.Fatalf("GetRule: ok=%v err=%v", ok, err)
	}
	if len(updated.IncludeAny) != 1 || updated.IncludeAny[0] != "3811" {
		t.Fatalf("IncludeAny=%v, ожидалось [3811]", updated.IncludeAny)
	}
	if seen, err := env.store.SeenIDs(rule.ID); err != nil || len(seen) != 0 {
		t.Fatalf("разовый поиск изменил seen: %v err=%v", seen, err)
	}
	msgs := env.tg.sentMessages()
	if len(msgs) < 2 {
		t.Fatalf("ожидались карточка правила и результаты поиска, отправлено %d сообщений", len(msgs))
	}
	joined := msgs[len(msgs)-2].text + "\n" + msgs[len(msgs)-1].text
	if !strings.Contains(joined, "Keenetic") {
		t.Fatalf("после правки не показана карточка правила: %q", joined)
	}
	if !strings.Contains(joined, "найдено 1") || !strings.Contains(joined, "Keenetic 3811") ||
		!strings.Contains(joined, "https://www.kufar.by/item/777") {
		t.Fatalf("результаты разового поиска после правки не показаны: %q", joined)
	}
	if strings.Contains(joined, "Keenetic 1010") {
		t.Fatalf("в результатах показан лот, не подходящий по новым критериям: %q", joined)
	}
}

func TestEditCallbackShowsMatchingAdsImmediately(t *testing.T) {
	searcher := &fakeSearcher{ads: []kufar.Ad{
		{ID: 777, Subject: "Keenetic 3811", PriceKopecks: 29000, URL: "https://www.kufar.by/item/777"},
	}}
	env := newDialogTestEnv(t, searcher)
	owner := int64(10)
	mustUser(t, env.store, owner, "alice", *env.clock)
	rule, err := env.svc.CreateRule(context.Background(), owner, model.Rule{
		Name:            "Keenetic",
		Queries:         []string{"Keenetic"},
		PriceMaxKopecks: intPtr(30000),
		IntervalSeconds: 120,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	env.callback(t, owner, "edit:photo:"+int64Text(rule.ID), 501)

	if got := searcher.callCount(); got != 1 {
		t.Fatalf("после быстрой правки разовый поиск вызван %d раз, ожидалось 1", got)
	}
	updated, ok, err := env.store.GetRule(rule.ID)
	if err != nil || !ok || !updated.PhotoOnly {
		t.Fatalf("правка photo_only не сохранена: ok=%v err=%v rule=%+v", ok, err, updated)
	}
	joined := env.allSentText()
	if !strings.Contains(joined, "найдено 1") || !strings.Contains(joined, "Keenetic 3811") {
		t.Fatalf("после быстрой правки результаты поиска не показаны: %q", joined)
	}
}

func TestEditSkipShowsMatchingAdsImmediately(t *testing.T) {
	searcher := &fakeSearcher{ads: []kufar.Ad{
		{ID: 777, Subject: "Keenetic 3811", PriceKopecks: 29000, URL: "https://www.kufar.by/item/777"},
	}}
	env := newDialogTestEnv(t, searcher)
	owner := int64(10)
	mustUser(t, env.store, owner, "alice", *env.clock)
	rule, err := env.svc.CreateRule(context.Background(), owner, model.Rule{
		Name:            "Keenetic",
		Queries:         []string{"Keenetic"},
		IncludeAny:      []string{"1010"},
		IntervalSeconds: 120,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	env.callback(t, owner, "edit:include:"+int64Text(rule.ID), 502)
	env.callback(t, owner, "dlg:skip", 503)

	if got := searcher.callCount(); got != 1 {
		t.Fatalf("после пропуска правки разовый поиск вызван %d раз, ожидалось 1", got)
	}
	joined := env.allSentText()
	if !strings.Contains(joined, "найдено 1") || !strings.Contains(joined, "Keenetic 3811") {
		t.Fatalf("после пропуска результаты поиска не показаны: %q", joined)
	}
}

func TestEditSavedWhenImmediateShowFails(t *testing.T) {
	searcher := &fakeSearcher{err: errors.New("kufar down")}
	env := newDialogTestEnv(t, searcher)
	owner := int64(10)
	mustUser(t, env.store, owner, "alice", *env.clock)
	rule, err := env.svc.CreateRule(context.Background(), owner, model.Rule{
		Name:            "Keenetic",
		Queries:         []string{"Keenetic"},
		PriceMaxKopecks: intPtr(30000),
		IntervalSeconds: 120,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	env.callback(t, owner, "edit:price:"+int64Text(rule.ID), 504)
	env.send(t, owner, "до 200")

	if got := searcher.callCount(); got != 1 {
		t.Fatalf("разовый поиск вызван %d раз, ожидалось 1", got)
	}
	updated, ok, err := env.store.GetRule(rule.ID)
	if err != nil || !ok || updated.PriceMaxKopecks == nil || *updated.PriceMaxKopecks != 20000 {
		t.Fatalf("правка не сохранена при сбое поиска: ok=%v err=%v rule=%+v", ok, err, updated)
	}
	text := env.allSentText()
	if !strings.Contains(text, "Правило сохранено") {
		t.Fatalf("после сбоя поиска не подтверждено сохранение правила: %q", text)
	}
	if !strings.Contains(text, "Показать сейчас") {
		t.Fatalf("после сбоя поиска нет подсказки про «Показать сейчас»: %q", text)
	}
}
