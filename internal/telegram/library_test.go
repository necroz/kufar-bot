package telegram

import (
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
	"strings"
	"testing"
)

func TestFavoriteOwnerAndRemoval(t *testing.T) {
	env := newRuleTestEnv(t, &fakeSearcher{ads: []kufar.Ad{{ID: 7, Subject: "A&B", PriceKopecks: 500}}})
	mustUser(t, env.store, 10, "a", *env.clock)
	mustCreateRule(t, env, 10, model.Rule{Name: "X", Queries: []string{"test"}, Enabled: true})
	env.send(t, 10, "a", "/show 1")
	env.callback(t, 10, "fav:7", 1)
	env.callback(t, 20, "fav:7", 1)
	env.send(t, 20, "b", "/favorites")
	if strings.Contains(env.tg.lastSent().text, "A&amp;B") {
		t.Fatal("cross owner")
	}
	env.send(t, 10, "a", "/favorites")
	if !strings.Contains(env.tg.lastSent().text, "A&amp;B") {
		t.Fatal(env.tg.lastSent().text)
	}
	env.callback(t, 10, "unfav:7", 2)
	env.send(t, 10, "a", "/favorites")
	if strings.Contains(env.tg.lastSent().text, "A&amp;B") {
		t.Fatal("not removed")
	}
}

func TestBlockSellerByAccount(t *testing.T) {
	env := newRuleTestEnv(t, &fakeSearcher{ads: []kufar.Ad{{ID: 7, AccountID: "abc", Subject: "first"}, {ID: 8, AccountID: "abc", Subject: "second"}, {ID: 9, Subject: "other"}}})
	mustUser(t, env.store, 10, "a", *env.clock)
	mustCreateRule(t, env, 10, model.Rule{Name: "X", Queries: []string{"test"}, Enabled: true})
	env.send(t, 10, "a", "/show 1")
	env.callback(t, 20, "hide:7", 1)
	env.callback(t, 10, "hide:7", 1)
	env.callback(t, 20, "restore:1", 2)
	env.send(t, 10, "a", "/show 1")
	text := env.tg.lastSent().text
	if strings.Contains(text, "second") || strings.Contains(text, "first") || !strings.Contains(text, "other") {
		t.Fatal(text)
	}
	env.send(t, 10, "a", "/blocked")
	if !strings.Contains(env.tg.lastSent().text, "first") {
		t.Fatal("missing seller")
	}
	env.callback(t, 10, "restore:1", 2)
	env.send(t, 10, "a", "/show 1")
	if !strings.Contains(env.tg.lastSent().text, "second") {
		t.Fatal("still blocked")
	}
}

func TestQuietCommand(t *testing.T) {
	env := newRuleTestEnv(t, nil)
	env.send(t, 10, "alice", "/quiet 23:15 08:00")
	env.send(t, 10, "alice", "/quiet 24:00 20:00")
	env.send(t, 10, "alice", "/quiet")
	if !strings.Contains(env.tg.lastSent().text, "23:15–08:00") {
		t.Fatal(env.tg.lastSent().text)
	}
	env.send(t, 10, "alice", "/quiet off")
	q, err := env.store.Quiet(10)
	if err != nil || q.Start != q.End {
		t.Fatal(q, err)
	}
}
