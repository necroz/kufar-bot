package telegram

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

func assertMessageParts(t *testing.T, parts []sentMessage, minParts int) string {
	t.Helper()
	if len(parts) < minParts {
		t.Fatalf("отправлено %d сообщений, ожидалось не меньше %d", len(parts), minParts)
	}
	var sb strings.Builder
	for i, msg := range parts {
		if n := utf8.RuneCountInString(msg.text); n > telegramMaxMessageRunes {
			t.Fatalf("сообщение %d длиной %d > %d", i, n, telegramMaxMessageRunes)
		}
		sb.WriteString(msg.text)
	}
	return sb.String()
}

func TestShowLongAdsSplitIntoMessagesWithinLimit(t *testing.T) {
	ads := make([]kufar.Ad, 0, 10)
	for i := 1; i <= 10; i++ {
		ads = append(ads, kufar.Ad{
			ID: int64(i),
			Subject: fmt.Sprintf("Лот-%02d & <b>%s", i,
				strings.Repeat("ж", 600)),
			PriceKopecks: int64(i * 10000),
			URL:          fmt.Sprintf("https://www.kufar.by/item/%d?a=1&b=2", i),
			City:         "Гомель",
		})
	}
	searcher := &fakeSearcher{ads: ads}
	env := newRuleTestEnv(t, searcher)
	mustUser(t, env.store, 10, "alice", *env.clock)
	rule := mustCreateRule(t, env, 10, model.Rule{
		Name:    "Длинный показ",
		Queries: []string{"Keenetic"},
		Enabled: true,
	})

	env.send(t, 10, "alice", "/show "+int64Text(rule.ID))
	msgs := env.tg.sentMessages()
	joined := assertMessageParts(t, msgs, 2)
	if !strings.Contains(joined, "найдено 10") {
		t.Fatalf("выдача не содержит заголовок о 10 лотах: %q", joined[:min(len(joined), 200)])
	}
	for i := 1; i <= 10; i++ {
		marker := fmt.Sprintf("Лот-%02d &amp; &lt;b&gt;", i)
		if !strings.Contains(joined, marker) {
			t.Fatalf("в доставленных сообщениях нет заголовка %q", marker)
		}
	}
	if strings.Contains(joined, "Лот-01 <b>") {
		t.Fatalf("HTML заголовка не экранирован: %q", joined[:min(len(joined), 300)])
	}
}

func TestStatusLongErrorsSplitIntoMessagesWithinLimit(t *testing.T) {
	env := newRuleTestEnv(t, nil)
	mustUser(t, env.store, 10, "alice", *env.clock)
	var ruleIDs []int64
	for i := 1; i <= 3; i++ {
		rule := mustCreateRule(t, env, 10, model.Rule{
			Name:    fmt.Sprintf("Правило-%d", i),
			Queries: []string{fmt.Sprintf("q%d", i)},
			Enabled: true,
		})
		ruleIDs = append(ruleIDs, rule.ID)
		errText := fmt.Sprintf("ОШИБКА_%d_НАЧАЛО %s ОШИБКА_%d_КОНЕЦ",
			i, strings.Repeat("E", 2500), i)
		if _, err := env.store.RecordPollFailure(rule.ID, *env.clock, errText); err != nil {
			t.Fatalf("RecordPollFailure(%d): %v", rule.ID, err)
		}
	}

	env.send(t, 10, "alice", "/status")
	msgs := env.tg.sentMessages()
	joined := assertMessageParts(t, msgs, 2)
	if !strings.Contains(joined, "Состояние бота") {
		t.Fatalf("нет заголовка /status")
	}
	for i := 1; i <= 3; i++ {
		if !strings.Contains(joined, fmt.Sprintf("Правило-%d", i)) {
			t.Fatalf("нет правила %d в /status", i)
		}
		if !strings.Contains(joined, fmt.Sprintf("ОШИБКА_%d_НАЧАЛО", i)) ||
			!strings.Contains(joined, fmt.Sprintf("ОШИБКА_%d_КОНЕЦ", i)) {
			t.Fatalf("длинная ошибка правила %d доставлена не полностью", i)
		}
	}
}
