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
