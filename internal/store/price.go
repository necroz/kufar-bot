package store

import (
	"time"

	"kufar-bot/internal/model"
)

// В v2 один лот мог появиться в истории только один раз. Сохраняем ID
// для уже отправленных кнопок пагинации и добавляем историю снижений.
const schemaV3 = `
ALTER TABLE rules ADD COLUMN drop_kopecks INTEGER NOT NULL DEFAULT 0;
ALTER TABLE rules ADD COLUMN drop_percent INTEGER NOT NULL DEFAULT 0;
ALTER TABLE seen_ads ADD COLUMN reference_price INTEGER NOT NULL DEFAULT 0;

UPDATE seen_ads SET reference_price=d.price_kopecks
FROM deliveries d WHERE d.rule_id=seen_ads.rule_id AND d.ad_id=seen_ads.ad_id AND d.price_kopecks>0;

CREATE TABLE deliveries_v3 (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 rule_id INTEGER NOT NULL,
 ad_id INTEGER NOT NULL,
 title TEXT NOT NULL,
 url TEXT NOT NULL,
 price_kopecks INTEGER NOT NULL,
 previous_price INTEGER NOT NULL,
 sent_at TEXT NOT NULL,
 UNIQUE(rule_id,ad_id,previous_price),
 FOREIGN KEY(rule_id,ad_id) REFERENCES seen_ads(rule_id,ad_id) ON DELETE CASCADE
);
INSERT INTO deliveries_v3
 SELECT d.id,d.rule_id,d.ad_id,d.title,d.url,d.price_kopecks,0,s.first_seen_at
 FROM deliveries d JOIN seen_ads s ON s.rule_id=d.rule_id AND s.ad_id=d.ad_id;
DROP TABLE deliveries;
ALTER TABLE deliveries_v3 RENAME TO deliveries;
CREATE INDEX idx_deliveries_rule_page ON deliveries(rule_id,id);
`

// SetPriceDrop сохраняет только порог, не меняя историю и начало наблюдения.
func (s *Store) SetPriceDrop(ownerID, ruleID int64, d model.PriceDrop, now time.Time) (bool, error) {
	res, err := s.db.Exec(`UPDATE rules SET drop_kopecks=?,drop_percent=?,updated_at=? WHERE id=? AND owner_id=?`, d.Kopecks, d.Percent, formatTime(now), ruleID, ownerID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
