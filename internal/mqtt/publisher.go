// Package mqtt содержит публикацию состояния и discovery только для правил
// владельца MQTT_OWNER_TELEGRAM_ID в Home Assistant.
package mqtt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"

	"kufar-bot/internal/config"
	"kufar-bot/internal/kufar"
	"kufar-bot/internal/model"
)

const (
	// statusOnline — статус доступности бота в MQTT.
	statusOnline = "online"
	// statusOffline — LWT-статус недоступности бота в MQTT.
	statusOffline = "offline"
	// publishTimeout ограничивает ожидание подтверждения публикации.
	publishTimeout = 2 * time.Second
	// disconnectQuiesceMillis — пауза перед отключением клиента Paho.
	disconnectQuiesceMillis = 250
)

// Broker — абстракция MQTT-брокера для детерминированных тестов.
type Broker interface {
	Connect(ctx context.Context) error
	Publish(topic string, retained bool, payload []byte) error
	Connected() bool
	Close()
}

// PahoClientOptions формирует настройки клиента Paho с LWT и переподключением.
// Пароль и имя пользователя берутся только из конфигурации.
func PahoClientOptions(cfg config.MQTTConfig, clientID string) *paho.ClientOptions {
	opts := paho.NewClientOptions()
	opts.AddBroker(cfg.URL)
	opts.SetClientID(clientID)
	opts.SetUsername(cfg.Username)
	opts.SetPassword(cfg.Password)
	opts.SetWill(statusTopic, statusOffline, 0, true)
	opts.SetAutoReconnect(true)
	opts.SetConnectRetry(true)
	return opts
}

// PahoBroker — реализация Broker поверх MQTT-клиента Paho.
type PahoBroker struct {
	cfg         config.MQTTConfig
	client      paho.Client
	connected   atomic.Bool
	connections chan struct{}
}

// NewPahoBroker создаёт брокер Paho. При подключении (OnConnect) публикует
// retained-статус online в kufar-bot/status.
func NewPahoBroker(cfg config.MQTTConfig, clientID string) *PahoBroker {
	opts := PahoClientOptions(cfg, clientID)
	b := &PahoBroker{cfg: cfg, connections: make(chan struct{}, 1)}
	opts.OnConnect = func(client paho.Client) {
		b.connected.Store(true)
		b.publishStatus(client, statusOnline)
		select {
		case b.connections <- struct{}{}:
		default:
		}
	}
	opts.OnConnectionLost = func(_ paho.Client, err error) {
		b.connected.Store(false)
		slog.Warn("MQTT: соединение потеряно", "error", b.redact(err))
	}
	b.client = paho.NewClient(opts)
	return b
}

// Connections сигнализирует о первом подключении и переподключениях Paho.
func (b *PahoBroker) Connections() <-chan struct{} { return b.connections }

// Connected сообщает текущее состояние соединения с брокером. Значение
// обновляется в OnConnect/OnConnectionLost и читается из /status.
func (b *PahoBroker) Connected() bool {
	if b == nil {
		return false
	}
	return b.connected.Load()
}

// redact скрывает пароль из текста ошибки перед логированием.
func (b *PahoBroker) redact(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	if b.cfg.Password != "" {
		text = strings.ReplaceAll(text, b.cfg.Password, "[скрыто]")
	}
	return text
}

// publishStatus публикует retained-статус онлайн/офлайн с ограниченным ожиданием.
func (b *PahoBroker) publishStatus(client paho.Client, status string) {
	token := client.Publish(statusTopic, 0, true, []byte(status))
	if !token.WaitTimeout(publishTimeout) {
		slog.Error("MQTT: таймаут публикации статуса", "status", status)
		return
	}
	if err := token.Error(); err != nil {
		slog.Error("MQTT: ошибка публикации статуса", "status", status, "error", b.redact(err))
	}
}

// Connect подключается к брокеру и ждёт завершения попытки либо отмены ctx.
func (b *PahoBroker) Connect(ctx context.Context) error {
	if b == nil || b.client == nil {
		return errors.New("MQTT: клиент не создан")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	token := b.client.Connect()
	done := make(chan struct{})
	go func() {
		token.Wait()
		close(done)
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
	}
	if err := token.Error(); err != nil {
		return fmt.Errorf("MQTT: подключение не удалось: %s", b.redact(err))
	}
	return nil
}

// Publish публикует сообщение только при открытом соединении. Ожидание
// ограничено publishTimeout, чтобы сбой MQTT не блокировал Telegram.
func (b *PahoBroker) Publish(topic string, retained bool, payload []byte) error {
	if b == nil || b.client == nil {
		return nil
	}
	if !b.Connected() || !b.client.IsConnectionOpen() {
		return nil
	}
	token := b.client.Publish(topic, 0, retained, payload)
	if !token.WaitTimeout(publishTimeout) {
		return fmt.Errorf("MQTT: таймаут публикации в %s", topic)
	}
	if err := token.Error(); err != nil {
		return fmt.Errorf("MQTT: публикация в %s: %s", topic, b.redact(err))
	}
	return nil
}

// Close отключает клиент Paho и сбрасывает признак подключения. Disconnect
// вызывается и во время попытки подключения, чтобы остановить фоновый retry.
func (b *PahoBroker) Close() {
	if b == nil {
		return
	}
	b.connected.Store(false)
	if b.client != nil {
		b.client.Disconnect(disconnectQuiesceMillis)
	}
}

// Publisher публикует discovery, состояние и события новых лотов только для
// правил владельца MQTT. Правила чужих пользователей игнорируются полностью.
type Publisher struct {
	cfg      config.MQTTConfig
	broker   Broker
	mu       sync.Mutex
	retained map[string][]byte
}

// NewPublisher создаёт публикатор. Если OwnerTelegramID не задан, все методы
// становятся no-op.
func NewPublisher(cfg config.MQTTConfig, broker Broker) *Publisher {
	return &Publisher{cfg: cfg, broker: broker, retained: make(map[string][]byte)}
}

// allowed проверяет, что правило принадлежит владельцу MQTT и публикация включена.
func (p *Publisher) allowed(rule model.Rule) bool {
	if p == nil || p.broker == nil {
		return false
	}
	if p.cfg.OwnerTelegramID == 0 {
		return false
	}
	return rule.OwnerID == p.cfg.OwnerTelegramID
}

// logPublishError логирует ошибку публикации без пароля и пользовательских данных.
func (p *Publisher) logPublishError(topic string, err error) {
	text := err.Error()
	if p.cfg.Password != "" {
		text = strings.ReplaceAll(text, p.cfg.Password, "[скрыто]")
	}
	slog.Error("MQTT: ошибка публикации", "topic", topic, "error", text)
}

// SeedDiscovery подготавливает существующие правила до запуска сетевых клиентов.
func (p *Publisher) SeedDiscovery(rules []model.Rule) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range rules {
		if !p.allowed(r) {
			continue
		}
		messages, err := buildDiscoveryMessages(p.cfg, r)
		if err != nil {
			return err
		}
		for _, msg := range messages {
			p.retained[msg.topic] = msg.payload
		}
	}
	return nil
}

// Replay повторяет только retained-сообщения. События новых лотов одноразовые.
func (p *Publisher) Replay(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for topic, payload := range p.retained {
		if ctx.Err() != nil || !p.broker.Connected() {
			return
		}
		p.send(topic, true, payload)
	}
}

func (p *Publisher) publish(topic string, retained bool, payload []byte) {
	if retained {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.retained[topic] = payload
	}
	p.send(topic, retained, payload)
}

func (p *Publisher) send(topic string, retained bool, payload []byte) {
	online := p.broker.Connected()

	if err := p.broker.Publish(topic, retained, payload); err != nil {
		p.logPublishError(topic, err)
		return
	}
	if retained && len(payload) == 0 && online && p.broker.Connected() {
		delete(p.retained, topic)
	}
}

// PublishDiscovery публикует retained-конфиги discovery для правила владельца.
func (p *Publisher) PublishDiscovery(rule model.Rule) {
	if !p.allowed(rule) {
		return
	}
	messages, err := buildDiscoveryMessages(p.cfg, rule)
	if err != nil {
		slog.Error("MQTT: не удалось собрать discovery", "rule_id", rule.ID, "error", err)
		return
	}
	for _, msg := range messages {
		p.publish(msg.topic, true, msg.payload)
	}
}

// statePayload — состояние правила с id и name для Home Assistant.
type statePayload struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	model.RuleState
}

// PublishEnabled сохраняет данные последнего опроса при паузе и возобновлении.
func (p *Publisher) PublishEnabled(rule model.Rule) {
	if !p.allowed(rule) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	topic := ruleStateTopic(p.cfg, rule.ID)
	state := statePayload{ID: rule.ID, Name: rule.Name, RuleState: model.RuleState{LastNewAt: rule.LastNewAt, LastPollAt: rule.LastPollAt, Latest: []model.AdSummary{}}}
	if data := p.retained[topic]; len(data) > 0 {
		if err := json.Unmarshal(data, &state); err != nil {
			p.logPublishError(topic, err)
			return
		}
	}
	state.Enabled = rule.Enabled
	state.Name = rule.Name
	data, err := json.Marshal(state)
	if err != nil {
		p.logPublishError(topic, err)
		return
	}
	p.retained[topic] = data
	p.send(topic, true, data)
}

// PublishRuleState публикует retained-JSON состояния правила владельца.
func (p *Publisher) PublishRuleState(rule model.Rule, state model.RuleState) {
	if !p.allowed(rule) {
		return
	}
	if state.Latest == nil {
		state.Latest = []model.AdSummary{}
	}
	payload, err := json.Marshal(statePayload{
		ID:        rule.ID,
		Name:      rule.Name,
		RuleState: state,
	})
	if err != nil {
		slog.Error("MQTT: не удалось собрать состояние", "rule_id", rule.ID, "error", err)
		return
	}
	p.publish(ruleStateTopic(p.cfg, rule.ID), true, payload)
}

// newAdPayload — событие нового лота для автоматизаций Home Assistant.
type newAdPayload struct {
	ID           int64     `json:"id"`
	RuleID       int64     `json:"rule_id"`
	Title        string    `json:"title"`
	Price        float64   `json:"price"`
	PriceKopecks int64     `json:"price_kopecks"`
	URL          string    `json:"url"`
	Location     string    `json:"location"`
	ListedAt     time.Time `json:"listed_at"`
	ImageURL     string    `json:"image_url"`
}

// PublishNewAd публикует не-retained событие о новом лоте правила владельца.
func (p *Publisher) PublishNewAd(rule model.Rule, ad kufar.Ad) {
	if !p.allowed(rule) {
		return
	}
	location := ad.City
	if location == "" {
		location = ad.Region
	}
	imageURL := ""
	for _, img := range ad.Images {
		if strings.TrimSpace(img) != "" {
			imageURL = img
			break
		}
	}
	payload, err := json.Marshal(newAdPayload{
		ID:           ad.ID,
		RuleID:       rule.ID,
		Title:        ad.Subject,
		Price:        float64(ad.PriceKopecks) / 100,
		PriceKopecks: ad.PriceKopecks,
		URL:          ad.URL,
		Location:     location,
		ListedAt:     ad.ListTime,
		ImageURL:     imageURL,
	})
	if err != nil {
		slog.Error("MQTT: не удалось собрать событие лота", "rule_id", rule.ID, "error", err)
		return
	}
	p.publish(ruleNewTopic(p.cfg, rule.ID), false, payload)
}

// RemoveRule очищает retained discovery-конфиги и состояние правила владельца.
func (p *Publisher) RemoveRule(rule model.Rule) {
	if !p.allowed(rule) {
		return
	}
	for _, topic := range discoveryTopics(p.cfg, rule.ID) {
		p.publish(topic, true, []byte{})
	}
	p.publish(ruleStateTopic(p.cfg, rule.ID), true, []byte{})
}
