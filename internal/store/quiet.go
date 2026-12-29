package store

import (
	"database/sql"
	"encoding/json"
	"time"

	"kufar-bot/internal/kufar"
)

const schemaV6 = `
ALTER TABLE users ADD COLUMN quiet_start INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN quiet_end INTEGER NOT NULL DEFAULT 0;
CREATE TABLE pending_ads(
 rule_id INTEGER NOT NULL REFERENCES rules(id) ON DELETE CASCADE,
 ad_id INTEGER NOT NULL, payload BLOB NOT NULL, previous INTEGER NOT NULL,
 retry_at TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(rule_id,ad_id)
);
CREATE INDEX pending_due ON pending_ads(retry_at,rule_id);
`

type QuietHours struct{ Start, End int }

func (q QuietHours) Active(now time.Time) bool {
	local := now.UTC().Add(3 * time.Hour)
	minute := local.Hour()*60 + local.Minute()
	if q.Start > q.End {
		return minute >= q.Start || minute < q.End
	}
	return minute >= q.Start && minute < q.End
}

func (s *Store) SetQuiet(owner int64, q QuietHours) error {
	_, err := s.db.Exec("UPDATE users SET quiet_start=?,quiet_end=? WHERE telegram_id=?", q.Start, q.End, owner)
	return err
}
func (s *Store) Quiet(owner int64) (QuietHours, error) {
	var q QuietHours
	err := s.db.QueryRow("SELECT quiet_start,quiet_end FROM users WHERE telegram_id=?", owner).Scan(&q.Start, &q.End)
	return q, err
}

func (s *Store) DeferAds(ruleID int64, ads []kufar.Ad) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, ad := range ads {
		data, err := json.Marshal(ad)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO pending_ads(rule_id,ad_id,payload,previous) VALUES(?,?,?,?)
 ON CONFLICT(rule_id,ad_id) DO UPDATE SET payload=excluded.payload,previous=excluded.previous`, ruleID, ad.ID, data, ad.PreviousPriceKopecks)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReadyRules не зависит от интервала опроса Kufar.
func (s *Store) ReadyRules(now time.Time) ([]int64, error) {
	rows, err := s.db.Query(`SELECT DISTINCT p.rule_id,u.quiet_start,u.quiet_end FROM pending_ads p
 JOIN rules r ON r.id=p.rule_id JOIN users u ON u.telegram_id=r.owner_id
 WHERE p.retry_at<=? AND r.enabled=1 AND u.blocked_at IS NULL AND u.notifications_paused_at IS NULL
 ORDER BY p.rule_id`, formatTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		var q QuietHours
		if err := rows.Scan(&id, &q.Start, &q.End); err != nil {
			return nil, err
		}
		if !q.Active(now) {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

func (s *Store) Pending(ruleID int64, now time.Time) ([]kufar.Ad, error) {
	rows, err := s.db.Query("SELECT payload,previous FROM pending_ads WHERE rule_id=? AND retry_at<=? ORDER BY rowid", ruleID, formatTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ads []kufar.Ad
	for rows.Next() {
		var data []byte
		var ad kufar.Ad
		if err := rows.Scan(&data, &ad.PreviousPriceKopecks); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &ad); err != nil {
			return nil, err
		}
		ads = append(ads, ad)
	}
	return ads, rows.Err()
}

func (s *Store) RetryPending(ruleID int64, when time.Time) error {
	_, err := s.db.Exec("UPDATE pending_ads SET retry_at=? WHERE rule_id=?", formatTime(when), ruleID)
	return err
}

func (s *Store) DropPending(ruleID, adID int64) error {
	_, err := s.db.Exec("DELETE FROM pending_ads WHERE rule_id=? AND ad_id=?", ruleID, adID)
	return err
}

func (s *Store) RecordDeferredNew(ruleID int64, now time.Time) error {
	_, err := s.db.Exec("UPDATE rules SET last_new_at=? WHERE id=?", formatTime(now), ruleID)
	return err
}

func clearPending(tx *sql.Tx, ruleID int64) error {
	_, err := tx.Exec("DELETE FROM pending_ads WHERE rule_id=?", ruleID)
	return err
}

// WaitingRetries возвращает объявления, для которых ещё не наступил срок повтора.
func (s *Store) WaitingRetries(ruleID int64, now time.Time) (map[int64]bool, error) {
	rows, err := s.db.Query("SELECT ad_id FROM pending_ads WHERE rule_id=? AND retry_at>?", ruleID, formatTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	waiting := make(map[int64]bool)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		waiting[id] = true
	}
	return waiting, rows.Err()
}
