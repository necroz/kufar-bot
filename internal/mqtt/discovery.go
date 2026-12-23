package mqtt

import (
	"encoding/json"
	"fmt"

	"kufar-bot/internal/config"
	"kufar-bot/internal/model"
)

const (
	// defaultDiscoveryPrefix — префикс discovery Home Assistant по умолчанию.
	defaultDiscoveryPrefix = "homeassistant"
	// defaultTopicPrefix — префикс топиков правил по умолчанию.
	defaultTopicPrefix = "kufar-bot"
	// statusTopic — топик доступности бота в Home Assistant.
	statusTopic = "kufar-bot/status"
	// deviceIdentifier — общий идентификатор устройства Kufar Bot в HA.
	deviceIdentifier = "kufar_bot"
	// deviceName — отображаемое имя устройства в Home Assistant.
	deviceName = "Kufar Bot"
)

// discoveryDevice описывает единое устройство Kufar Bot в Home Assistant.
type discoveryDevice struct {
	Identifiers []string `json:"identifiers"`
	Name        string   `json:"name"`
}

// discoveryConfig — payload MQTT discovery для одной сущности Home Assistant.
type discoveryConfig struct {
	UniqueID          string          `json:"unique_id"`
	Name              string          `json:"name"`
	StateTopic        string          `json:"state_topic"`
	AvailabilityTopic string          `json:"availability_topic"`
	ValueTemplate     string          `json:"value_template"`
	UnitOfMeasurement string          `json:"unit_of_measurement,omitempty"`
	DeviceClass       string          `json:"device_class,omitempty"`
	Device            discoveryDevice `json:"device"`
}

// discoveryMessage — готовая публикация discovery-конфига.
type discoveryMessage struct {
	topic   string
	payload []byte
}

func normalizeDiscoveryPrefix(cfg config.MQTTConfig) string {
	if cfg.DiscoveryPrefix == "" {
		return defaultDiscoveryPrefix
	}
	return cfg.DiscoveryPrefix
}

func normalizeTopicPrefix(cfg config.MQTTConfig) string {
	if cfg.TopicPrefix == "" {
		return defaultTopicPrefix
	}
	return cfg.TopicPrefix
}

func ruleStateTopic(cfg config.MQTTConfig, ruleID int64) string {
	return fmt.Sprintf("%s/rules/%d/state", normalizeTopicPrefix(cfg), ruleID)
}

func ruleNewTopic(cfg config.MQTTConfig, ruleID int64) string {
	return fmt.Sprintf("%s/rules/%d/new", normalizeTopicPrefix(cfg), ruleID)
}

func availabilityTopic() string {
	return statusTopic
}

// discoveryTopics возвращает топики discovery для правила в фиксированном порядке.
func discoveryTopics(cfg config.MQTTConfig, ruleID int64) []string {
	prefix := normalizeDiscoveryPrefix(cfg)
	base := fmt.Sprintf("kufar_bot_rule_%d", ruleID)
	return []string{
		fmt.Sprintf("%s/sensor/%s_count/config", prefix, base),
		fmt.Sprintf("%s/sensor/%s_min_price/config", prefix, base),
		fmt.Sprintf("%s/sensor/%s_last_new_at/config", prefix, base),
		fmt.Sprintf("%s/binary_sensor/%s_has_matches/config", prefix, base),
	}
}

// buildDiscoveryMessages собирает четыре discovery-конфига правила.
func buildDiscoveryMessages(cfg config.MQTTConfig, rule model.Rule) ([]discoveryMessage, error) {
	topics := discoveryTopics(cfg, rule.ID)
	stateTopic := ruleStateTopic(cfg, rule.ID)
	device := discoveryDevice{
		Identifiers: []string{deviceIdentifier},
		Name:        deviceName,
	}
	ruleName := rule.Name
	if ruleName == "" {
		ruleName = fmt.Sprintf("Правило %d", rule.ID)
	}

	configs := []discoveryConfig{
		{
			UniqueID:          fmt.Sprintf("kufar_bot_rule_%d_count", rule.ID),
			Name:              fmt.Sprintf("%s: количество лотов", ruleName),
			StateTopic:        stateTopic,
			AvailabilityTopic: availabilityTopic(),
			ValueTemplate:     "{{ value_json.count }}",
			Device:            device,
		},
		{
			UniqueID:          fmt.Sprintf("kufar_bot_rule_%d_min_price", rule.ID),
			Name:              fmt.Sprintf("%s: минимальная цена", ruleName),
			StateTopic:        stateTopic,
			AvailabilityTopic: availabilityTopic(),
			ValueTemplate:     "{{ value_json.min_price }}",
			UnitOfMeasurement: "BYN",
			DeviceClass:       "monetary",
			Device:            device,
		},
		{
			UniqueID:          fmt.Sprintf("kufar_bot_rule_%d_last_new_at", rule.ID),
			Name:              fmt.Sprintf("%s: последний новый лот", ruleName),
			StateTopic:        stateTopic,
			AvailabilityTopic: availabilityTopic(),
			ValueTemplate:     "{{ value_json.last_new_at }}",
			DeviceClass:       "timestamp",
			Device:            device,
		},
		{
			UniqueID:          fmt.Sprintf("kufar_bot_rule_%d_has_matches", rule.ID),
			Name:              fmt.Sprintf("%s: есть подходящие лоты", ruleName),
			StateTopic:        stateTopic,
			AvailabilityTopic: availabilityTopic(),
			ValueTemplate:     "{{ 'ON' if value_json.count > 0 else 'OFF' }}",
			Device:            device,
		},
	}

	messages := make([]discoveryMessage, 0, len(configs))
	for i, cfgItem := range configs {
		payload, err := json.Marshal(cfgItem)
		if err != nil {
			return nil, fmt.Errorf("discovery %s: %w", topics[i], err)
		}
		messages = append(messages, discoveryMessage{topic: topics[i], payload: payload})
	}
	return messages, nil
}
