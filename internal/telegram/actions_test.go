package telegram

import (
	"strings"
	"testing"

	"kufar-bot/internal/model"
)

func TestActionMenuFlow(t *testing.T) {
	env := newRuleTestEnv(t, nil)
	mustUser(t, env.store, 10, "alice", *env.clock)
	mustUser(t, env.store, 20, "bob", *env.clock)
	mustCreateRule(t, env, 10, model.Rule{Name: "router", Queries: []string{"test"}, Enabled: true})
	mustCreateRule(t, env, 20, model.Rule{Name: "foreign", Queries: []string{"test"}, Enabled: true})
	buttons := func() map[string]string {
		k := env.tg.lastSent().markup
		if k == nil {
			t.Fatal("нет клавиатуры")
		}
		out := map[string]string{}
		for _, row := range k.InlineKeyboard {
			for _, btn := range row {
				if btn.CallbackData == nil || len(*btn.CallbackData) > 64 {
					t.Fatal(btn)
				}
				out[*btn.CallbackData] = btn.Text
			}
		}
		return out
	}
	env.send(t, 10, "alice", "/menu")
	home := buttons()
	for _, key := range []string{"menu:show", "menu:drop", "menu:deals", "menu:history", "menu:quiet", "menu:blocked", "menu:favorites", cbMenuList, cbMenuAdd, cbMenuHelp, cbMenuStatus} {
		if home[key] == "" {
			t.Error(key)
		}
	}
	env.callback(t, 10, "menu:drop", 1)
	k := buttons()
	if len(k) != 2 || !strings.Contains(k[cbPriceDrop+"1"], "router") {
		t.Fatal(k)
	}
	env.callback(t, 10, cbPriceDrop+"1", 2)
	if buttons()["menu:drop:1:10%"] == "" {
		t.Fatal("нет порога")
	}
	env.callback(t, 10, "menu:drop:1:10%", 3)
	r, _, err := env.store.GetRule(1)
	if err != nil || r.PriceDrop.Percent != 10 {
		t.Fatal(r, err)
	}
	env.callback(t, 10, "menu:quiet", 4)
	if buttons()["menu:quiet:23:00 08:00"] == "" {
		t.Fatal("нет интервала")
	}
	env.callback(t, 10, "menu:quiet:23:00 08:00", 5)
	q, err := env.store.Quiet(10)
	if err != nil || q.Start != 1380 || q.End != 480 {
		t.Fatal(q, err)
	}
	env.callback(t, 10, "menu:quiet:custom", 6)
	env.callback(t, 10, cbHome, 7)
	if _, ok := env.bot.snapshotDialog(10); ok {
		t.Fatal("stale prompt")
	}
	env.send(t, 10, "alice", "/show")
	if buttons()[cbRuleShow+"1"] == "" {
		t.Fatal("no picker")
	}
}
