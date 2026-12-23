// Package model содержит доменные типы kufar-bot.
package model

import "time"

// User — пользователь бота Telegram.
type User struct {
	TelegramID            int64
	Username              string
	CreatedAt             time.Time
	LastSeenAt            time.Time
	BlockedAt             *time.Time
	NotificationsPausedAt *time.Time
}

// Rule — правило поиска объявлений, принадлежащее пользователю OwnerID.
type Rule struct {
	ID                  int64
	OwnerID             int64
	Name                string
	Queries             []string
	IncludeAny          []string
	ExcludeAny          []string
	MatchIn             string
	Category            string
	Condition           string
	Seller              string
	Region              *int
	Areas               []int
	PriceMinKopecks     *int64
	PriceMaxKopecks     *int64
	PhotoOnly           bool
	KufarDelivery       bool
	Exchange            bool
	IntervalSeconds     int
	Enabled             bool
	BaselineAt          time.Time
	LastPollAt          *time.Time
	LastSuccessAt       *time.Time
	LastNewAt           *time.Time
	LastError           string
	ConsecutiveFailures int
	CreatedAt           time.Time
	UpdatedAt           time.Time
}
