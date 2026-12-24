// Package config читает и проверяет настройки бота из переменных окружения.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Config — полная конфигурация приложения kufar-bot.
type Config struct {
	TelegramToken string
	AdminIDs      map[int64]bool
	AccessMode    string // "closed" | "open"
	AllowedIDs    map[int64]bool
	MQTT          MQTTConfig
	DatabasePath  string
	LogLevel      string
	KufarProxyURL string // необязательный HTTP/SOCKS-прокси для запросов к Kufar
	Limits        Limits
}

// MQTTConfig — параметры подключения к брокеру и публикации в Home Assistant.
type MQTTConfig struct {
	URL             string
	Username        string
	Password        string
	DiscoveryPrefix string
	TopicPrefix     string
	OwnerTelegramID int64
}

// Limits — квоты и ограничения на правила, фразы, слова и запросы к Kufar.
type Limits struct {
	MaxRulesPerUser                 int
	DefaultIntervalSeconds          int
	MinIntervalSeconds              int
	MaxQueriesPerRule               int
	MaxKeywordsPerList              int
	MaxKeywordLength                int
	MaxQueryLength                  int
	MaxNameLength                   int
	MaxPagesPerQuery                int
	MaxNewNotificationsPerRuleCycle int
	KufarMinRequestInterval         time.Duration
}

const (
	// maxNewNotificationsPerCycle ограничивает число отдельных карточек за цикл.
	maxNewNotificationsPerCycle = 5
	defaultMinRequestInterval   = 400 * time.Millisecond
	// Интервалы опроса: минимум 30 минут, по умолчанию 2 часа, максимум 6 часов.
	defaultDefaultIntervalSeconds = 7200
	defaultMinIntervalSeconds     = 1800
	minAllowedIntervalSeconds     = 1800
	maxAllowedIntervalSeconds     = 6 * 3600
)

// Load строит конфигурацию из функции getenv. Обязательны TELEGRAM_BOT_TOKEN
// и хотя бы один ID в ADMIN_TELEGRAM_IDS. Текст ошибок не содержит значений
// секретов.
func Load(getenv func(string) string) (Config, error) {
	get := func(key string) string {
		return strings.TrimSpace(getenv(key))
	}

	token := get("TELEGRAM_BOT_TOKEN")
	if token == "" {
		return Config{}, errors.New("TELEGRAM_BOT_TOKEN обязателен")
	}

	adminIDs, err := parseIDList("ADMIN_TELEGRAM_IDS", get("ADMIN_TELEGRAM_IDS"))
	if err != nil {
		return Config{}, err
	}
	if len(adminIDs) == 0 {
		return Config{}, errors.New("ADMIN_TELEGRAM_IDS обязателен: нужен хотя бы один Telegram ID администратора")
	}

	accessMode := get("ACCESS_MODE")
	if accessMode == "" {
		accessMode = "closed"
	}
	if accessMode != "closed" && accessMode != "open" {
		return Config{}, errors.New("ACCESS_MODE: допустимы только значения closed или open")
	}

	allowedIDs, err := parseIDList("TELEGRAM_ALLOWED_USER_IDS", get("TELEGRAM_ALLOWED_USER_IDS"))
	if err != nil {
		return Config{}, err
	}

	mqttCfg, err := loadMQTT(get)
	if err != nil {
		return Config{}, err
	}

	limits, err := loadLimits(get)
	if err != nil {
		return Config{}, err
	}

	databasePath := get("DATABASE_PATH")
	if databasePath == "" {
		databasePath = "/data/kufar-bot.db"
	}

	logLevel := get("LOG_LEVEL")
	if logLevel == "" {
		logLevel = "info"
	}

	kufarProxyURL := get("KUFAR_PROXY_URL")
	if kufarProxyURL != "" {
		u, err := url.Parse(kufarProxyURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" && u.Scheme != "socks5h") {
			return Config{}, errors.New("KUFAR_PROXY_URL: ожидается http(s) или socks5 URL прокси")
		}
	}

	return Config{
		TelegramToken: token,
		AdminIDs:      adminIDs,
		AccessMode:    accessMode,
		AllowedIDs:    allowedIDs,
		MQTT:          mqttCfg,
		DatabasePath:  databasePath,
		LogLevel:      logLevel,
		KufarProxyURL: kufarProxyURL,
		Limits:        limits,
	}, nil
}

func loadMQTT(get func(string) string) (MQTTConfig, error) {
	cfg := MQTTConfig{
		URL:             get("MQTT_URL"),
		Username:        get("MQTT_USERNAME"),
		Password:        get("MQTT_PASSWORD"),
		DiscoveryPrefix: get("MQTT_DISCOVERY_PREFIX"),
		TopicPrefix:     get("MQTT_TOPIC_PREFIX"),
	}
	if cfg.URL == "" {
		cfg.URL = "tcp://mosquitto:1883"
	}
	if cfg.DiscoveryPrefix == "" {
		cfg.DiscoveryPrefix = "homeassistant"
	}
	if cfg.TopicPrefix == "" {
		cfg.TopicPrefix = "kufar-bot"
	}

	rawOwner := get("MQTT_OWNER_TELEGRAM_ID")
	if rawOwner != "" {
		ownerID, err := strconv.ParseInt(rawOwner, 10, 64)
		if err != nil || ownerID < 0 {
			return MQTTConfig{}, errors.New("MQTT_OWNER_TELEGRAM_ID: ожидается неотрицательный числовой Telegram ID")
		}
		cfg.OwnerTelegramID = ownerID
	}

	return cfg, nil
}

func loadLimits(get func(string) string) (Limits, error) {
	defaults := Limits{
		MaxRulesPerUser:                 3,
		DefaultIntervalSeconds:          defaultDefaultIntervalSeconds,
		MinIntervalSeconds:              defaultMinIntervalSeconds,
		MaxQueriesPerRule:               3,
		MaxKeywordsPerList:              20,
		MaxKeywordLength:                50,
		MaxQueryLength:                  100,
		MaxNameLength:                   64,
		MaxPagesPerQuery:                2,
		MaxNewNotificationsPerRuleCycle: maxNewNotificationsPerCycle,
		KufarMinRequestInterval:         defaultMinRequestInterval,
	}

	limits := defaults
	intFields := []struct {
		name string
		dst  *int
	}{
		{"MAX_RULES_PER_USER", &limits.MaxRulesPerUser},
		{"DEFAULT_RULE_INTERVAL_SECONDS", &limits.DefaultIntervalSeconds},
		{"MIN_RULE_INTERVAL_SECONDS", &limits.MinIntervalSeconds},
		{"MAX_QUERIES_PER_RULE", &limits.MaxQueriesPerRule},
		{"MAX_KEYWORDS_PER_LIST", &limits.MaxKeywordsPerList},
		{"MAX_KEYWORD_LENGTH", &limits.MaxKeywordLength},
		{"MAX_QUERY_LENGTH", &limits.MaxQueryLength},
		{"MAX_NAME_LENGTH", &limits.MaxNameLength},
		{"MAX_PAGES_PER_QUERY", &limits.MaxPagesPerQuery},
	}
	for _, field := range intFields {
		raw := get(field.name)
		if raw == "" {
			continue
		}
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 {
			return Limits{}, fmt.Errorf("%s: ожидается положительное целое число", field.name)
		}
		*field.dst = value
	}

	if limits.MinIntervalSeconds < minAllowedIntervalSeconds {
		return Limits{}, fmt.Errorf("MIN_RULE_INTERVAL_SECONDS: минимум %d секунд (30 минут)", minAllowedIntervalSeconds)
	}
	if limits.DefaultIntervalSeconds < limits.MinIntervalSeconds || limits.DefaultIntervalSeconds > maxAllowedIntervalSeconds {
		return Limits{}, fmt.Errorf("DEFAULT_RULE_INTERVAL_SECONDS: должен быть от MIN_RULE_INTERVAL_SECONDS до %d секунд", maxAllowedIntervalSeconds)
	}

	if raw := get("KUFAR_MIN_REQUEST_INTERVAL"); raw != "" {
		interval, err := time.ParseDuration(raw)
		if err != nil || interval <= 0 {
			return Limits{}, errors.New("KUFAR_MIN_REQUEST_INTERVAL: ожидается положительная длительность, например 400ms")
		}
		limits.KufarMinRequestInterval = interval
	}

	return limits, nil
}

// parseIDList разбирает CSV числовых Telegram ID, допуская пробелы вокруг элементов.
func parseIDList(name, raw string) (map[int64]bool, error) {
	result := make(map[int64]bool)
	if raw == "" {
		return result, nil
	}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%s: некорректный числовой Telegram ID", name)
		}
		result[id] = true
	}
	return result, nil
}
