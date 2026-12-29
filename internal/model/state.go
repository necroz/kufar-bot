package model

import "time"

// AdSummary — краткие сведения об объявлении для состояния правила.
type AdSummary struct {
	ID       int64     `json:"id"`
	Title    string    `json:"title"`
	Price    float64   `json:"price"`
	URL      string    `json:"url"`
	Location string    `json:"location"`
	ListedAt time.Time `json:"listed_at"`
}

// RuleState — состояние правила для MQTT/Home Assistant.
type RuleState struct {
	Count      int         `json:"count"`
	MinPrice   *float64    `json:"min_price"`
	LastNewAt  *time.Time  `json:"last_new_at"`
	LastPollAt *time.Time  `json:"last_poll_at"`
	Enabled    bool        `json:"enabled"`
	Latest     []AdSummary `json:"latest"`
}

// SeenAd — уже показанное объявление в контексте правила.
type SeenAd struct {
	ReferencePrice int64
	Delivery       *Delivery
	AdID           int64
	ListedAt       time.Time
}

// Delivery хранит данные лота на момент успешной отправки в Telegram.
type Delivery struct {
	PreviousPriceKopecks int64
	Cursor               int64
	Title, URL           string
	PriceKopecks         int64
	SentAt               time.Time
}
