// Package store реализует SQLite-хранилище kufar-bot.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	"kufar-bot/internal/model"
)

// timeLayout — фиксированная ширина для корректного лексикографического
// сравнения времени в SQL (UTC).
const timeLayout = "2006-01-02T15:04:05.000000000Z"

const ruleColumns = `r.id, r.owner_id, r.name, r.queries, r.include_any, r.exclude_any,
	r.match_in, r.category, r.condition, r.seller, r.region, r.areas,
	r.price_min_kopecks, r.price_max_kopecks, r.photo_only, r.kufar_delivery, r.exchange,
	r.interval_seconds, r.enabled, r.baseline_at, r.last_poll_at, r.last_success_at,
	r.last_new_at, r.last_error, r.consecutive_failures, r.created_at, r.updated_at, r.drop_kopecks, r.drop_percent`

// Store — обёртка над пулом соединений SQLite.
type Store struct {
	db *sql.DB
}

// Open открывает базу в path, включает внешние ключи/WAL/busy_timeout и
// применяет встроенные миграции.
func Open(path string) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close закрывает соединение с базой.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

const schemaV1 = `
CREATE TABLE IF NOT EXISTS meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS users (
	telegram_id INTEGER PRIMARY KEY,
	username TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	last_seen_at TEXT NOT NULL,
	blocked_at TEXT,
	notifications_paused_at TEXT
);
CREATE TABLE IF NOT EXISTS rules (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	owner_id INTEGER NOT NULL REFERENCES users(telegram_id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	queries TEXT NOT NULL,
	include_any TEXT NOT NULL,
	exclude_any TEXT NOT NULL,
	match_in TEXT NOT NULL DEFAULT '',
	category TEXT NOT NULL DEFAULT '',
	condition TEXT NOT NULL DEFAULT '',
	seller TEXT NOT NULL DEFAULT '',
	region INTEGER,
	areas TEXT NOT NULL,
	price_min_kopecks INTEGER,
	price_max_kopecks INTEGER,
	photo_only INTEGER NOT NULL DEFAULT 0,
	kufar_delivery INTEGER NOT NULL DEFAULT 0,
	exchange INTEGER NOT NULL DEFAULT 0,
	interval_seconds INTEGER NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	baseline_at TEXT NOT NULL,
	last_poll_at TEXT,
	last_success_at TEXT,
	last_new_at TEXT,
	last_error TEXT NOT NULL DEFAULT '',
	consecutive_failures INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_rules_owner_id ON rules(owner_id);
CREATE TABLE IF NOT EXISTS seen_ads (
	rule_id INTEGER NOT NULL REFERENCES rules(id) ON DELETE CASCADE,
	ad_id INTEGER NOT NULL,
	first_seen_at TEXT NOT NULL,
	listed_at TEXT NOT NULL,
	PRIMARY KEY (rule_id, ad_id)
);
`

// История очищается вместе с seen при смене критериев, удалении и очистке за 90 дней.
const schemaV2 = `
CREATE TABLE IF NOT EXISTS deliveries (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 rule_id INTEGER NOT NULL,
 ad_id INTEGER NOT NULL,
 title TEXT NOT NULL,
 url TEXT NOT NULL,
 price_kopecks INTEGER NOT NULL,
 UNIQUE(rule_id,ad_id),
 FOREIGN KEY(rule_id,ad_id) REFERENCES seen_ads(rule_id,ad_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_deliveries_rule_page ON deliveries(rule_id,id);
`

func (s *Store) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(schemaV1); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	var version int
	if err := tx.QueryRow("SELECT COALESCE((SELECT value FROM meta WHERE key='schema_version'),1)").Scan(&version); err != nil {
		return err
	}
	migrations := []string{schemaV2, schemaV3, schemaV4, schemaV5, schemaV6}
	if version < 1 || version > len(migrations)+1 {
		return fmt.Errorf("unsupported schema version %d", version)
	}
	for _, sqlText := range migrations[version-1:] {
		version++
		if _, err := tx.Exec(sqlText); err != nil {
			return fmt.Errorf("apply schema v%d: %w", version, err)
		}
		if _, err := tx.Exec("INSERT OR REPLACE INTO meta(key,value) VALUES ('schema_version',?)", version); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration: %w", err)
	}
	return nil
}

func formatTime(t time.Time) string {
	return t.UTC().Format(timeLayout)
}

func formatTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	v := formatTime(*t)
	return &v
}

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(timeLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse time %q: %w", s, err)
	}
	return t.UTC(), nil
}

func parseNullTime(ns sql.NullString) (*time.Time, error) {
	if !ns.Valid || ns.String == "" {
		return nil, nil
	}
	t, err := parseTime(ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func encodeStrings(v []string) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return "[]"
	}
	return string(b)
}

func decodeStrings(s string) ([]string, error) {
	if s == "" || s == "null" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func encodeInts(v []int) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return "[]"
	}
	return string(b)
}

func decodeInts(s string) ([]int, error) {
	if s == "" || s == "null" {
		return nil, nil
	}
	var out []int
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func scanUser(sc interface{ Scan(...any) error }) (model.User, error) {
	var u model.User
	var createdAt, lastSeenAt string
	var blockedAt, pausedAt sql.NullString
	err := sc.Scan(&u.TelegramID, &u.Username, &createdAt, &lastSeenAt, &blockedAt, &pausedAt)
	if err != nil {
		return model.User{}, err
	}
	if u.CreatedAt, err = parseTime(createdAt); err != nil {
		return model.User{}, err
	}
	if u.LastSeenAt, err = parseTime(lastSeenAt); err != nil {
		return model.User{}, err
	}
	if u.BlockedAt, err = parseNullTime(blockedAt); err != nil {
		return model.User{}, err
	}
	if u.NotificationsPausedAt, err = parseNullTime(pausedAt); err != nil {
		return model.User{}, err
	}
	return u, nil
}

func scanRule(sc interface{ Scan(...any) error }) (model.Rule, error) {
	var r model.Rule
	var queries, includeAny, excludeAny, areas string
	var region, priceMin, priceMax sql.NullInt64
	var photoOnly, kufarDelivery, exchange, enabled int
	var baselineAt, createdAt, updatedAt string
	var lastPollAt, lastSuccessAt, lastNewAt sql.NullString

	err := sc.Scan(
		&r.ID, &r.OwnerID, &r.Name, &queries, &includeAny, &excludeAny,
		&r.MatchIn, &r.Category, &r.Condition, &r.Seller, &region, &areas,
		&priceMin, &priceMax, &photoOnly, &kufarDelivery, &exchange,
		&r.IntervalSeconds, &enabled, &baselineAt, &lastPollAt, &lastSuccessAt,
		&lastNewAt, &r.LastError, &r.ConsecutiveFailures, &createdAt, &updatedAt, &r.PriceDrop.Kopecks, &r.PriceDrop.Percent,
	)
	if err != nil {
		return model.Rule{}, err
	}
	if r.Queries, err = decodeStrings(queries); err != nil {
		return model.Rule{}, fmt.Errorf("decode queries: %w", err)
	}
	if r.IncludeAny, err = decodeStrings(includeAny); err != nil {
		return model.Rule{}, fmt.Errorf("decode include_any: %w", err)
	}
	if r.ExcludeAny, err = decodeStrings(excludeAny); err != nil {
		return model.Rule{}, fmt.Errorf("decode exclude_any: %w", err)
	}
	if r.Areas, err = decodeInts(areas); err != nil {
		return model.Rule{}, fmt.Errorf("decode areas: %w", err)
	}
	if region.Valid {
		v := int(region.Int64)
		r.Region = &v
	}
	if priceMin.Valid {
		v := priceMin.Int64
		r.PriceMinKopecks = &v
	}
	if priceMax.Valid {
		v := priceMax.Int64
		r.PriceMaxKopecks = &v
	}
	r.PhotoOnly = photoOnly != 0
	r.KufarDelivery = kufarDelivery != 0
	r.Exchange = exchange != 0
	r.Enabled = enabled != 0
	if r.BaselineAt, err = parseTime(baselineAt); err != nil {
		return model.Rule{}, err
	}
	if r.LastPollAt, err = parseNullTime(lastPollAt); err != nil {
		return model.Rule{}, err
	}
	if r.LastSuccessAt, err = parseNullTime(lastSuccessAt); err != nil {
		return model.Rule{}, err
	}
	if r.LastNewAt, err = parseNullTime(lastNewAt); err != nil {
		return model.Rule{}, err
	}
	if r.CreatedAt, err = parseTime(createdAt); err != nil {
		return model.Rule{}, err
	}
	if r.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return model.Rule{}, err
	}
	return r, nil
}

// EnsureUser создаёт пользователя или обновляет username/last_seen_at.
func (s *Store) EnsureUser(id int64, username string, now time.Time) (model.User, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return model.User{}, err
	}
	defer func() { _ = tx.Rollback() }()

	ts := formatTime(now)
	_, err = tx.Exec(`
		INSERT INTO users(telegram_id, username, created_at, last_seen_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(telegram_id) DO UPDATE SET
			username = COALESCE(NULLIF(excluded.username, ''), users.username),
			last_seen_at = excluded.last_seen_at`,
		id, username, ts, ts)
	if err != nil {
		return model.User{}, fmt.Errorf("upsert user: %w", err)
	}
	row := tx.QueryRow(`SELECT telegram_id, username, created_at, last_seen_at, blocked_at, notifications_paused_at FROM users WHERE telegram_id = ?`, id)
	u, err := scanUser(row)
	if err != nil {
		return model.User{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.User{}, err
	}
	return u, nil
}

// GetUser возвращает пользователя по Telegram ID.
func (s *Store) GetUser(id int64) (model.User, bool, error) {
	row := s.db.QueryRow(`SELECT telegram_id, username, created_at, last_seen_at, blocked_at, notifications_paused_at FROM users WHERE telegram_id = ?`, id)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.User{}, false, nil
	}
	if err != nil {
		return model.User{}, false, err
	}
	return u, true, nil
}

// BlockUser устанавливает или снимает блокировку пользователя.
func (s *Store) BlockUser(id int64, blocked bool, now time.Time) error {
	var val any
	if blocked {
		val = formatTime(now)
	}
	_, err := s.db.Exec(`UPDATE users SET blocked_at = ? WHERE telegram_id = ?`, val, id)
	return err
}

// SetNotificationsPaused устанавливает или снимает паузу уведомлений.
func (s *Store) SetNotificationsPaused(id int64, paused bool, now time.Time) error {
	var val any
	if paused {
		val = formatTime(now)
	}
	_, err := s.db.Exec(`UPDATE users SET notifications_paused_at = ? WHERE telegram_id = ?`, val, id)
	return err
}

// DeleteUser в транзакции удаляет seen_ads, правила и пользователя.
func (s *Store) DeleteUser(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM seen_ads WHERE rule_id IN (SELECT id FROM rules WHERE owner_id = ?)`, id); err != nil {
		return fmt.Errorf("delete seen_ads: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM rules WHERE owner_id = ?`, id); err != nil {
		return fmt.Errorf("delete rules: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM users WHERE telegram_id = ?`, id); err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	return tx.Commit()
}

// ListUsers возвращает пользователей с пагинацией.
func (s *Store) ListUsers(limit, offset int) ([]model.User, error) {
	if limit <= 0 {
		limit = -1
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.Query(`SELECT telegram_id, username, created_at, last_seen_at, blocked_at, notifications_paused_at FROM users ORDER BY telegram_id LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CountUsers возвращает число всех и заблокированных пользователей.
func (s *Store) CountUsers() (total, blocked int, err error) {
	row := s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN blocked_at IS NOT NULL THEN 1 ELSE 0 END), 0) FROM users`)
	err = row.Scan(&total, &blocked)
	return total, blocked, err
}

// CreateRule сохраняет правило и возвращает его ID.
func (s *Store) CreateRule(r model.Rule) (int64, error) {
	var region, priceMin, priceMax any
	if r.Region != nil {
		region = *r.Region
	}
	if r.PriceMinKopecks != nil {
		priceMin = *r.PriceMinKopecks
	}
	if r.PriceMaxKopecks != nil {
		priceMax = *r.PriceMaxKopecks
	}
	res, err := s.db.Exec(`
		INSERT INTO rules(owner_id, name, queries, include_any, exclude_any,
			match_in, category, condition, seller, region, areas,
			price_min_kopecks, price_max_kopecks, photo_only, kufar_delivery, exchange,
			interval_seconds, enabled, baseline_at, last_poll_at, last_success_at,
			last_new_at, last_error, consecutive_failures, created_at, updated_at,drop_kopecks,drop_percent)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.OwnerID, r.Name, encodeStrings(r.Queries), encodeStrings(r.IncludeAny), encodeStrings(r.ExcludeAny),
		r.MatchIn, r.Category, r.Condition, r.Seller, region, encodeInts(r.Areas),
		priceMin, priceMax, boolToInt(r.PhotoOnly), boolToInt(r.KufarDelivery), boolToInt(r.Exchange),
		r.IntervalSeconds, boolToInt(r.Enabled), formatTime(r.BaselineAt),
		formatTimePtr(r.LastPollAt), formatTimePtr(r.LastSuccessAt),
		formatTimePtr(r.LastNewAt), r.LastError, r.ConsecutiveFailures,
		formatTime(r.CreatedAt), formatTime(r.UpdatedAt), r.PriceDrop.Kopecks, r.PriceDrop.Percent)
	if err != nil {
		return 0, fmt.Errorf("insert rule: %w", err)
	}
	return res.LastInsertId()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// GetRule возвращает правило по ID.
func (s *Store) GetRule(id int64) (model.Rule, bool, error) {
	row := s.db.QueryRow(`SELECT `+ruleColumns+` FROM rules r WHERE r.id = ?`, id)
	r, err := scanRule(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Rule{}, false, nil
	}
	if err != nil {
		return model.Rule{}, false, err
	}
	return r, true, nil
}

func (s *Store) queryRules(query string, args ...any) ([]model.Rule, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Rule
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListRulesByOwner возвращает все правила владельца.
func (s *Store) ListRulesByOwner(ownerID int64) ([]model.Rule, error) {
	return s.queryRules(`SELECT `+ruleColumns+` FROM rules r WHERE r.owner_id = ? ORDER BY r.id`, ownerID)
}

// ListActiveRules возвращает включённые правила незаблокированных
// пользователей без паузы уведомлений.
func (s *Store) ListActiveRules() ([]model.Rule, error) {
	return s.queryRules(`SELECT ` + ruleColumns + `
		FROM rules r
		JOIN users u ON u.telegram_id = r.owner_id
		WHERE r.enabled = 1 AND u.blocked_at IS NULL AND u.notifications_paused_at IS NULL
		ORDER BY r.id`)
}

// UpdateRuleCriteria в транзакции обновляет критерии, сбрасывает baseline_at
// на now и очищает seen_ads правила.
func (s *Store) UpdateRuleCriteria(r model.Rule, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var region, priceMin, priceMax any
	if r.Region != nil {
		region = *r.Region
	}
	if r.PriceMinKopecks != nil {
		priceMin = *r.PriceMinKopecks
	}
	if r.PriceMaxKopecks != nil {
		priceMax = *r.PriceMaxKopecks
	}
	nowStr := formatTime(now)
	_, err = tx.Exec(`
		UPDATE rules SET
			name = ?, queries = ?, include_any = ?, exclude_any = ?,
			match_in = ?, category = ?, condition = ?, seller = ?,
			region = ?, areas = ?, price_min_kopecks = ?, price_max_kopecks = ?,
			photo_only = ?, kufar_delivery = ?, exchange = ?, interval_seconds = ?,
			enabled = ?, baseline_at = ?, updated_at = ?
		WHERE id = ?`,
		r.Name, encodeStrings(r.Queries), encodeStrings(r.IncludeAny), encodeStrings(r.ExcludeAny),
		r.MatchIn, r.Category, r.Condition, r.Seller,
		region, encodeInts(r.Areas), priceMin, priceMax,
		boolToInt(r.PhotoOnly), boolToInt(r.KufarDelivery), boolToInt(r.Exchange), r.IntervalSeconds,
		boolToInt(r.Enabled), nowStr, nowStr, r.ID)
	if err != nil {
		return fmt.Errorf("update rule: %w", err)
	}
	if err := clearPending(tx, r.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM seen_ads WHERE rule_id = ?`, r.ID); err != nil {
		return fmt.Errorf("clear seen_ads: %w", err)
	}
	return tx.Commit()
}

// SetRuleEnabled включает или выключает правило.
func (s *Store) SetRuleEnabled(id int64, enabled bool, now time.Time) error {
	_, err := s.db.Exec(`UPDATE rules SET enabled = ?, updated_at = ? WHERE id = ?`, boolToInt(enabled), formatTime(now), id)
	return err
}

// DeleteRule удаляет правило и связанные seen_ads.
func (s *Store) DeleteRule(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM seen_ads WHERE rule_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM rules WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordPollSuccess фиксирует успешный опрос и сбрасывает ошибки.
func (s *Store) RecordPollSuccess(id int64, now time.Time, lastNewAt *time.Time) error {
	nowStr := formatTime(now)
	var lastNew any
	if lastNewAt != nil {
		lastNew = formatTime(*lastNewAt)
	}
	_, err := s.db.Exec(`
		UPDATE rules SET
			last_poll_at = ?, last_success_at = ?,
			last_new_at = COALESCE(?, last_new_at),
			last_error = '', consecutive_failures = 0, updated_at = ?
		WHERE id = ?`, nowStr, nowStr, lastNew, nowStr, id)
	return err
}

// RecordPollFailure фиксирует ошибку опроса и возвращает новый счётчик
// последовательных ошибок.
func (s *Store) RecordPollFailure(id int64, now time.Time, errMsg string) (int, error) {
	return s.RecordIncompletePoll(id, now, errMsg, nil)
}

// RecordIncompletePoll учитывает один сбой за цикл и доставку по успешным фразам.
func (s *Store) RecordIncompletePoll(id int64, now time.Time, errMsg string, lastNew *time.Time) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	nowStr := formatTime(now)
	_, err = tx.Exec(`
		UPDATE rules SET
			last_poll_at = ?, last_error = ?, last_new_at = COALESCE(?,last_new_at),
			consecutive_failures = consecutive_failures + 1, updated_at = ?
		WHERE id = ?`, nowStr, errMsg, formatTimePtr(lastNew), nowStr, id)
	if err != nil {
		return 0, err
	}
	var failures int
	err = tx.QueryRow(`SELECT consecutive_failures FROM rules WHERE id = ?`, id).Scan(&failures)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("rule %d not found", id)
	}
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return failures, nil
}

// RecordRuleError сохраняет последнюю ошибку правила (например, ошибку
// доставки уведомления), не меняя last_poll_at и consecutive_failures, чтобы
// не искажать backoff и предупреждения о сбоях опроса Kufar.
func (s *Store) RecordRuleError(id int64, errMsg string, now time.Time) error {
	_, err := s.db.Exec(`
		UPDATE rules SET last_error = ?, updated_at = ?
		WHERE id = ?`, errMsg, formatTime(now), id)
	return err
}

// SeenIDs возвращает множество уже показанных ad_id для правила.
func (s *Store) SeenIDs(ruleID int64) (map[int64]bool, error) {
	prices, err := s.SeenPrices(ruleID)
	if err != nil {
		return nil, err
	}
	ids := make(map[int64]bool, len(prices))
	for id := range prices {
		ids[id] = true
	}
	return ids, nil
}

// SeenPrices включает и объявления, для которых пока нет известной цены.
func (s *Store) SeenPrices(ruleID int64) (map[int64]int64, error) {
	rows, err := s.db.Query(`SELECT ad_id,reference_price FROM seen_ads WHERE rule_id=?`, ruleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]int64)
	for rows.Next() {
		var id, price int64
		if err := rows.Scan(&id, &price); err != nil {
			return nil, err
		}
		out[id] = price
	}
	return out, rows.Err()
}

// MarkSeen сохраняет объявления как показанные; first_seen_at не меняется
// при повторной записи.
func (s *Store) MarkSeen(ruleID int64, ads []model.SeenAd, now time.Time) error {
	if len(ads) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	nowStr := formatTime(now)
	stmt, err := tx.Prepare(`
		INSERT INTO seen_ads(rule_id, ad_id, first_seen_at, listed_at,reference_price)
 VALUES (?, ?, ?, ?,?)
 ON CONFLICT(rule_id, ad_id) DO UPDATE SET listed_at = excluded.listed_at,
 reference_price=CASE WHEN reference_price=0 OR (excluded.reference_price>0 AND excluded.reference_price<reference_price) THEN excluded.reference_price ELSE reference_price END`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, ad := range ads {
		if _, err := stmt.Exec(ruleID, ad.AdID, nowStr, formatTime(ad.ListedAt), max(ad.ReferencePrice, 0)); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM pending_ads WHERE rule_id=? AND ad_id=?", ruleID, ad.AdID); err != nil {
			return err
		}
		if d := ad.Delivery; d != nil {
			if d.PriceKopecks > 0 {
				if _, err := tx.Exec(`UPDATE seen_ads SET reference_price=? WHERE rule_id=? AND ad_id=?`, d.PriceKopecks, ruleID, ad.AdID); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`INSERT INTO deliveries(rule_id,ad_id,title,url,price_kopecks,previous_price,sent_at)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(rule_id,ad_id,previous_price) DO NOTHING`, ruleID, ad.AdID, d.Title, d.URL, d.PriceKopecks, d.PreviousPriceKopecks, nowStr); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// PruneSeen сохраняет опорную цену, пока в истории есть свежие уведомления.
func (s *Store) PruneSeen(olderThan time.Time) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	cutoff := formatTime(olderThan)
	if _, err := tx.Exec("DELETE FROM library WHERE favorite=0 AND updated<?", cutoff); err != nil {
		return 0, err
	}
	if _, err := tx.Exec("DELETE FROM deliveries WHERE sent_at < ?", cutoff); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`DELETE FROM seen_ads WHERE first_seen_at < ? AND NOT EXISTS
 (SELECT 1 FROM deliveries d WHERE d.rule_id=seen_ads.rule_id AND d.ad_id=seen_ads.ad_id)`, cutoff)
	if err != nil {
		return 0, err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return count, tx.Commit()
}

// CountRules возвращает общее число правил.
func (s *Store) CountRules() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM rules`).Scan(&n)
	return n, err
}

// Deliveries возвращает страницу истории владельца. Новые записи не сдвигают курсор.
func (s *Store) Deliveries(ownerID, ruleID, before int64, limit int) ([]model.Delivery, error) {
	rows, err := s.db.Query(`SELECT d.id,d.title,d.url,d.price_kopecks,d.previous_price,d.sent_at
 FROM deliveries d JOIN rules r ON r.id=d.rule_id
 WHERE r.owner_id=? AND d.rule_id=? AND d.id < ?
 ORDER BY d.id DESC LIMIT ?`, ownerID, ruleID, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Delivery
	for rows.Next() {
		var d model.Delivery
		var sent string
		if err := rows.Scan(&d.Cursor, &d.Title, &d.URL, &d.PriceKopecks, &d.PreviousPriceKopecks, &sent); err != nil {
			return nil, err
		}
		d.SentAt, err = parseTime(sent)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// OtherDeliveries возвращает минимальную отправленную цену каждого лота
// по другим правилам владельца. Отсутствие цены обозначается нулём.
func (s *Store) OtherDeliveries(owner, ruleID int64) (map[int64]int64, error) {
	rows, err := s.db.Query(`SELECT d.ad_id,COALESCE(MIN(CASE WHEN d.price_kopecks>0 THEN d.price_kopecks END),0)
 FROM rules r JOIN deliveries d ON d.rule_id=r.id
 WHERE r.owner_id=? AND r.id!=? GROUP BY d.ad_id`, owner, ruleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prices := make(map[int64]int64)
	for rows.Next() {
		var id, p int64
		if err := rows.Scan(&id, &p); err != nil {
			return nil, err
		}
		prices[id] = p
	}
	return prices, rows.Err()
}
