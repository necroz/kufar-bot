package store

import (
	"time"

	"kufar-bot/internal/kufar"
)

const schemaV4 = `
CREATE TABLE library(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 owner_id INTEGER NOT NULL REFERENCES users(telegram_id) ON DELETE CASCADE,
 ad_id INTEGER NOT NULL, title TEXT NOT NULL, url TEXT NOT NULL, price INTEGER NOT NULL,
 updated TEXT NOT NULL, favorite INTEGER NOT NULL DEFAULT 0,
 UNIQUE(owner_id,ad_id)
);
CREATE INDEX library_page ON library(owner_id,favorite,id);
`

// RememberAds сохраняет минимум данных для кнопок, привязанных к получателю.
func (s *Store) RememberAds(owner int64, ads []kufar.Ad, now time.Time) error {
	if len(ads) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, a := range ads {
		if a.ID <= 0 {
			continue
		}
		_, err = tx.Exec(`INSERT INTO library(owner_id,ad_id,title,url,price,updated,seller)
 SELECT telegram_id,?,?,?,?,?,? FROM users WHERE telegram_id=?
 ON CONFLICT(owner_id,ad_id) DO UPDATE SET title=excluded.title,url=excluded.url,
 price=excluded.price,updated=excluded.updated,seller=excluded.seller`, a.ID, a.Subject, a.URL, a.PriceKopecks, formatTime(now), a.AccountID, owner)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Favorite(owner, adID int64, save bool) (bool, error) {
	res, err := s.db.Exec("UPDATE library SET favorite=? WHERE owner_id=? AND ad_id=?", save, owner, adID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) Favorites(owner, before int64) ([]kufar.Ad, int64, error) {
	rows, err := s.db.Query(`SELECT id,ad_id,title,url,price FROM library
 WHERE owner_id=? AND favorite=1 AND (?=0 OR id<?) ORDER BY id DESC LIMIT 11`, owner, before, before)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var ads []kufar.Ad
	var cursor int64
	for rows.Next() {
		if len(ads) == 10 {
			return ads, cursor, nil
		}
		var a kufar.Ad
		if err := rows.Scan(&cursor, &a.ID, &a.Subject, &a.URL, &a.PriceKopecks); err != nil {
			return nil, 0, err
		}
		ads = append(ads, a)
	}
	return ads, 0, rows.Err()
}
