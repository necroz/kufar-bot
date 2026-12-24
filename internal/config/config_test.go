package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadValidOpen(t *testing.T) {
	env := map[string]string{
		"TELEGRAM_BOT_TOKEN":     "123:abc",
		"ADMIN_TELEGRAM_IDS":     "42",
		"ACCESS_MODE":            "open",
		"MQTT_OWNER_TELEGRAM_ID": "42",
	}
	cfg, err := Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AccessMode != "open" || !cfg.AdminIDs[42] {
		t.Fatal("bad access")
	}
	if cfg.Limits.MaxRulesPerUser != 3 || cfg.Limits.DefaultIntervalSeconds != 3600 ||
		cfg.Limits.MinIntervalSeconds != 1800 ||
		cfg.Limits.KufarMinRequestInterval != 400*time.Millisecond {
		t.Fatal("bad defaults")
	}
	if cfg.MQTT.DiscoveryPrefix != "homeassistant" || cfg.DatabasePath != "/data/kufar-bot.db" {
		t.Fatal("bad defaults")
	}
	if cfg.MQTT.OwnerTelegramID != 42 {
		t.Fatal("bad mqtt owner")
	}
}

func TestLoadRejectsMissingAdmin(t *testing.T) {
	env := map[string]string{
		"TELEGRAM_BOT_TOKEN": "123:abc",
	}
	_, err := Load(func(k string) string { return env[k] })
	if err == nil {
		t.Fatal("ожидалась ошибка при отсутствии ADMIN_TELEGRAM_IDS")
	}
	if strings.Contains(err.Error(), "123:abc") {
		t.Fatal("токен попал в текст ошибки")
	}
}

func TestLoadRejectsMissingToken(t *testing.T) {
	env := map[string]string{
		"ADMIN_TELEGRAM_IDS": "42",
	}
	_, err := Load(func(k string) string { return env[k] })
	if err == nil {
		t.Fatal("ожидалась ошибка при отсутствии TELEGRAM_BOT_TOKEN")
	}
}

func TestLoadRejectsBadAccessMode(t *testing.T) {
	env := map[string]string{
		"TELEGRAM_BOT_TOKEN": "123:abc",
		"ADMIN_TELEGRAM_IDS": "42",
		"ACCESS_MODE":        "admin",
	}
	_, err := Load(func(k string) string { return env[k] })
	if err == nil {
		t.Fatal("ожидалась ошибка для неизвестного ACCESS_MODE")
	}
}

func TestLoadDefaultsClosed(t *testing.T) {
	env := map[string]string{
		"TELEGRAM_BOT_TOKEN": "123:abc",
		"ADMIN_TELEGRAM_IDS": "42",
	}
	cfg, err := Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AccessMode != "closed" {
		t.Fatalf("ACCESS_MODE по умолчанию = %q, ожидалось closed", cfg.AccessMode)
	}
	if !cfg.AdminIDs[42] {
		t.Fatal("админ не распознан")
	}
	if cfg.MQTT.OwnerTelegramID != 0 {
		t.Fatalf("MQTT владелец по умолчанию = %d, ожидалось 0", cfg.MQTT.OwnerTelegramID)
	}
	if cfg.MQTT.URL != "tcp://mosquitto:1883" || cfg.MQTT.TopicPrefix != "kufar-bot" {
		t.Fatal("неверные значения MQTT по умолчанию")
	}
	if cfg.LogLevel != "info" {
		t.Fatalf("LOG_LEVEL по умолчанию = %q, ожидалось info", cfg.LogLevel)
	}
	limits := cfg.Limits
	if limits.DefaultIntervalSeconds != 3600 || limits.MinIntervalSeconds != 1800 ||
		limits.MaxQueriesPerRule != 3 || limits.MaxKeywordsPerList != 20 || limits.MaxKeywordLength != 50 ||
		limits.MaxQueryLength != 100 || limits.MaxNameLength != 64 ||
		limits.MaxPagesPerQuery != 2 || limits.MaxNewNotificationsPerRuleCycle != 5 {
		t.Fatalf("неверные лимиты по умолчанию: %+v", limits)
	}
}

func TestLoadParsesAllowlistAndLimits(t *testing.T) {
	env := map[string]string{
		"TELEGRAM_BOT_TOKEN":         "123:abc",
		"ADMIN_TELEGRAM_IDS":         "42",
		"TELEGRAM_ALLOWED_USER_IDS":  "1, 2",
		"MAX_RULES_PER_USER":         "7",
		"MAX_KEYWORDS_PER_LIST":      "10",
		"KUFAR_MIN_REQUEST_INTERVAL": "250ms",
	}
	cfg, err := Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.AllowedIDs) != 2 || !cfg.AllowedIDs[1] || !cfg.AllowedIDs[2] {
		t.Fatalf("неверный allowlist: %+v", cfg.AllowedIDs)
	}
	if cfg.Limits.MaxRulesPerUser != 7 {
		t.Fatalf("MaxRulesPerUser = %d, ожидалось 7", cfg.Limits.MaxRulesPerUser)
	}
	if cfg.Limits.MaxKeywordsPerList != 10 {
		t.Fatalf("MaxKeywordsPerList = %d, ожидалось 10", cfg.Limits.MaxKeywordsPerList)
	}
	if cfg.Limits.KufarMinRequestInterval != 250*time.Millisecond {
		t.Fatalf("KufarMinRequestInterval = %s, ожидалось 250ms", cfg.Limits.KufarMinRequestInterval)
	}
}

func TestLoadRejectsBadValuesWithoutSecrets(t *testing.T) {
	cases := map[string]map[string]string{
		"плохой лимит": {
			"TELEGRAM_BOT_TOKEN": "123:abc",
			"ADMIN_TELEGRAM_IDS": "42",
			"MAX_RULES_PER_USER": "abc",
		},
		"плохой интервал": {
			"TELEGRAM_BOT_TOKEN":         "123:abc",
			"ADMIN_TELEGRAM_IDS":         "42",
			"KUFAR_MIN_REQUEST_INTERVAL": "быстро",
		},
		"плохой ID админа": {
			"TELEGRAM_BOT_TOKEN": "123:abc",
			"ADMIN_TELEGRAM_IDS": "42,abc",
		},
		"нулевой интервал": {
			"TELEGRAM_BOT_TOKEN":         "123:abc",
			"ADMIN_TELEGRAM_IDS":         "42",
			"KUFAR_MIN_REQUEST_INTERVAL": "0ms",
		},
		"слишком частый минимум": {
			"TELEGRAM_BOT_TOKEN":        "123:abc",
			"ADMIN_TELEGRAM_IDS":        "42",
			"MIN_RULE_INTERVAL_SECONDS": "60",
		},
		"дефолт меньше минимума": {
			"TELEGRAM_BOT_TOKEN":            "123:abc",
			"ADMIN_TELEGRAM_IDS":            "42",
			"MIN_RULE_INTERVAL_SECONDS":     "1800",
			"DEFAULT_RULE_INTERVAL_SECONDS": "120",
		},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load(func(k string) string { return env[k] })
			if err == nil {
				t.Fatal("ожидалась ошибка")
			}
			if strings.Contains(err.Error(), "123:abc") {
				t.Fatal("токен попал в текст ошибки")
			}
		})
	}
}
