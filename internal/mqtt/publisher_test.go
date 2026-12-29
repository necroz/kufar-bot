package mqtt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

// recordedMessage — одна публикация, записанная фейковым брокером.
type recordedMessage struct {
	topic    string
	retained bool
	payload  []byte
}

// fakeBroker детерминированно запоминает публикации без реальной сети.
type fakeBroker struct {
	mu        sync.Mutex
	messages  []recordedMessage
	err       error
	connected bool
}

func (b *fakeBroker) Connect(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		b.connected = false
		return b.err
	}
	b.connected = true
	return nil
}

func (b *fakeBroker) Connected() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connected
}

func (b *fakeBroker) Publish(topic string, retained bool, payload []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	b.messages = append(b.messages, recordedMessage{
		topic:    topic,
		retained: retained,
		payload:  append([]byte(nil), payload...),
	})
	return nil
}

func (b *fakeBroker) Close() {
	b.mu.Lock()
	b.connected = false
	b.mu.Unlock()
}

func (b *fakeBroker) all() []recordedMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]recordedMessage(nil), b.messages...)
}

func ownerConfig(ownerID int64) config.MQTTConfig {
	return config.MQTTConfig{
		URL:             "tcp://mosquitto:1883",
		Username:        "user",
		Password:        "secret-password",
		DiscoveryPrefix: "homeassistant",
		TopicPrefix:     "kufar-bot",
		OwnerTelegramID: ownerID,
	}
}

func sampleRule(ownerID int64) model.Rule {
	return model.Rule{
		ID:      7,
		OwnerID: ownerID,
		Name:    "Keenetic до 300 BYN",
		Enabled: true,
	}
}

func sampleAd() kufar.Ad {
	return kufar.Ad{
		ID:           555,
		Subject:      "Keenetic 1010",
		PriceKopecks: 19900,
		URL:          "https://www.kufar.by/item/555",
		City:         "Гомель",
		Region:       "Гомельская область",
		ListTime:     time.Date(2026, 12, 23, 10, 30, 0, 0, time.UTC),
		Images:       []string{"", "https://img.kufar.by/555.jpg"},
	}
}

func sampleState() model.RuleState {
	minPrice := 150.5
	lastNew := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	lastPoll := time.Date(2026, 12, 23, 10, 30, 0, 0, time.UTC)
	return model.RuleState{
		Count:      3,
		MinPrice:   &minPrice,
		LastNewAt:  &lastNew,
		LastPollAt: &lastPoll,
		Enabled:    true,
		Latest: []model.AdSummary{
			{
				ID:       555,
				Title:    "Keenetic 1010",
				Price:    199,
				URL:      "https://www.kufar.by/item/555",
				Location: "Гомель",
				ListedAt: lastNew,
			},
		},
	}
}

func TestPublisherIgnoresForeignRulesAndZeroOwner(t *testing.T) {
	cases := []struct {
		name    string
		ownerID int64
		rule    model.Rule
	}{
		{
			name:    "foreign rule",
			ownerID: 42,
			rule:    sampleRule(99),
		},
		{
			name:    "owner disabled",
			ownerID: 0,
			rule:    sampleRule(0),
		},
		{
			name:    "owner disabled even for nonzero rule",
			ownerID: 0,
			rule:    sampleRule(42),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			broker := &fakeBroker{}
			pub := NewPublisher(ownerConfig(tc.ownerID), broker)

			pub.PublishDiscovery(tc.rule)
			pub.PublishRuleState(tc.rule, sampleState())
			pub.PublishNewAd(tc.rule, sampleAd())
			pub.RemoveRule(tc.rule)

			if got := broker.all(); len(got) != 0 {
				t.Fatalf("ожидалось 0 публикаций, получено %d: %+v", len(got), got)
			}
		})
	}
}

func TestPublisherOwnerDiscoveryStateAndEvents(t *testing.T) {
	broker := &fakeBroker{}
	cfg := ownerConfig(42)
	pub := NewPublisher(cfg, broker)
	rule := sampleRule(42)

	pub.PublishDiscovery(rule)

	msgs := broker.all()
	if len(msgs) != 4 {
		t.Fatalf("ожидалось 4 discovery-публикации, получено %d", len(msgs))
	}

	wantTopics := map[string]string{
		"homeassistant/sensor/kufar_bot_rule_7_count/config":              "kufar_bot_rule_7_count",
		"homeassistant/sensor/kufar_bot_rule_7_min_price/config":          "kufar_bot_rule_7_min_price",
		"homeassistant/sensor/kufar_bot_rule_7_last_new_at/config":        "kufar_bot_rule_7_last_new_at",
		"homeassistant/binary_sensor/kufar_bot_rule_7_has_matches/config": "kufar_bot_rule_7_has_matches",
	}
	seen := make(map[string]bool)
	for _, msg := range msgs {
		uniqueID, ok := wantTopics[msg.topic]
		if !ok {
			t.Errorf("неожиданный discovery-топик %q", msg.topic)
			continue
		}
		seen[msg.topic] = true
		if !msg.retained {
			t.Errorf("discovery %q должно быть retained", msg.topic)
		}

		var payload map[string]any
		if err := json.Unmarshal(msg.payload, &payload); err != nil {
			t.Fatalf("discovery %q: некорректный JSON: %v", msg.topic, err)
		}
		if payload["unique_id"] != uniqueID {
			t.Errorf("discovery %q: unique_id = %v, ожидалось %q", msg.topic, payload["unique_id"], uniqueID)
		}
		if payload["availability_topic"] != "kufar-bot/status" {
			t.Errorf("discovery %q: availability_topic = %v", msg.topic, payload["availability_topic"])
		}
		if payload["state_topic"] != "kufar-bot/rules/7/state" {
			t.Errorf("discovery %q: state_topic = %v", msg.topic, payload["state_topic"])
		}
		tmpl, ok := payload["value_template"].(string)
		if !ok || strings.TrimSpace(tmpl) == "" {
			t.Errorf("discovery %q: пустой value_template", msg.topic)
		}
		device, ok := payload["device"].(map[string]any)
		if !ok {
			t.Fatalf("discovery %q: нет device", msg.topic)
		}
		identifiers, ok := device["identifiers"].([]any)
		if !ok || len(identifiers) != 1 || identifiers[0] != "kufar_bot" {
			t.Errorf("discovery %q: device.identifiers = %v", msg.topic, device["identifiers"])
		}
	}
	if len(seen) != len(wantTopics) {
		t.Errorf("получены не все discovery-топики: %v", seen)
	}

	// state: retained, JSON с id/name и полями RuleState.
	pub.PublishRuleState(rule, sampleState())
	msgs = broker.all()
	if len(msgs) != 5 {
		t.Fatalf("ожидалось 5 публикаций после state, получено %d", len(msgs))
	}
	stateMsg := msgs[4]
	if stateMsg.topic != "kufar-bot/rules/7/state" {
		t.Fatalf("state topic = %q", stateMsg.topic)
	}
	if !stateMsg.retained {
		t.Error("state должно быть retained")
	}
	var statePayload map[string]any
	if err := json.Unmarshal(stateMsg.payload, &statePayload); err != nil {
		t.Fatalf("state: некорректный JSON: %v", err)
	}
	if statePayload["id"] != float64(7) {
		t.Errorf("state.id = %v", statePayload["id"])
	}
	if statePayload["name"] != rule.Name {
		t.Errorf("state.name = %v", statePayload["name"])
	}
	if statePayload["count"] != float64(3) {
		t.Errorf("state.count = %v", statePayload["count"])
	}
	if statePayload["min_price"] != 150.5 {
		t.Errorf("state.min_price = %v", statePayload["min_price"])
	}
	if statePayload["last_new_at"] == nil || statePayload["last_poll_at"] == nil {
		t.Errorf("state: отсутствуют метки времени: %v", statePayload)
	}
	latest, ok := statePayload["latest"].([]any)
	if !ok || len(latest) != 1 {
		t.Fatalf("state.latest = %v", statePayload["latest"])
	}
	latestAd, ok := latest[0].(map[string]any)
	if !ok || latestAd["id"] != float64(555) {
		t.Errorf("state.latest[0] = %v", latest[0])
	}

	// new: не retained, JSON со всеми полями события.
	pub.PublishNewAd(rule, sampleAd())
	msgs = broker.all()
	if len(msgs) != 6 {
		t.Fatalf("ожидалось 6 публикаций после new, получено %d", len(msgs))
	}
	newMsg := msgs[5]
	if newMsg.topic != "kufar-bot/rules/7/new" {
		t.Fatalf("new topic = %q", newMsg.topic)
	}
	if newMsg.retained {
		t.Error("событие new не должно быть retained")
	}
	var newPayload map[string]any
	if err := json.Unmarshal(newMsg.payload, &newPayload); err != nil {
		t.Fatalf("new: некорректный JSON: %v", err)
	}
	checks := map[string]any{
		"id":            float64(555),
		"rule_id":       float64(7),
		"title":         "Keenetic 1010",
		"price":         199.0,
		"price_kopecks": float64(19900),
		"url":           "https://www.kufar.by/item/555",
		"location":      "Гомель",
		"image_url":     "https://img.kufar.by/555.jpg",
	}
	for field, want := range checks {
		if got := newPayload[field]; got != want {
			t.Errorf("new.%s = %v, ожидалось %v", field, got, want)
		}
	}
	if newPayload["listed_at"] == nil || newPayload["listed_at"] == "" {
		t.Errorf("new.listed_at = %v", newPayload["listed_at"])
	}
}

func TestPublisherRemoveClearsRetainedTopics(t *testing.T) {
	broker := &fakeBroker{}
	pub := NewPublisher(ownerConfig(42), broker)
	rule := sampleRule(42)

	pub.RemoveRule(rule)

	msgs := broker.all()
	if len(msgs) != 5 {
		t.Fatalf("ожидалось 5 очищающих публикаций, получено %d", len(msgs))
	}
	wantTopics := map[string]bool{
		"homeassistant/sensor/kufar_bot_rule_7_count/config":              false,
		"homeassistant/sensor/kufar_bot_rule_7_min_price/config":          false,
		"homeassistant/sensor/kufar_bot_rule_7_last_new_at/config":        false,
		"homeassistant/binary_sensor/kufar_bot_rule_7_has_matches/config": false,
		"kufar-bot/rules/7/state":                                         false,
	}
	for _, msg := range msgs {
		if _, ok := wantTopics[msg.topic]; !ok {
			t.Errorf("неожиданный топик при удалении: %q", msg.topic)
			continue
		}
		wantTopics[msg.topic] = true
		if !msg.retained {
			t.Errorf("очистка %q должна быть retained", msg.topic)
		}
		if len(msg.payload) != 0 {
			t.Errorf("очистка %q должна иметь пустой payload, получено %q", msg.topic, msg.payload)
		}
	}
	for topic, seen := range wantTopics {
		if !seen {
			t.Errorf("не очищен топик %q", topic)
		}
	}
}

func TestPahoClientOptionsLWT(t *testing.T) {
	cfg := ownerConfig(42)
	opts := PahoClientOptions(cfg, "kufar-bot-test")

	if len(opts.Servers) != 1 || opts.Servers[0].String() != cfg.URL {
		t.Fatalf("Servers = %v, ожидалось %q", opts.Servers, cfg.URL)
	}
	if opts.Username != cfg.Username || opts.Password != cfg.Password {
		t.Errorf("учётные данные не перенесены из cfg")
	}
	if !opts.WillEnabled {
		t.Error("WillEnabled должен быть true")
	}
	if opts.WillTopic != "kufar-bot/status" {
		t.Errorf("WillTopic = %q", opts.WillTopic)
	}
	if string(opts.WillPayload) != "offline" {
		t.Errorf("WillPayload = %q", opts.WillPayload)
	}
	if opts.WillQos != 0 || !opts.WillRetained {
		t.Errorf("WillQos/WillRetained = %d/%v", opts.WillQos, opts.WillRetained)
	}
	if !opts.AutoReconnect {
		t.Error("AutoReconnect должен быть true")
	}
	if !opts.ConnectRetry {
		t.Error("ConnectRetry должен быть true")
	}
	if opts.ClientID != "kufar-bot-test" {
		t.Errorf("ClientID = %q", opts.ClientID)
	}
}

func TestPublisherSwallowsBrokerErrors(t *testing.T) {
	broker := &fakeBroker{err: errors.New("broker unavailable")}
	pub := NewPublisher(ownerConfig(42), broker)
	rule := sampleRule(42)

	pub.PublishDiscovery(rule)
	pub.PublishRuleState(rule, sampleState())
	pub.PublishNewAd(rule, sampleAd())
	pub.RemoveRule(rule)
}

func TestPahoBrokerDisconnectedPublishIsNoop(t *testing.T) {
	broker := NewPahoBroker(ownerConfig(42), "kufar-bot-disconnected")
	if broker.Connected() {
		t.Fatal("новый PahoBroker не должен считаться подключённым")
	}
	if err := broker.Publish("kufar-bot/rules/7/state", true, []byte(`{}`)); err != nil {
		t.Fatalf("Publish без подключения не должен возвращать ошибку: %v", err)
	}
	broker.Close()
	if broker.Connected() {
		t.Fatal("PahoBroker после Close не должен считаться подключённым")
	}
}

func TestPahoBrokerConnectedTracksState(t *testing.T) {
	broker := NewPahoBroker(ownerConfig(42), "kufar-bot-state")
	t.Cleanup(broker.Close)
	if broker.Connected() {
		t.Fatal("начальное состояние должно быть disconnected")
	}
	broker.connected.Store(true)
	if !broker.Connected() {
		t.Fatal("Connected() должен вернуть true после OnConnect")
	}
	broker.connected.Store(false)
	if broker.Connected() {
		t.Fatal("Connected() должен вернуть false после OnConnectionLost")
	}
}

func TestReplayRetainedStatePauseAndRemoval(t *testing.T) {
	broker := &fakeBroker{err: errors.New("offline")}
	pub := NewPublisher(ownerConfig(42), broker)
	r := sampleRule(42)
	if err := pub.SeedDiscovery([]model.Rule{r, sampleRule(43)}); err != nil {
		t.Fatal(err)
	}
	pub.PublishRuleState(r, sampleState())
	pub.PublishNewAd(r, sampleAd())
	r.Enabled = false
	pub.PublishEnabled(r)
	broker.err = nil
	broker.connected = true
	pub.Replay(context.Background())
	msgs := broker.all()
	if len(msgs) != 5 {
		t.Fatal(msgs)
	}
	found := false
	for _, msg := range msgs {
		if !msg.retained {
			t.Fatal("повторное событие")
		}
		if strings.HasSuffix(msg.topic, "/state") {
			var state statePayload
			if err := json.Unmarshal(msg.payload, &state); err != nil || state.Enabled || state.Count != sampleState().Count {
				t.Fatal(state, err)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("нет состояния")
	}
	broker.err = errors.New("offline")
	broker.connected = false
	pub.RemoveRule(r)
	broker.err = nil
	broker.connected = true
	pub.Replay(context.Background())
	pub.Replay(context.Background())
	msgs = broker.all()
	if len(msgs) != 10 {
		t.Fatal(len(msgs))
	}
	for _, m := range msgs[5:] {
		if len(m.payload) > 0 {
			t.Fatal(m.topic)
		}
	}
}
