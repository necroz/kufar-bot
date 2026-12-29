package telegram

import (
	"fmt"
	"strings"
	"testing"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

func TestDropSettings(t *testing.T) {
	env := newRuleTestEnv(t, nil)
	mustUser(t, env.store, 10, "alice", *env.clock)
	r := mustCreateRule(t, env, 10, model.Rule{Name: "X", Queries: []string{"test"}, Enabled: true})
	id := fmt.Sprint(r.ID)
	check := func(want model.PriceDrop) {
		t.Helper()
		got, ok, err := env.store.GetRule(r.ID)
		if !ok || err != nil || got.PriceDrop != want {
			t.Fatal(got.PriceDrop, err)
		}
	}
	env.callback(t, 10, cbPriceDrop+id, 1)
	env.send(t, 10, "alice", "0%")
	check(model.PriceDrop{})
	env.send(t, 10, "alice", "2,50 BYN")
	check(model.PriceDrop{Kopecks: 250})
	env.send(t, 10, "alice", "/drop "+id+" 5%")
	check(model.PriceDrop{Percent: 5})
	env.send(t, 20, "bob", "/drop "+id+" off")
	env.callback(t, 20, cbPriceDrop+id, 2)
	if _, ok := env.bot.snapshotDialog(20); ok {
		t.Fatal("foreign dialog")
	}
	check(model.PriceDrop{Percent: 5})
	env.send(t, 10, "alice", "/drop "+id+" off")
	check(model.PriceDrop{})
	for _, raw := range []string{"-1", "1.222", "100%", "2.5%", "0", "0 BYN", "x", "2 USD", "+1%", ""} {
		if _, ok := parseDrop(raw); ok {
			t.Error(raw)
		}
	}
}

func TestPriceDropRendering(t *testing.T) {
	ad := notifierAd(1, "<item>")
	ad.PreviousPriceKopecks = 30000
	ad.PriceKopecks = 25000
	digest, _ := formatAdsDigest(model.Rule{ID: 1}, []kufar.Ad{ad}, 0)
	for _, text := range []string{formatAdCard(ad), digest} {
		if !strings.Contains(text, "300 BYN → 250 BYN") || !strings.Contains(text, "&lt;item&gt;") {
			t.Fatal(text)
		}
	}
}
